// Package cache provides an optional caching module that can be registered
// with the application when required. The module exposes a single
// contract.Cache backed by one configurable driver, so applications can swap
// cache backends without changing business logic.
//
// # Configuration
//
// Configure via environment variables:
//
//	CACHE_DRIVER=redis                 # memory (default), redis, badger, bbolt, or a custom driver
//	CACHE_PREFIX=myapp                 # Key prefix (falls back to APP_NAME)
//	CACHE_TTL=2h                       # Default TTL, applied when a caller passes ttl 0
//	CACHE_REDIS_URL=redis://host:6379  # Redis URL (environment-only, wins over host/port)
//	CACHE_REDIS_HOST=127.0.0.1         # Redis host (used when no URL is set)
//	CACHE_REDIS_PORT=6379              # Redis port
//	CACHE_REDIS_USERNAME=svc           # Redis username (environment-only)
//	CACHE_REDIS_PASSWORD=secret        # Redis password (environment-only)
//
// Or from Go code through goe.Options.Cache — every CACHE_* key has a
// matching Option (CACHE_REDIS_POOL_SIZE is cache.WithRedisPoolSize), and
// code wins over the environment:
//
//	goe.New(goe.Options{
//	    Cache: []cache.Option{
//	        cache.WithDriver("redis"),
//	        cache.WithTTL(30 * time.Minute),
//	        cache.WithRedisHost("redis.internal"),
//	    },
//	})
//
// Credentials are the exception: CACHE_REDIS_URL, CACHE_REDIS_USERNAME and
// CACHE_REDIS_PASSWORD have no Option. Secrets stay in the environment and
// are applied to whichever endpoint wins — including one chosen in code with
// cache.WithRedisHost.
//
// # Default TTL
//
// CACHE_TTL / cache.WithTTL set the expiration used when a caller passes
// ttl == 0 to Set, Add or Remember. Without a configured default, ttl == 0
// keeps meaning "no expiration". Forever and RememberForever always store
// without expiration. Keys created by Increment/Decrement never expire; what
// happens to an existing key's expiration depends on the driver — see
// Atomicity below.
//
// # Flush and the key prefix
//
// Every key is stored as "<prefix>:<key>". The prefix is CACHE_PREFIX, or
// APP_NAME when that is not set; when neither is set there is no prefix and
// keys are stored as given.
//
// Flush deletes what the cache owns. With a prefix on the redis driver that
// is the keys under the prefix and nothing else: they are found with SCAN and
// removed with UNLINK, so job queues, locks and anything else in the same
// database stay. Without a prefix the cache cannot tell its keys from anybody
// else's, and Flush resets the whole store — on redis that is FLUSHDB on the
// selected database. An application that shares one Redis database between
// the cache and the job or lock modules should therefore set CACHE_PREFIX or
// APP_NAME, and should not choose a prefix that other keys start with: the
// job module's keys begin with "goe:job:" and the lock module's with "lock:"
// by default. The embedded drivers (memory, badger, bbolt) are private to the
// process, and Flush always resets them.
//
// CACHE_REDIS_RESET is a different switch: it runs FLUSHDB once, when the
// store connects.
//
// # Typed access
//
// Package-level generics remove the pointer dance of the contract.Cache
// methods (Go interfaces cannot carry type-parameterized methods):
//
//	user, found, err := cache.Get[User](c, "user:1")
//	stats, err := cache.Remember(c, "stats", time.Minute, computeStats)
//
// Get and Pull report found=false with a zero value on a miss; GetOr
// substitutes a fallback; Remember keeps the untyped method's singleflight
// deduplication and default-TTL handling.
//
// # Atomicity
//
// Add, Pull and Increment/Decrement are compound operations. On a store that
// implements contract.AtomicCacheStore — the builtin redis driver — each one
// executes as a single server-side command (SET NX, GETDEL, INCRBY), making
// it atomic across every process sharing the cache. Increment then leaves an
// existing key's expiration untouched, so a counter seeded with
//
//	c.Add("attempts:"+id, 0, window) // ignore "key already exists"
//	n, _ := c.Increment("attempts:" + id)
//
// expires with its window — the classic rate-limiter shape. GETDEL requires
// Redis 6.2+, and the atomicity is per-key on a healthy shard: asynchronous
// replication means a failover can lose the most recent writes.
//
// On the embedded drivers (memory, badger, bbolt) the same operations are
// serialized with an in-process lock instead. That is just as correct there,
// because the process owning an embedded store is its only writer — but the
// emulated Increment cannot read a key's remaining TTL, so it stores the
// counter without expiration. Custom drivers opt into the native path by
// implementing contract.AtomicCacheStore on their store; the cache detects
// the capability automatically.
//
// # Custom drivers
//
// Register additional backends with cache.WithCustomDriver and select them
// like any builtin. The factory reads its settings through the same layered
// configuration built-in drivers use:
//
//	goe.New(goe.Options{
//	    Cache: []cache.Option{
//	        cache.WithDriver("mystore"),
//	        cache.WithCustomDriver("mystore", NewMyStore),
//	    },
//	})
//
// # Migration from v2.4 (multi-store removal)
//
// v2.5 removed the multi-store layer: there is one cache per application,
// selected by CACHE_DRIVER. Stores never had per-store connections, so this
// removes aliases, not capability.
//
//   - CACHE_STORE=redis            -> CACHE_DRIVER=redis
//   - cache.WithStore("redis")     -> cache.WithDriver("redis")
//   - cache.WithStoreDriver/...    -> removed (per-store keys fail startup)
//   - contract.CacheManager        -> inject contract.Cache directly
//   - goe.Cache().Store().Set(...) -> goe.Cache().Set(...)
//   - CacheManager.Extend(...)     -> cache.WithCustomDriver(...)
//
// CACHE_STORE and CACHE_{name}_DRIVER in the environment fail startup
// validation with a migration message rather than being silently ignored.
package cache
