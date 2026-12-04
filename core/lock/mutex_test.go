package lock

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	"go.uber.org/zap"
)

// testLogger implements contract.Logger for testing
type testLogger struct {
	t *testing.T
}

func (l *testLogger) Debug(msg string, args ...any) {
	if l.t != nil {
		l.t.Logf("[DEBUG] %s %v", msg, args)
	}
}
func (l *testLogger) Info(msg string, args ...any) {
	if l.t != nil {
		l.t.Logf("[INFO] %s %v", msg, args)
	}
}
func (l *testLogger) Warn(msg string, args ...any) {
	if l.t != nil {
		l.t.Logf("[WARN] %s %v", msg, args)
	}
}
func (l *testLogger) Error(msg string, args ...any) {
	if l.t != nil {
		l.t.Logf("[ERROR] %s %v", msg, args)
	}
}
func (l *testLogger) Fatal(msg string, args ...any) {
	if l.t != nil {
		l.t.Fatalf("[FATAL] %s %v", msg, args)
	}
}
func (l *testLogger) Debugf(template string, args ...any) {
	if l.t != nil {
		l.t.Logf("[DEBUG] "+template, args...)
	}
}
func (l *testLogger) Infof(template string, args ...any) {
	if l.t != nil {
		l.t.Logf("[INFO] "+template, args...)
	}
}
func (l *testLogger) Warnf(template string, args ...any) {
	if l.t != nil {
		l.t.Logf("[WARN] "+template, args...)
	}
}
func (l *testLogger) Errorf(template string, args ...any) {
	if l.t != nil {
		l.t.Logf("[ERROR] "+template, args...)
	}
}
func (l *testLogger) Fatalf(template string, args ...any) {
	if l.t != nil {
		l.t.Fatalf("[FATAL] "+template, args...)
	}
}
func (l *testLogger) Debugw(msg string, keysAndValues ...any) {
	if l.t != nil {
		l.t.Logf("[DEBUG] %s %v", msg, keysAndValues)
	}
}
func (l *testLogger) Infow(msg string, keysAndValues ...any) {
	if l.t != nil {
		l.t.Logf("[INFO] %s %v", msg, keysAndValues)
	}
}
func (l *testLogger) Warnw(msg string, keysAndValues ...any) {
	if l.t != nil {
		l.t.Logf("[WARN] %s %v", msg, keysAndValues)
	}
}
func (l *testLogger) Errorw(msg string, keysAndValues ...any) {
	if l.t != nil {
		l.t.Logf("[ERROR] %s %v", msg, keysAndValues)
	}
}
func (l *testLogger) Fatalw(msg string, keysAndValues ...any) {
	if l.t != nil {
		l.t.Fatalf("[FATAL] %s %v", msg, keysAndValues)
	}
}
func (l *testLogger) With(keysAndValues ...any) contract.Logger {
	return l
}
func (l *testLogger) WithContext(ctx context.Context) contract.Logger {
	return l
}
func (l *testLogger) WithError(err error) contract.Logger {
	return l
}
func (l *testLogger) GetLogger() *zap.SugaredLogger {
	return nil
}

// getTestRedisClient creates a Redis client for testing
func getTestRedisClient(t *testing.T) *redis.Client {
	t.Helper()
	requireRedis(t)

	client := redis.NewClient(&redis.Options{
		Addr: testRedisAddr,
		DB:   0,
	})

	// Test connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := client.Ping(ctx).Err()
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}

	return client
}

// getTestPool creates a single Pool for testing
func getTestPool(t *testing.T) Pool {
	client := getTestRedisClient(t)
	return NewClientPool(client)
}

// getTestPools creates multiple pools (simulating Redlock with multiple instances)
// Note: In real Redlock, you'd use independent Redis servers
// For testing, we use the same server to verify the algorithm logic
func getTestPools(t *testing.T, count int) []Pool {
	t.Helper()
	requireRedis(t)

	pools := make([]Pool, count)
	for i := range count {
		client := redis.NewClient(&redis.Options{
			Addr: testRedisAddr,
			DB:   i % 16, // Use different DBs to simulate independence
		})

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		err := client.Ping(ctx).Err()
		if err != nil {
			t.Skipf("Redis not available: %v", err)
		}

		pools[i] = NewClientPool(client)
	}
	return pools
}

// closePools closes all pools
func closePools(pools []Pool) {
	for _, p := range pools {
		_ = p.Close()
	}
}

// cleanupKeys removes test keys from Redis
func cleanupKeys(t *testing.T, client *redis.Client, pattern string) {
	ctx := context.Background()
	keys, err := client.Keys(ctx, pattern).Result()
	require.NoError(t, err)

	if len(keys) > 0 {
		err = client.Del(ctx, keys...).Err()
		require.NoError(t, err)
	}
}

// cleanupPoolKeys removes test keys from all pool DBs
func cleanupPoolKeys(t *testing.T, pools []Pool, pattern string) {
	ctx := context.Background()
	for _, p := range pools {
		if cp, ok := p.(*ClientPool); ok {
			keys, err := cp.Client().Keys(ctx, pattern).Result()
			if err == nil && len(keys) > 0 {
				_ = cp.Client().Del(ctx, keys...).Err()
			}
		}
	}
}

func TestMutex_Lock(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	// Clean up before test
	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	mutex := NewMutex("test:lock:basic", []Pool{pool}, logger,
		contract.WithExpiry(5*time.Second),
		contract.WithTries(3),
		contract.WithRetryDelay(100*time.Millisecond),
	)

	ctx := context.Background()

	// Should acquire lock successfully
	err := mutex.Lock(ctx)
	require.NoError(t, err)

	// Lock should be held
	assert.True(t, mutex.acquired)
	assert.False(t, mutex.until.IsZero())
	assert.True(t, mutex.TTL() > 0)

	// Release lock
	err = mutex.Unlock(ctx)
	require.NoError(t, err)

	// Lock should no longer be held
	assert.False(t, mutex.acquired)
}

func TestMutex_TryLock(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	mutex1 := NewMutex("test:lock:trylock", []Pool{pool}, logger,
		contract.WithExpiry(5*time.Second),
	)
	mutex2 := NewMutex("test:lock:trylock", []Pool{pool}, logger,
		contract.WithExpiry(5*time.Second),
	)

	ctx := context.Background()

	// First mutex should acquire lock
	acquired, err := mutex1.TryLock(ctx)
	require.NoError(t, err)
	assert.True(t, acquired)

	// Second mutex should fail to acquire
	acquired, err = mutex2.TryLock(ctx)
	require.NoError(t, err)
	assert.False(t, acquired)

	// Release first lock
	err = mutex1.Unlock(ctx)
	require.NoError(t, err)

	// Now second mutex should acquire
	acquired, err = mutex2.TryLock(ctx)
	require.NoError(t, err)
	assert.True(t, acquired)

	// Clean up
	err = mutex2.Unlock(ctx)
	require.NoError(t, err)
}

func TestMutex_Extend(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	mutex := NewMutex("test:lock:extend", []Pool{pool}, logger,
		contract.WithExpiry(2*time.Second),
	)

	ctx := context.Background()

	// Acquire lock
	err := mutex.Lock(ctx)
	require.NoError(t, err)

	// Wait a bit
	time.Sleep(500 * time.Millisecond)

	originalTTL := mutex.TTL()
	assert.True(t, originalTTL > 0)
	assert.True(t, originalTTL < 2*time.Second)

	// Extend the lock
	err = mutex.Extend(ctx)
	require.NoError(t, err)

	// TTL should be reset
	newTTL := mutex.TTL()
	assert.True(t, newTTL > originalTTL)

	// Release lock
	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

func TestMutex_ExtendWithoutLock(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	logger := &testLogger{t: t}

	mutex := NewMutex("test:lock:extend-no-lock", []Pool{pool}, logger)

	ctx := context.Background()

	// Try to extend without holding lock
	err := mutex.Extend(ctx)
	assert.ErrorIs(t, err, ErrLockNotHeld)
}

func TestMutex_UnlockWithoutLock(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	logger := &testLogger{t: t}

	mutex := NewMutex("test:lock:unlock-no-lock", []Pool{pool}, logger)

	ctx := context.Background()

	// Try to unlock without holding lock
	err := mutex.Unlock(ctx)
	assert.ErrorIs(t, err, ErrLockNotHeld)
}

func TestMutex_ConcurrentAccess(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	const numGoroutines = 10
	const numIterations = 5

	var counter atomic.Int64
	var wg sync.WaitGroup

	for range numGoroutines {
		wg.Go(func() {

			for range numIterations {
				mutex := NewMutex("test:lock:concurrent", []Pool{pool}, logger,
					contract.WithExpiry(5*time.Second),
					contract.WithTries(50),
					contract.WithRetryDelay(50*time.Millisecond),
				)

				ctx := context.Background()

				if err := mutex.Lock(ctx); err != nil {
					t.Logf("Lock failed: %v", err)
					continue
				}

				// Critical section
				current := counter.Load()
				time.Sleep(10 * time.Millisecond) // Simulate work
				counter.Store(current + 1)

				if err := mutex.Unlock(ctx); err != nil {
					t.Logf("Unlock failed: %v", err)
				}
			}
		})
	}

	wg.Wait()

	// All increments should have happened safely
	assert.Equal(t, int64(numGoroutines*numIterations), counter.Load())
}

func TestMutex_ContextCancellation(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	// First, acquire the lock with one mutex
	mutex1 := NewMutex("test:lock:cancel", []Pool{pool}, logger,
		contract.WithExpiry(30*time.Second),
	)

	ctx := context.Background()
	err := mutex1.Lock(ctx)
	require.NoError(t, err)

	// Now try to acquire with a cancelled context
	mutex2 := NewMutex("test:lock:cancel", []Pool{pool}, logger,
		contract.WithExpiry(5*time.Second),
		contract.WithTries(100),
		contract.WithRetryDelay(100*time.Millisecond),
	)

	ctx2, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	err = mutex2.Lock(ctx2)
	assert.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)

	// Clean up
	err = mutex1.Unlock(context.Background())
	require.NoError(t, err)
}

func TestMutex_Name(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	logger := &testLogger{t: t}

	mutex := NewMutex("test:lock:name", []Pool{pool}, logger)
	assert.Equal(t, "test:lock:name", mutex.Name())
}

func TestMutex_CustomValue(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	customValue := "my-custom-lock-value"
	mutex := NewMutex("test:lock:custom-value", []Pool{pool}, logger,
		contract.WithValue(customValue),
		contract.WithExpiry(5*time.Second),
	)

	ctx := context.Background()

	err := mutex.Lock(ctx)
	require.NoError(t, err)

	// Verify the value in Redis
	val, err := client.Get(ctx, "test:lock:custom-value").Result()
	require.NoError(t, err)
	assert.Equal(t, customValue, val)

	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

func TestMutex_TTL(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	mutex := NewMutex("test:lock:ttl", []Pool{pool}, logger,
		contract.WithExpiry(3*time.Second),
	)

	ctx := context.Background()

	// TTL should be 0 when lock is not held
	assert.Equal(t, time.Duration(0), mutex.TTL())

	// Acquire lock
	err := mutex.Lock(ctx)
	require.NoError(t, err)

	// TTL should be positive
	ttl := mutex.TTL()
	assert.True(t, ttl > 0, "TTL should be positive after acquiring lock")
	assert.True(t, ttl <= 3*time.Second, "TTL should not exceed expiry time")

	// Release lock
	err = mutex.Unlock(ctx)
	require.NoError(t, err)

	// TTL should be 0 again
	assert.Equal(t, time.Duration(0), mutex.TTL())
}

func TestMutex_LockExpiry(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	// Create lock with short expiry
	mutex1 := NewMutex("test:lock:expiry", []Pool{pool}, logger,
		contract.WithExpiry(1*time.Second),
	)

	ctx := context.Background()

	err := mutex1.Lock(ctx)
	require.NoError(t, err)

	// Wait for lock to expire
	time.Sleep(1500 * time.Millisecond)

	// Another mutex should be able to acquire
	mutex2 := NewMutex("test:lock:expiry", []Pool{pool}, logger,
		contract.WithExpiry(5*time.Second),
	)

	acquired, err := mutex2.TryLock(ctx)
	require.NoError(t, err)
	assert.True(t, acquired, "Should acquire lock after expiry")

	// Clean up
	err = mutex2.Unlock(ctx)
	require.NoError(t, err)
}

func TestMutex_NoPoolsError(t *testing.T) {
	logger := &testLogger{t: t}

	mutex := NewMutex("test:lock:no-pools", []Pool{}, logger)

	ctx := context.Background()

	// Should return error when no pools available
	err := mutex.Lock(ctx)
	assert.ErrorIs(t, err, ErrNoPoolsAvailable)

	acquired, err := mutex.TryLock(ctx)
	assert.ErrorIs(t, err, ErrNoPoolsAvailable)
	assert.False(t, acquired)
}

func TestMutex_Quorum(t *testing.T) {
	// Test quorum calculation for various pool counts
	tests := []struct {
		pools    int
		expected int
	}{
		{1, 1},
		{2, 2},
		{3, 2},
		{4, 3},
		{5, 3},
	}

	for _, tt := range tests {
		quorum := tt.pools/2 + 1
		assert.Equal(t, tt.expected, quorum, "Quorum for %d pools", tt.pools)
	}
}

// TestMutex_MultiPool tests the Redlock algorithm with multiple pools
func TestMutex_MultiPool(t *testing.T) {
	pools := getTestPools(t, 3)
	defer closePools(pools)

	logger := &testLogger{t: t}

	// Clean up all pools
	defer cleanupPoolKeys(t, pools, "test:lock:*")

	mutex := NewMutex("test:lock:multipool", pools, logger,
		contract.WithExpiry(5*time.Second),
		contract.WithTries(3),
	)

	ctx := context.Background()

	// Should acquire lock successfully (quorum is 2 for 3 pools)
	err := mutex.Lock(ctx)
	require.NoError(t, err)

	assert.True(t, mutex.acquired)
	assert.Equal(t, 2, mutex.quorum)

	// Release lock
	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

// TestMutex_TryLockSucceedsOnQuorumWithOnePoolDown guards Redlock's reason for
// existing. The multi-pool acquire reports the last error of any single pool
// alongside its success count. Lock only logs that error; TryLock treated it
// as fatal, released the quorum it had just taken and returned the error, so
// with three Redlock URLs and one Redis down TryLock failed every time.
func TestMutex_TryLockSucceedsOnQuorumWithOnePoolDown(t *testing.T) {
	a, b := newFakePool("a"), newFakePool("b")
	pools := []Pool{a, b, newDownPool("c")}

	mutex := NewMutex("test:lock:quorum", pools, &testLogger{},
		contract.WithExpiry(5*time.Second),
	)

	acquired, err := mutex.TryLock(context.Background())
	require.NoError(t, err, "two of three pools took the lock: that is the quorum")
	require.True(t, acquired)
	assert.Positive(t, mutex.TTL())

	// The lock is really held on the two pools that answered.
	for _, p := range []*fakePool{a, b} {
		value, held := p.get("test:lock:quorum")
		assert.True(t, held, "pool %s should hold the lock", p.Name())
		assert.Equal(t, mutex.value, value)
	}

	require.NoError(t, mutex.Unlock(context.Background()))
	for _, p := range []*fakePool{a, b} {
		_, held := p.get("test:lock:quorum")
		assert.False(t, held, "pool %s should have released the lock", p.Name())
	}
}

// TestMutex_TryLockWithoutQuorum covers the calls that end without the lock.
// A backend failure that costs the quorum is an error; a lock somebody else
// holds is (false, nil), also when a pool that could not have changed that is
// down. None of them may leave a partial acquisition behind.
func TestMutex_TryLockWithoutQuorum(t *testing.T) {
	t.Run("too many pools down is an error", func(t *testing.T) {
		a := newFakePool("a")
		pools := []Pool{a, newDownPool("b"), newDownPool("c")}
		mutex := NewMutex("test:lock:noquorum", pools, &testLogger{},
			contract.WithExpiry(5*time.Second),
		)

		acquired, err := mutex.TryLock(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "connection refused")
		assert.False(t, acquired)

		_, held := a.get("test:lock:noquorum")
		assert.False(t, held, "the one pool that answered must be released again")
	})

	t.Run("held by another with one pool down is not an error", func(t *testing.T) {
		// The pool that is down could not have completed a quorum: two of
		// three already answered that another holder has the lock.
		a, b := newFakePool("a"), newFakePool("b")
		for _, p := range []*fakePool{a, b} {
			p.put("test:lock:taken-degraded", "somebody-else")
		}
		mutex := NewMutex("test:lock:taken-degraded", []Pool{a, b, newDownPool("c")}, &testLogger{},
			contract.WithExpiry(5*time.Second),
		)

		acquired, err := mutex.TryLock(context.Background())
		require.NoError(t, err)
		assert.False(t, acquired)
	})

	t.Run("one pool down could have completed the quorum", func(t *testing.T) {
		a, b := newFakePool("a"), newFakePool("b")
		b.put("test:lock:undecided", "somebody-else")
		mutex := NewMutex("test:lock:undecided", []Pool{a, b, newDownPool("c")}, &testLogger{},
			contract.WithExpiry(5*time.Second),
		)

		acquired, err := mutex.TryLock(context.Background())
		require.Error(t, err)
		assert.False(t, acquired)

		_, held := a.get("test:lock:undecided")
		assert.False(t, held, "the one pool that answered must be released again")
	})

	t.Run("held by another is not an error", func(t *testing.T) {
		a, b, c := newFakePool("a"), newFakePool("b"), newFakePool("c")
		for _, p := range []*fakePool{a, b} {
			p.put("test:lock:taken", "somebody-else")
		}
		mutex := NewMutex("test:lock:taken", []Pool{a, b, c}, &testLogger{},
			contract.WithExpiry(5*time.Second),
		)

		acquired, err := mutex.TryLock(context.Background())
		require.NoError(t, err)
		assert.False(t, acquired)

		_, held := c.get("test:lock:taken")
		assert.False(t, held, "the minority pool must be released again")
		for _, p := range []*fakePool{a, b} {
			value, _ := p.get("test:lock:taken")
			assert.Equal(t, "somebody-else", value, "the other holder's lock must be left alone")
		}
	})
}

// TestMutex_UnlockReportsWhatHappened covers the outcomes Unlock used to
// flatten into nil. The release script's error and its 0 result ("not yours")
// were both discarded, so Unlock reported success when the lock had expired
// and been taken over, and when Redis could not be reached at all.
func TestMutex_UnlockReportsWhatHappened(t *testing.T) {
	const key = "test:lock:unlock"
	ctx := context.Background()

	lock := func(t *testing.T, pools ...Pool) *Mutex {
		t.Helper()
		mutex := NewMutex(key, pools, &testLogger{}, contract.WithExpiry(5*time.Second))
		require.NoError(t, mutex.Lock(ctx))
		return mutex
	}

	t.Run("released", func(t *testing.T) {
		pool := newFakePool("a")
		mutex := lock(t, pool)

		require.NoError(t, mutex.Unlock(ctx))
		_, held := pool.get(key)
		assert.False(t, held)
	})

	t.Run("expired and taken over by another holder", func(t *testing.T) {
		pool := newFakePool("a")
		mutex := lock(t, pool)
		pool.put(key, "somebody-else")

		assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
		value, _ := pool.get(key)
		assert.Equal(t, "somebody-else", value, "the new holder's lock must be left alone")
	})

	t.Run("expired", func(t *testing.T) {
		pool := newFakePool("a")
		mutex := lock(t, pool)
		pool.drop(key)

		assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
	})

	t.Run("backend failure", func(t *testing.T) {
		pool := newFakePool("a")
		mutex := lock(t, pool)
		down := errors.New("dial tcp: connection refused")
		pool.setDown(down)

		err := mutex.Unlock(ctx)
		require.ErrorIs(t, err, down)
		assert.NotErrorIs(t, err, ErrLockNotHeld,
			"an unreachable backend is not the same answer as a lock that was lost")

		// The mutex has let go either way: the key is left to its expiry.
		assert.Zero(t, mutex.TTL())
		assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
	})

	t.Run("quorum released with one pool down", func(t *testing.T) {
		a, b, c := newFakePool("a"), newFakePool("b"), newFakePool("c")
		mutex := lock(t, a, b, c)
		c.setDown(errors.New("dial tcp: connection refused"))

		require.NoError(t, mutex.Unlock(ctx), "two of three pools deleted the key")
	})

	t.Run("no quorum released", func(t *testing.T) {
		a, b, c := newFakePool("a"), newFakePool("b"), newFakePool("c")
		mutex := lock(t, a, b, c)
		a.put(key, "somebody-else")
		b.put(key, "somebody-else")

		assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
		_, held := c.get(key)
		assert.False(t, held, "the pool that still had the key is released")
	})

	t.Run("lost on a quorum while another pool is down", func(t *testing.T) {
		// The pool that is down cannot change the answer: two of three
		// already said the lock belongs to somebody else.
		a, b, c := newFakePool("a"), newFakePool("b"), newFakePool("c")
		mutex := lock(t, a, b, c)
		a.put(key, "somebody-else")
		b.put(key, "somebody-else")
		c.setDown(errors.New("dial tcp: connection refused"))

		err := mutex.Unlock(ctx)
		assert.ErrorIs(t, err, ErrLockNotHeld)
	})

	t.Run("a pool that is down could have completed the quorum", func(t *testing.T) {
		a, b, c := newFakePool("a"), newFakePool("b"), newFakePool("c")
		mutex := lock(t, a, b, c)
		b.put(key, "somebody-else")
		down := errors.New("dial tcp: connection refused")
		c.setDown(down)

		err := mutex.Unlock(ctx)
		require.ErrorIs(t, err, down)
		assert.NotErrorIs(t, err, ErrLockNotHeld)
	})
}

// TestMutex_UnlockWithCancelledContext is the `defer mu.Unlock(ctx)` case with
// a request context: by the time the handler returns the context is often
// done. The release ran on that context, so it never reached Redis, Unlock
// returned nil, and the key stayed set for its whole expiry.
func TestMutex_UnlockWithCancelledContext(t *testing.T) {
	const key = "test:lock:unlock-cancelled"

	for _, n := range []int{1, 3} {
		pools := make([]Pool, n)
		fakes := make([]*fakePool, n)
		for i := range n {
			fakes[i] = newFakePool(strconv.Itoa(i))
			pools[i] = fakes[i]
		}
		mutex := NewMutex(key, pools, &testLogger{}, contract.WithExpiry(5*time.Second))
		require.NoError(t, mutex.Lock(context.Background()))

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		require.NoError(t, mutex.Unlock(ctx))
		for _, p := range fakes {
			_, held := p.get(key)
			assert.False(t, held, "%d pool(s): the key must be deleted although the context was cancelled", n)
		}
	}
}

// TestMutex_UnlockWithCancelledContext_Redis is the same case against a real
// server, because it rests on how go-redis treats a context that is done.
func TestMutex_UnlockWithCancelledContext_Redis(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()
	client := pool.(*ClientPool).Client()

	const key = "test:lock:unlock-cancelled-redis"
	cleanupKeys(t, client, key)
	defer cleanupKeys(t, client, key)

	mutex := NewMutex(key, []Pool{pool}, &testLogger{t: t}, contract.WithExpiry(30*time.Second))
	require.NoError(t, mutex.Lock(context.Background()))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, mutex.Unlock(ctx))

	exists, err := client.Exists(context.Background(), key).Result()
	require.NoError(t, err)
	assert.Zero(t, exists, "the key must be deleted although the caller's context was cancelled")
}

// TestMutex_UnlockAfterTakeover_Redis runs the takeover case against a real
// server: the release script answers 0 and Unlock must say so.
func TestMutex_UnlockAfterTakeover_Redis(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()
	client := pool.(*ClientPool).Client()

	const key = "test:lock:unlock-takeover-redis"
	ctx := context.Background()
	cleanupKeys(t, client, key)
	defer cleanupKeys(t, client, key)

	mutex := NewMutex(key, []Pool{pool}, &testLogger{t: t}, contract.WithExpiry(30*time.Second))
	require.NoError(t, mutex.Lock(ctx))

	// The lock expires and another holder takes it.
	require.NoError(t, client.Set(ctx, key, "somebody-else", 30*time.Second).Err())

	assert.ErrorIs(t, mutex.Unlock(ctx), ErrLockNotHeld)
	value, err := client.Get(ctx, key).Result()
	require.NoError(t, err)
	assert.Equal(t, "somebody-else", value)
}

// TestMutex_FailedLockLeavesNoKeyBehind: an acquisition that fails because the
// caller's context ended while the reply was on its way has still set the key.
// The clean-up release ran on the same dead context and did nothing, so a
// lock nobody held blocked everyone else for its full expiry.
func TestMutex_FailedLockLeavesNoKeyBehind(t *testing.T) {
	const key = "test:lock:abandoned"

	pool := newFakePool("a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The context ends after Redis has set the key and before the reply
	// reaches the caller.
	pool.onSetNX = cancel

	mutex := NewMutex(key, []Pool{pool}, &testLogger{}, contract.WithExpiry(5*time.Second))
	require.ErrorIs(t, mutex.Lock(ctx), context.Canceled)

	_, held := pool.get(key)
	assert.False(t, held, "the key of a failed acquisition must not outlive it")
}

// TestMutex_ExtendFailure separates the two reasons Extend can fail. When the
// backend answers that the lock is gone, the mutex lets go. When the backend
// could not be asked — a cancelled context, a connection error — the lock may
// well still be held, yet the mutex used to forget it: the key then stayed in
// Redis for its full expiry with no way left to release it, because Unlock
// answered ErrLockNotHeld.
func TestMutex_ExtendFailure(t *testing.T) {
	const key = "test:lock:extend"
	bg := context.Background()

	t.Run("lock lost", func(t *testing.T) {
		pool := newFakePool("a")
		mutex := NewMutex(key, []Pool{pool}, &testLogger{}, contract.WithExpiry(5*time.Second))
		require.NoError(t, mutex.Lock(bg))
		pool.drop(key)

		assert.ErrorIs(t, mutex.Extend(bg), ErrLockExtendFailed)
		assert.Zero(t, mutex.TTL())
		assert.ErrorIs(t, mutex.Unlock(bg), ErrLockNotHeld)
	})

	t.Run("cancelled context keeps the lock", func(t *testing.T) {
		pool := newFakePool("a")
		mutex := NewMutex(key, []Pool{pool}, &testLogger{}, contract.WithExpiry(5*time.Second))
		require.NoError(t, mutex.Lock(bg))

		ctx, cancel := context.WithCancel(bg)
		cancel()
		err := mutex.Extend(ctx)
		require.ErrorIs(t, err, ErrLockExtendFailed)
		require.ErrorIs(t, err, context.Canceled)

		assert.Positive(t, mutex.TTL(), "the lock was not extended, but it is still held")
		require.NoError(t, mutex.Unlock(bg), "a lock that is still held must still be releasable")
		_, held := pool.get(key)
		assert.False(t, held)
	})

	t.Run("backend failure keeps the lock", func(t *testing.T) {
		pool := newFakePool("a")
		mutex := NewMutex(key, []Pool{pool}, &testLogger{}, contract.WithExpiry(5*time.Second))
		require.NoError(t, mutex.Lock(bg))

		down := errors.New("dial tcp: connection refused")
		pool.setDown(down)
		err := mutex.Extend(bg)
		require.ErrorIs(t, err, ErrLockExtendFailed)
		require.ErrorIs(t, err, down)

		pool.setDown(nil)
		require.NoError(t, mutex.Extend(bg), "the backend is back and the lock was never lost")
		require.NoError(t, mutex.Unlock(bg))
	})

	t.Run("lost on a quorum while another pool is down", func(t *testing.T) {
		a, b, c := newFakePool("a"), newFakePool("b"), newFakePool("c")
		mutex := NewMutex(key, []Pool{a, b, c}, &testLogger{}, contract.WithExpiry(5*time.Second))
		require.NoError(t, mutex.Lock(bg))

		a.drop(key)
		b.drop(key)
		down := errors.New("dial tcp: connection refused")
		c.setDown(down)

		err := mutex.Extend(bg)
		require.ErrorIs(t, err, ErrLockExtendFailed)
		assert.NotErrorIs(t, err, down, "two of three answered: the pool that is down cannot change that")
		assert.Zero(t, mutex.TTL())
	})
}

// TestMutex_RetryDelay tests the exponential backoff with jitter
func TestMutex_RetryDelay(t *testing.T) {
	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	logger := &testLogger{t: t}

	mutex := NewMutex("test:lock:retry", []Pool{pool}, logger,
		contract.WithRetryDelay(50*time.Millisecond),
	)

	// Test retry delay calculation
	delay0 := mutex.calculateRetryDelay(0)
	delay1 := mutex.calculateRetryDelay(1)
	delay2 := mutex.calculateRetryDelay(2)

	// Delays should increase (with some jitter)
	// Base delay is 50ms, with exponential backoff 1.5x
	// delay0 ≈ 50ms (±25% jitter)
	// delay1 ≈ 75ms (±25% jitter)
	// delay2 ≈ 112ms (±25% jitter)
	assert.True(t, delay0 > 25*time.Millisecond && delay0 < 100*time.Millisecond)
	assert.True(t, delay1 > delay0/2) // Should generally be higher than delay0
	assert.True(t, delay2 <= DefaultRetryDelayMax)
}

// TestMutex_RetryDelayHonoursConfiguredDelay guards the documented default.
// The backoff was capped at DefaultRetryDelayMax (250ms) whatever the mutex
// was configured with, so the 500ms default and any LOCK_DEFAULT_RETRY_DELAY
// above 250ms were cut to 250ms: a contended Lock retried twice as often as
// configured and gave up in half the time.
func TestMutex_RetryDelayHonoursConfiguredDelay(t *testing.T) {
	for _, configured := range []time.Duration{500 * time.Millisecond, 2 * time.Second} {
		mutex := NewMutex("test:lock:retry-configured", nil, &testLogger{},
			contract.WithRetryDelay(configured),
		)

		// The jitter is ±25%, and it is random: sample every attempt of a
		// default-sized retry budget several times over.
		for range 20 {
			for attempt := range 32 {
				delay := mutex.calculateRetryDelay(attempt)
				assert.GreaterOrEqual(t, delay, configured-configured/4,
					"attempt %d waited %v with a configured delay of %v", attempt, delay, configured)
				assert.LessOrEqual(t, delay, configured+configured/4,
					"attempt %d waited %v with a configured delay of %v", attempt, delay, configured)
			}
		}
	}
}

// TestMutex_RetryDelayBacksOffBelowCeiling pins the behaviour the fix must
// not change: a delay shorter than DefaultRetryDelayMax still grows by 1.5x
// per attempt until it reaches that ceiling.
func TestMutex_RetryDelayBacksOffBelowCeiling(t *testing.T) {
	mutex := NewMutex("test:lock:retry-backoff", nil, &testLogger{},
		contract.WithRetryDelay(50*time.Millisecond),
	)

	for range 20 {
		first := mutex.calculateRetryDelay(0)
		assert.GreaterOrEqual(t, first, 37*time.Millisecond)
		assert.LessOrEqual(t, first, 63*time.Millisecond)

		// 50ms * 1.5^10 is far past the ceiling, so this is the ceiling ±25%.
		late := mutex.calculateRetryDelay(10)
		assert.GreaterOrEqual(t, late, DefaultRetryDelayMax-DefaultRetryDelayMax/4)
		assert.LessOrEqual(t, late, DefaultRetryDelayMax+DefaultRetryDelayMax/4)
	}
}

// TestMutex_ClockDrift tests clock drift compensation
func TestMutex_ClockDrift(t *testing.T) {
	requireRedis(t)

	pool := getTestPool(t)
	defer func() { _ = pool.Close() }()

	client := pool.(*ClientPool).Client()
	logger := &testLogger{t: t}

	cleanupKeys(t, client, "test:lock:*")
	defer cleanupKeys(t, client, "test:lock:*")

	expiry := 10 * time.Second
	mutex := NewMutex("test:lock:drift", []Pool{pool}, logger,
		contract.WithExpiry(expiry),
		contract.WithDriftFactor(0.01), // 1% drift factor
	)

	ctx := context.Background()

	err := mutex.Lock(ctx)
	require.NoError(t, err)

	// The TTL should be less than expiry due to clock drift compensation
	// drift = expiry * 0.01 + 2ms = 100ms + 2ms = 102ms
	// So TTL should be less than expiry - drift
	ttl := mutex.TTL()
	assert.True(t, ttl < expiry, "TTL should be less than expiry due to drift compensation")

	err = mutex.Unlock(ctx)
	require.NoError(t, err)
}

// Benchmark tests with Pool interface

func BenchmarkMutex_Lock(b *testing.B) {
	client := redis.NewClient(&redis.Options{
		Addr: testRedisAddr,
		DB:   0,
	})
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		b.Skipf("Redis not available: %v", err)
	}

	pool := NewClientPool(client)
	logger := &testLogger{t: nil}

	b.ResetTimer()
	for b.Loop() {
		mutex := NewMutex("bench:lock", []Pool{pool}, logger,
			contract.WithExpiry(5*time.Second),
			contract.WithTries(1),
		)

		if err := mutex.Lock(ctx); err != nil {
			continue
		}
		_ = mutex.Unlock(ctx)
	}
}

func BenchmarkMutex_TryLock(b *testing.B) {
	client := redis.NewClient(&redis.Options{
		Addr: testRedisAddr,
		DB:   0,
	})
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		b.Skipf("Redis not available: %v", err)
	}

	pool := NewClientPool(client)
	logger := &testLogger{t: nil}

	b.ResetTimer()
	for b.Loop() {
		mutex := NewMutex("bench:trylock", []Pool{pool}, logger,
			contract.WithExpiry(5*time.Second),
		)

		acquired, _ := mutex.TryLock(ctx)
		if acquired {
			_ = mutex.Unlock(ctx)
		}
	}
}

func BenchmarkMutex_Extend(b *testing.B) {
	client := redis.NewClient(&redis.Options{
		Addr: testRedisAddr,
		DB:   0,
	})
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		b.Skipf("Redis not available: %v", err)
	}

	pool := NewClientPool(client)
	logger := &testLogger{t: nil}

	mutex := NewMutex("bench:extend", []Pool{pool}, logger,
		contract.WithExpiry(30*time.Second),
	)

	if err := mutex.Lock(ctx); err != nil {
		b.Fatalf("Failed to acquire lock: %v", err)
	}
	defer func() { _ = mutex.Unlock(ctx) }()

	b.ResetTimer()
	for b.Loop() {
		if err := mutex.Extend(ctx); err != nil {
			b.Fatalf("Failed to extend lock: %v", err)
		}
	}
}

func BenchmarkMutex_LockUnlock_Parallel(b *testing.B) {
	client := redis.NewClient(&redis.Options{
		Addr:     testRedisAddr,
		DB:       0,
		PoolSize: 50,
	})
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		b.Skipf("Redis not available: %v", err)
	}

	pool := NewClientPool(client)
	logger := &testLogger{t: nil}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			// Use unique key per goroutine iteration to avoid contention
			key := "bench:parallel:" + string(rune(i%100))
			mutex := NewMutex(key, []Pool{pool}, logger,
				contract.WithExpiry(5*time.Second),
				contract.WithTries(1),
			)

			if err := mutex.Lock(ctx); err == nil {
				_ = mutex.Unlock(ctx)
			}
			i++
		}
	})
}

func BenchmarkMutex_Contention(b *testing.B) {
	client := redis.NewClient(&redis.Options{
		Addr:     testRedisAddr,
		DB:       0,
		PoolSize: 50,
	})
	defer func() { _ = client.Close() }()

	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		b.Skipf("Redis not available: %v", err)
	}

	// Clean up any stale locks
	client.Del(ctx, "bench:contention")

	pool := NewClientPool(client)
	logger := &testLogger{t: nil}

	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			// All goroutines compete for the same lock
			mutex := NewMutex("bench:contention", []Pool{pool}, logger,
				contract.WithExpiry(100*time.Millisecond),
				contract.WithTries(10),
				contract.WithRetryDelay(5*time.Millisecond),
			)

			if err := mutex.Lock(ctx); err == nil {
				// Short critical section
				time.Sleep(1 * time.Microsecond)
				_ = mutex.Unlock(ctx)
			}
		}
	})
}

func BenchmarkMutex_ValueGeneration(b *testing.B) {
	b.ResetTimer()
	for b.Loop() {
		_, err := generateRandomValue()
		if err != nil {
			b.Fatalf("Failed to generate value: %v", err)
		}
	}
}

// BenchmarkMutex_MultiPool benchmarks Redlock with multiple pools
func BenchmarkMutex_MultiPool(b *testing.B) {
	// Create 3 pools (using different DBs to simulate independence)
	pools := make([]Pool, 3)
	for i := range 3 {
		client := redis.NewClient(&redis.Options{
			Addr: testRedisAddr,
			DB:   i,
		})
		ctx := context.Background()
		if err := client.Ping(ctx).Err(); err != nil {
			b.Skipf("Redis not available: %v", err)
		}
		pools[i] = NewClientPool(client)
	}
	defer func() {
		for _, p := range pools {
			_ = p.Close()
		}
	}()

	logger := &testLogger{t: nil}
	ctx := context.Background()

	b.ResetTimer()
	for b.Loop() {
		mutex := NewMutex("bench:multipool", pools, logger,
			contract.WithExpiry(5*time.Second),
			contract.WithTries(1),
		)

		if err := mutex.Lock(ctx); err != nil {
			continue
		}
		_ = mutex.Unlock(ctx)
	}
}
