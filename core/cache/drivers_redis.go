package cache

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/storage/redis/v3"
	goredis "github.com/redis/go-redis/v9"
	"go.oease.dev/goe/v2/contract"
)

// RedisStoreFactory creates Fiber Redis store instances. The storage package
// panics when it cannot build its client (an invalid CACHE_REDIS_URL, an
// unreachable server); that panic is converted into an error so the failure
// carries the driver's name.
func RedisStoreFactory(config contract.Config) (store contract.CacheStore, err error) {
	defer func() {
		if r := recover(); r != nil {
			store, err = nil, fmt.Errorf("redis: creating client failed: %v", r)
		}
	}()
	return &redisStore{Storage: redis.New(buildRedisConfig(config))}, nil
}

// redisStore wraps the Fiber Redis storage to expose the backend's native
// atomic commands as the contract.AtomicCacheStore capability: INCRBY,
// SET NX and GETDEL run server-side, keeping the cache's compound operations
// atomic across every process that shares this Redis — the process-local
// locks of the emulated path cannot give that. GetDelete needs Redis 6.2+.
type redisStore struct {
	*redis.Storage
}

var _ contract.AtomicCacheStore = (*redisStore)(nil)

func (s *redisStore) Increment(key string, delta int64) (int64, error) {
	return s.Conn().IncrBy(context.Background(), key, delta).Result()
}

func (s *redisStore) SetIfNotExists(key string, val []byte, exp time.Duration) (bool, error) {
	return s.Conn().SetNX(context.Background(), key, val, exp).Result()
}

func (s *redisStore) GetDelete(key string) ([]byte, error) {
	data, err := s.Conn().GetDel(context.Background(), key).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	return data, err
}

var _ prefixResetter = (*redisStore)(nil)

// resetPrefixBatch is the SCAN page size hint and so the number of keys one
// UNLINK round removes.
const resetPrefixBatch = 1000

// resetPrefix deletes every key that starts with prefix, and no other. It is
// what Cache.Flush uses on a cache that has a key prefix: Reset is FLUSHDB,
// which would also delete whatever shares the database — by default the job
// queues and the locks.
//
// The keys are found with SCAN and removed with UNLINK, page by page, so the
// server is never blocked the way KEYS or one large DEL would block it. Keys
// written under the prefix while the scan runs may or may not be removed.
// On a cluster every master is scanned, since SCAN only sees the node it is
// sent to.
func (s *redisStore) resetPrefix(prefix string) error {
	ctx := context.Background()
	pattern := escapeGlob(prefix) + "*"

	if cluster, ok := s.Conn().(*goredis.ClusterClient); ok {
		return cluster.ForEachMaster(ctx, func(ctx context.Context, shard *goredis.Client) error {
			return unlinkMatching(ctx, shard, pattern, func(ctx context.Context, keys []string) error {
				// One UNLINK per key: the keys of a page live in different
				// hash slots, and a multi-key command across slots is
				// refused with CROSSSLOT even when one node owns them all.
				_, err := shard.Pipelined(ctx, func(pipe goredis.Pipeliner) error {
					for _, key := range keys {
						pipe.Unlink(ctx, key)
					}
					return nil
				})
				return err
			})
		})
	}

	return unlinkMatching(ctx, s.Conn(), pattern, func(ctx context.Context, keys []string) error {
		return s.Conn().Unlink(ctx, keys...).Err()
	})
}

// unlinkMatching walks one node's keyspace and hands every page of keys that
// match pattern to unlink.
func unlinkMatching(ctx context.Context, node goredis.Cmdable, pattern string, unlink func(context.Context, []string) error) error {
	var cursor uint64
	for {
		keys, next, err := node.Scan(ctx, cursor, pattern, resetPrefixBatch).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := unlink(ctx, keys); err != nil {
				return err
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}

// escapeGlob returns s with every character that is special in a Redis glob
// pattern escaped, so that it matches itself. A cache prefix is free text —
// it defaults to the application's name — and must never widen the pattern.
func escapeGlob(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '*', '?', '[', ']', '\\':
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// buildRedisConfig maps CACHE_REDIS_* configuration onto the Fiber Redis
// storage config.
func buildRedisConfig(config contract.Config) redis.Config {
	// Build Redis configuration from environment
	redisConfig := redis.Config{
		Reset: config.GetBool("CACHE_REDIS_RESET"),
	}

	// Check if URL is provided
	if url := config.GetString("CACHE_REDIS_URL"); url != "" {
		// The URL flows through to the Fiber storage as-is — with one
		// exception. The storage ignores the discrete Username/Password
		// fields once a URL is set, which would silently drop credentials
		// supplied through CACHE_REDIS_USERNAME/CACHE_REDIS_PASSWORD (the
		// only way to pair a secret with a credential-free URL). When that
		// combination occurs the credentials are injected into the URL's
		// userinfo; everything else about the URL — scheme, host, database,
		// query parameters — is preserved.
		redisConfig.URL = injectURLCredentials(url,
			config.GetString("CACHE_REDIS_USERNAME"),
			config.GetString("CACHE_REDIS_PASSWORD"))
	} else {
		// Use individual configuration
		host := config.GetString("CACHE_REDIS_HOST")
		if host == "" {
			host = "127.0.0.1"
		}
		redisConfig.Host = host

		port := config.GetInt("CACHE_REDIS_PORT")
		if port == 0 {
			port = 6379
		}
		redisConfig.Port = port

		if username := config.GetString("CACHE_REDIS_USERNAME"); username != "" {
			redisConfig.Username = username
		}

		if password := config.GetString("CACHE_REDIS_PASSWORD"); password != "" {
			redisConfig.Password = password
		}

		if clientName := config.GetString("CACHE_REDIS_CLIENT_NAME"); clientName != "" {
			redisConfig.ClientName = clientName
		}

		redisConfig.Database = config.GetInt("CACHE_REDIS_DATABASE")

		// Check for cluster mode with multiple hosts
		hosts := config.GetStringSlice("CACHE_REDIS_ADDRS")
		if len(hosts) > 0 {
			redisConfig.Addrs = hosts
		}

		// Failover configuration
		if masterName := config.GetString("CACHE_REDIS_MASTER_NAME"); masterName != "" {
			redisConfig.MasterName = masterName
		}
	}

	// Pool size configuration
	if poolSize := config.GetInt("CACHE_REDIS_POOL_SIZE"); poolSize > 0 {
		redisConfig.PoolSize = poolSize
	}

	// Cluster mode
	redisConfig.IsClusterMode = config.GetBool("CACHE_REDIS_IS_CLUSTER_MODE")

	return redisConfig
}

// injectURLCredentials returns rawURL with username/password embedded as
// userinfo, when there is something to embed and the URL carries none of its
// own. URL-embedded credentials win, and a URL go-redis cannot parse is
// returned untouched so the storage reports it exactly as before.
func injectURLCredentials(rawURL, username, password string) string {
	if username == "" && password == "" {
		return rawURL
	}

	opt, err := goredis.ParseURL(rawURL)
	if err != nil || opt.Username != "" || opt.Password != "" {
		return rawURL
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	if password == "" {
		u.User = url.User(username)
	} else {
		u.User = url.UserPassword(username, password)
	}
	return u.String()
}
