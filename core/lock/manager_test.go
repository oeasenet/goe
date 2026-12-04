package lock

import (
	"context"
	"errors"
	"runtime"
	"strconv"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

func TestNewManager(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
		PoolSize:           10,
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	// Manager should be created successfully
	assert.NotNil(t, manager)
	assert.NotEmpty(t, manager.Pools())
	assert.Equal(t, "single", manager.Mode())
}

func TestManager_Health(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	ctx := context.Background()
	err = manager.Health(ctx)
	require.NoError(t, err)
}

func TestManager_NewMutex(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	// Clean up using the pool
	pool := manager.Pools()[0]
	if cp, ok := pool.(*ClientPool); ok {
		cleanupKeys(t, cp.Client(), "test:lock:*")
		defer cleanupKeys(t, cp.Client(), "test:lock:*")
	}

	// Create mutex
	mutex := manager.NewMutex("my-resource")
	require.NotNil(t, mutex)

	// Name should have prefix
	assert.Equal(t, "test:lock:my-resource", mutex.Name())

	// Should be able to lock
	ctx := context.Background()
	err = mutex.Lock(ctx)
	require.NoError(t, err)

	// Should be able to unlock
	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

func TestManager_NewMutexWithOptions(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	// Clean up using the pool
	pool := manager.Pools()[0]
	if cp, ok := pool.(*ClientPool); ok {
		cleanupKeys(t, cp.Client(), "test:lock:*")
		defer cleanupKeys(t, cp.Client(), "test:lock:*")
	}

	// Create mutex with custom options
	mutex := manager.NewMutex("custom-resource",
		contract.WithExpiry(10*time.Second),
		contract.WithTries(5),
		contract.WithRetryDelay(100*time.Millisecond),
	)
	require.NotNil(t, mutex)

	ctx := context.Background()
	err = mutex.Lock(ctx)
	require.NoError(t, err)

	// TTL should reflect custom expiry
	ttl := mutex.TTL()
	assert.True(t, ttl > 0)
	assert.True(t, ttl <= 10*time.Second)

	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

func TestManager_Stats(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	// Clean up using the pool
	pool := manager.Pools()[0]
	if cp, ok := pool.(*ClientPool); ok {
		cleanupKeys(t, cp.Client(), "test:lock:*")
		defer cleanupKeys(t, cp.Client(), "test:lock:*")
	}

	ctx := context.Background()

	// Initial stats should be zero
	stats, err := manager.Stats(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(0), stats.ActiveLocks)
	assert.Equal(t, int64(0), stats.TotalAcquired)
	assert.Equal(t, int64(0), stats.TotalReleased)
	assert.True(t, stats.BackendLatency > 0)

	// Acquire a lock
	mutex := manager.NewMutex("stats-test")
	err = mutex.Lock(ctx)
	require.NoError(t, err)

	// Stats should reflect the acquired lock
	stats, err = manager.Stats(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), stats.ActiveLocks)
	assert.Equal(t, int64(1), stats.TotalAcquired)

	// Release the lock
	err = mutex.Unlock(ctx)
	require.NoError(t, err)

	// Stats should reflect the released lock
	stats, err = manager.Stats(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(0), stats.ActiveLocks)
	assert.Equal(t, int64(1), stats.TotalReleased)
}

// TestManager_NewMutexDoesNotRetainMutexes guards a leak. The manager stored
// every mutex it handed out in a map keyed by lock name that nothing read and
// nothing deleted from, so an application locking per entity ("user:123",
// "order:9f2c…") grew that map for as long as the process lived.
func TestManager_NewMutexDoesNotRetainMutexes(t *testing.T) {
	// No pools and no Redis: creating a mutex touches neither.
	manager := &Manager{config: DefaultConfig(), logger: &testLogger{}}

	// The mutexes are created in a helper so that no local variable of this
	// frame keeps one alive.
	handles := func() []weak.Pointer[Mutex] {
		out := make([]weak.Pointer[Mutex], 0, 100)
		for i := range 100 {
			mutex := manager.NewMutex("user:" + strconv.Itoa(i))
			out = append(out, weak.Make(mutex.(*trackedMutex).Mutex))
		}
		return out
	}()

	collected := func() bool {
		runtime.GC()
		for _, h := range handles {
			if h.Value() != nil {
				return false
			}
		}
		return true
	}

	deadline := time.Now().Add(10 * time.Second)
	for !collected() {
		if time.Now().After(deadline) {
			t.Fatal("mutexes are still reachable after the caller dropped them: the manager retains them")
		}
		time.Sleep(10 * time.Millisecond)
	}
	runtime.KeepAlive(manager)
}

// TestManager_ActiveLocksFollowsEveryEnding checks that ActiveLocks goes back
// down exactly once however a lock ends. It was decremented only by an Unlock
// that returned nil, so a lock that ended any other way — lost on Extend, or
// found expired by Unlock — stayed counted as active for good.
func TestManager_ActiveLocksFollowsEveryEnding(t *testing.T) {
	ctx := context.Background()

	setup := func(t *testing.T) (*Manager, *fakePool, contract.Mutex) {
		t.Helper()
		pool := newFakePool("a")
		cfg := DefaultConfig()
		cfg.DefaultKeyPrefix = "test:lock:"
		manager := &Manager{pools: []Pool{pool}, config: cfg, logger: &testLogger{}}
		mutex := manager.NewMutex("stats")
		require.NoError(t, mutex.Lock(ctx))
		require.Equal(t, int64(1), manager.activeLocks.Load())
		return manager, pool, mutex
	}

	t.Run("released", func(t *testing.T) {
		manager, _, mutex := setup(t)

		require.NoError(t, mutex.Unlock(ctx))
		assert.Equal(t, int64(0), manager.activeLocks.Load())
		assert.Equal(t, int64(1), manager.totalReleased.Load())

		// A second Unlock has nothing to end.
		assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
		assert.Equal(t, int64(0), manager.activeLocks.Load())
		assert.Equal(t, int64(1), manager.totalReleased.Load())
	})

	t.Run("found expired by Unlock", func(t *testing.T) {
		manager, pool, mutex := setup(t)
		pool.drop(mutex.Name())

		assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
		assert.Equal(t, int64(0), manager.activeLocks.Load(), "the lock is over; it must not stay active")
		assert.Equal(t, int64(0), manager.totalReleased.Load(), "nothing was released")
	})

	t.Run("lost on Extend, then Unlock", func(t *testing.T) {
		manager, pool, mutex := setup(t)
		pool.drop(mutex.Name())

		assert.ErrorIs(t, mutex.Extend(ctx), ErrLockExtendFailed)
		assert.Equal(t, int64(0), manager.activeLocks.Load(), "the lock is over; it must not stay active")

		assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
		assert.Equal(t, int64(0), manager.activeLocks.Load(), "one lock ends once")
	})

	t.Run("Extend that could not reach the backend", func(t *testing.T) {
		manager, pool, mutex := setup(t)
		pool.setDown(errors.New("dial tcp: connection refused"))

		require.Error(t, mutex.Extend(ctx))
		assert.Equal(t, int64(1), manager.activeLocks.Load(), "the lock is still held")

		pool.setDown(nil)
		require.NoError(t, mutex.Unlock(ctx))
		assert.Equal(t, int64(0), manager.activeLocks.Load())
		assert.Equal(t, int64(1), manager.totalReleased.Load())
	})

	t.Run("Unlock that could not reach the backend", func(t *testing.T) {
		manager, pool, mutex := setup(t)
		pool.setDown(errors.New("dial tcp: connection refused"))

		require.Error(t, mutex.Unlock(ctx))
		assert.Equal(t, int64(0), manager.activeLocks.Load(), "the mutex has let go")
		assert.Equal(t, int64(0), manager.totalReleased.Load(), "nothing was released")
	})

	t.Run("locked again after an expiry nobody reported", func(t *testing.T) {
		manager, pool, mutex := setup(t)
		pool.drop(mutex.Name())

		require.NoError(t, mutex.Lock(ctx))
		assert.Equal(t, int64(1), manager.activeLocks.Load(), "one mutex is one active lock")
		assert.Equal(t, int64(2), manager.totalAcquired.Load())

		require.NoError(t, mutex.Unlock(ctx))
		assert.Equal(t, int64(0), manager.activeLocks.Load())
	})
}

func TestManager_Close(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}

	ctx := context.Background()

	// Close manager
	err = manager.Close(ctx)
	require.NoError(t, err)

	// Operations should fail after close
	err = manager.Health(ctx)
	assert.Error(t, err)
}

func TestManager_InvalidConnection(t *testing.T) {
	logger := &testLogger{t: t}

	// Port 1 is reserved and refuses immediately. An unresolvable hostname was
	// used here before, which cost ~1.8s of DNS timeout and would silently stop
	// testing anything on a resolver that wildcards NXDOMAIN.
	config := &Config{
		RedisURL: "redis://127.0.0.1:1/0",
	}

	_, err := NewManager(config, logger)
	assert.Error(t, err)
}

func TestManager_RedlockMode(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	// Test Redlock mode with multiple URLs
	// Note: For true Redlock, these should be independent Redis instances.
	// This test verifies the configuration and pool creation.
	config := &Config{
		RedisURLs: []string{
			"redis://" + testRedisAddr + "/0",
			"redis://" + testRedisAddr + "/1",
			"redis://" + testRedisAddr + "/2",
		},
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	// Should have 3 pools (Redlock mode)
	assert.Len(t, manager.Pools(), 3)
	assert.Equal(t, "redlock", manager.Mode())

	ctx := context.Background()

	// Health check should pass if quorum is healthy
	err = manager.Health(ctx)
	require.NoError(t, err)

	// Verify all pools are functional
	for i, pool := range manager.Pools() {
		err := pool.Ping(ctx)
		assert.NoError(t, err, "Pool %d should be healthy", i)
	}

	// Clean up
	cleanupPoolKeys(t, manager.Pools(), "test:lock:*")
	defer cleanupPoolKeys(t, manager.Pools(), "test:lock:*")

	// Test lock acquisition with Redlock (using different DBs simulates independent instances)
	mutex := manager.NewMutex("redlock-test")
	err = mutex.Lock(ctx)
	require.NoError(t, err)

	// Verify lock is held
	ttl := mutex.TTL()
	assert.True(t, ttl > 0, "Lock should have positive TTL")

	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

func TestManager_SinglePoolLock(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:single:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	ctx := context.Background()

	// Clean up
	pool := manager.Pools()[0]
	if cp, ok := pool.(*ClientPool); ok {
		cleanupKeys(t, cp.Client(), "test:lock:single:*")
		defer cleanupKeys(t, cp.Client(), "test:lock:single:*")
	}

	// Test single-pool lock acquisition
	mutex := manager.NewMutex("single-pool-test")
	err = mutex.Lock(ctx)
	require.NoError(t, err)

	// Verify lock is held
	ttl := mutex.TTL()
	assert.True(t, ttl > 0, "Lock should have positive TTL")

	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

func TestCreatePoolFromURL_SingleRedis(t *testing.T) {
	requireRedis(t)

	config := &Config{
		RedisURL: "redis://" + testRedisAddr + "/0",
	}

	pools, mode, err := createPools(config)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() {
		for _, p := range pools {
			_ = p.Close()
		}
	}()

	assert.Len(t, pools, 1)
	assert.Equal(t, "single", mode)
}

func TestCreatePoolFromURL_Redlock(t *testing.T) {
	requireRedis(t)

	config := &Config{
		RedisURLs: []string{
			"redis://" + testRedisAddr + "/0",
			"redis://" + testRedisAddr + "/1",
		},
	}

	pools, mode, err := createPools(config)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() {
		for _, p := range pools {
			_ = p.Close()
		}
	}()

	assert.Len(t, pools, 2)
	assert.Equal(t, "redlock", mode)
}

func TestCreatePoolFromURL_InvalidScheme(t *testing.T) {
	config := &Config{
		RedisURL: "http://localhost:6379",
	}

	_, _, err := createPools(config)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported URL scheme")
}

func TestCreatePoolFromURL_ClusterScheme(t *testing.T) {
	config := &Config{
		RedisURL: "redis-cluster://node1:6379,node2:6379",
	}

	// This will fail to connect, but tests URL parsing
	pools, mode, err := createPools(config)
	if err == nil {
		// If somehow it works (unlikely without real cluster)
		assert.Equal(t, "cluster", mode)
		for _, p := range pools {
			_ = p.Close()
		}
	}
	// Error is expected since no cluster is available
}

func TestCreatePoolFromURL_SentinelScheme(t *testing.T) {
	config := &Config{
		RedisURL: "redis-sentinel://mymaster@sentinel1:26379,sentinel2:26379/0",
	}

	// This will fail to connect, but tests URL parsing
	pools, mode, err := createPools(config)
	if err == nil {
		// If somehow it works (unlikely without real sentinel)
		assert.Equal(t, "sentinel", mode)
		for _, p := range pools {
			_ = p.Close()
		}
	}
	// Error is expected since no sentinel is available
}

func TestCreatePoolFromURL_SentinelMissingMaster(t *testing.T) {
	config := &Config{
		RedisURL: "redis-sentinel://sentinel1:26379,sentinel2:26379/0",
	}

	_, _, err := createPools(config)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "sentinel URL must include master name")
}

func TestCreatePoolFromURL_RedlockWithNonSingleURL(t *testing.T) {
	config := &Config{
		RedisURLs: []string{
			"redis://" + testRedisAddr + "/0",
			"redis-cluster://node1:6379,node2:6379", // Invalid for Redlock
		},
	}

	_, _, err := createPools(config)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "redlock mode requires redis:// or rediss:// URLs")
}

func TestManager_PoolsMethod(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:           "redis://" + testRedisAddr + "/0",
		DefaultExpiry:      8 * time.Second,
		DefaultTries:       32,
		DefaultRetryDelay:  500 * time.Millisecond,
		DefaultDriftFactor: 0.01,
		DefaultKeyPrefix:   "test:lock:",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	pools := manager.Pools()
	assert.NotEmpty(t, pools)
	assert.Len(t, pools, 1)

	// Verify pool is functional
	ctx := context.Background()
	err = pools[0].Ping(ctx)
	assert.NoError(t, err)
}

func TestManager_ModeMethod(t *testing.T) {
	requireRedis(t)

	logger := &testLogger{t: t}

	// Test single mode
	config := &Config{
		RedisURL: "redis://" + testRedisAddr + "/0",
	}

	manager, err := NewManager(config, logger)
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	defer func() { _ = manager.Close(context.Background()) }()

	assert.Equal(t, "single", manager.Mode())
}

func TestManager_DefaultURL(t *testing.T) {
	// An empty RedisURL defaults to localhost:6379, so this only means anything
	// when a local Redis is actually reachable. Without the gate it spent ~1.7s
	// waiting for a connection to fail and then asserted nothing.
	requireRedis(t)

	logger := &testLogger{t: t}

	config := &Config{
		RedisURL:          "", // defaults to localhost:6379
		DefaultExpiry:     8 * time.Second,
		DefaultTries:      32,
		DefaultRetryDelay: 500 * time.Millisecond,
		DefaultKeyPrefix:  "test:lock:",
	}

	manager, err := NewManager(config, logger)
	require.NoError(t, err, "empty RedisURL should fall back to a working local default")
	require.NotNil(t, manager)
	_ = manager.Close(context.Background())
}
