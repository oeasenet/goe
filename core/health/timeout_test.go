package health

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

func newTimeoutManager(t *testing.T, timeout time.Duration) *Manager {
	cfg := newTestConfig()
	cfg.values["HEALTH_TIMEOUT"] = timeout
	return NewManager(NewConfig(cfg), &testLogger{t: t})
}

// check runs fn and fails the test, after calling giveUp, when it has not
// returned a minute (of the bubble's clock) later.
func check(t *testing.T, giveUp func(), fn func() contract.HealthReport) contract.HealthReport {
	t.Helper()
	reported := make(chan contract.HealthReport, 1)
	go func() { reported <- fn() }()

	select {
	case report := <-reported:
		return report
	case <-time.After(time.Minute):
		giveUp()
		t.Fatal("the health check was still waiting a minute later")
		return contract.HealthReport{}
	}
}

// A checker that ignores its context — the cache checker has to, the cache API
// takes none — must not hold the probe past HEALTH_TIMEOUT.
func TestManager_HealthCheck_StopsWaitingAtTheTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := newTimeoutManager(t, 2*time.Second)
		release := make(chan struct{})
		manager.RegisterChecker(NewCustomChecker("stuck", func(context.Context) contract.HealthCheckResult {
			<-release
			return contract.HealthCheckResult{Status: contract.HealthStatusUp, Message: "late"}
		}))
		manager.RegisterChecker(&mockChecker{name: "fast", status: contract.HealthStatusUp})

		start := time.Now()
		report := check(t, func() { close(release) }, func() contract.HealthReport {
			return manager.HealthCheck(context.Background())
		})

		assert.Equal(t, 2*time.Second, time.Since(start), "returned when the timeout ended")
		assert.Equal(t, contract.HealthStatusDown, report.Status)
		require.Len(t, report.Checks, 2)
		assert.Equal(t, contract.HealthStatusUp, report.Checks["fast"].Status, "a check that finished keeps its result")
		stuck := report.Checks["stuck"]
		assert.Equal(t, contract.HealthStatusDown, stuck.Status)
		assert.Equal(t, "check timed out", stuck.Message)
		assert.Equal(t, 2*time.Second, stuck.Latency)
		assert.False(t, stuck.Timestamp.IsZero())

		// The checker finishes after the report was returned. Its result goes
		// nowhere: the report the handler holds does not change, and the
		// checker's goroutine ends (the bubble would not close otherwise).
		close(release)
		synctest.Wait()
		assert.Equal(t, "check timed out", report.Checks["stuck"].Message)
		require.Len(t, report.Checks, 2)
	})
}

// Checks that finish in time are reported as they were, whatever order they
// finish in.
func TestManager_HealthCheck_KeepsEveryResultThatArrivedInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := newTimeoutManager(t, 2*time.Second)
		for name, delay := range map[string]time.Duration{"a": 0, "b": time.Second, "c": 2*time.Second - time.Nanosecond} {
			manager.RegisterChecker(NewCustomChecker(name, func(context.Context) contract.HealthCheckResult {
				time.Sleep(delay)
				return contract.HealthCheckResult{Status: contract.HealthStatusUp}
			}))
		}

		report := manager.HealthCheck(context.Background())

		assert.Equal(t, contract.HealthStatusUp, report.Status)
		require.Len(t, report.Checks, 3)
		assert.Equal(t, time.Second, report.Checks["b"].Latency)
	})
}

// The probe's own context ending (the client went away) ends the wait too.
func TestManager_HealthCheck_StopsWaitingWhenTheContextIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		manager := newTimeoutManager(t, time.Hour)
		release := make(chan struct{})
		defer close(release)
		manager.RegisterChecker(NewCustomChecker("stuck", func(context.Context) contract.HealthCheckResult {
			<-release
			return contract.HealthCheckResult{Status: contract.HealthStatusUp}
		}))

		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(time.Second, cancel)
		report := check(t, func() {}, func() contract.HealthReport { return manager.ReadinessCheck(ctx) })

		assert.Equal(t, contract.HealthStatusDown, report.Status)
		assert.Equal(t, "check cancelled", report.Checks["stuck"].Message)
	})
}

// A zero or negative HEALTH_TIMEOUT is not a timeout; with it passed on, every
// checker that respects its context failed at once.
func TestConfig_Timeout_NonPositiveIsTheDefault(t *testing.T) {
	for _, timeout := range []time.Duration{0, -time.Second} {
		cfg := newTestConfig()
		cfg.values["HEALTH_TIMEOUT"] = timeout
		assert.Equal(t, 5*time.Second, NewConfig(cfg).Timeout(), timeout.String())
	}

	manager := newTimeoutManager(t, -time.Second)
	manager.RegisterChecker(NewCustomChecker("respects-context", func(ctx context.Context) contract.HealthCheckResult {
		if err := ctx.Err(); err != nil {
			return contract.HealthCheckResult{Status: contract.HealthStatusDown, Message: err.Error()}
		}
		return contract.HealthCheckResult{Status: contract.HealthStatusUp}
	}))
	report := manager.HealthCheck(context.Background())
	assert.Equal(t, contract.HealthStatusUp, report.Status, report.Checks["respects-context"].Message)
}

// sharedCache is a cache two probes, or two replicas, share. beforeGet runs
// once, between a check's set and its get.
type sharedCache struct {
	contract.Cache
	mu        sync.Mutex
	values    map[string]any
	keys      []string // every key set, in order
	beforeGet func()
}

func (c *sharedCache) Set(key string, value any, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values[key] = value
	c.keys = append(c.keys, key)
	return nil
}

func (c *sharedCache) Get(key string, value any) error {
	c.mu.Lock()
	interleave := c.beforeGet
	c.beforeGet = nil
	c.mu.Unlock()
	if interleave != nil {
		interleave()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	stored, ok := c.values[key]
	if !ok {
		return errors.New("key not found")
	}
	*value.(*int64) = stored.(int64)
	return nil
}

func (c *sharedCache) Forget(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.values, key)
	return nil
}

// Another probe's whole set, get and forget lands between this probe's set and
// get. With one fixed key the other probe deleted this one's value.
func TestCacheChecker_OverlappingChecksDoNotDeleteEachOthersKey(t *testing.T) {
	cache := &sharedCache{values: map[string]any{}}
	checker := NewCacheChecker(cache)

	var other contract.HealthCheckResult
	cache.beforeGet = func() { other = checker.Check(context.Background()) }

	result := checker.Check(context.Background())

	assert.Equal(t, contract.HealthStatusUp, other.Status, other.Message)
	assert.Equal(t, contract.HealthStatusUp, result.Status, result.Message)

	require.Len(t, cache.keys, 2)
	assert.NotEqual(t, cache.keys[0], cache.keys[1], "a key of its own for each check")
	for _, key := range cache.keys {
		assert.True(t, strings.HasPrefix(key, "__health_check__"), key)
	}
	assert.Empty(t, cache.values, "both checks cleaned up after themselves")
}
