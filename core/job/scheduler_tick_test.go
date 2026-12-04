//go:build integration

package job

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	"go.oease.dev/goe/v2/core/internal/testutil"
)

// askedSchedule is a schedule that is never due and records every moment the
// scheduler asks it for its next run. One question is one check of the
// registered schedules.
type askedSchedule struct {
	mu    sync.Mutex
	asked []time.Time
}

func (s *askedSchedule) Next(after time.Time) time.Time {
	s.mu.Lock()
	s.asked = append(s.asked, time.Now())
	s.mu.Unlock()
	return after.Add(1000 * time.Hour)
}

func (s *askedSchedule) String() string { return "never due" }
func (s *askedSchedule) Cron() string   { return "" }

// shortestGap returns the shortest time between two consecutive checks, and
// false while there have not been two.
func (s *askedSchedule) shortestGap() (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.asked) < 2 {
		return 0, false
	}
	shortest := s.asked[1].Sub(s.asked[0])
	for i := 2; i < len(s.asked); i++ {
		shortest = min(shortest, s.asked[i].Sub(s.asked[i-1]))
	}
	return shortest, true
}

// TestScheduler_ChecksSchedulesOnEveryTick guards the scheduler's resolution.
// Each tick took a Redis lock with a TTL of the tick interval plus 500ms and
// never released it, so the instance that held it found its own lock on the
// following ticks and skipped them. With the default one-second interval a
// single instance looked at its schedules every other second; with the 100ms
// interval of these tests, only every seventh tick.
func TestScheduler_ChecksSchedulesOnEveryTick(t *testing.T) {
	manager := newTestManager(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	interval := manager.config.SchedulerInterval
	require.Equal(t, 100*time.Millisecond, interval, "the thresholds below assume the test interval")

	schedule := &askedSchedule{}
	require.NoError(t, manager.RegisterSchedule(&contract.ScheduledJob{
		Name:     "tick-probe",
		Schedule: schedule,
		Handler:  contract.JobHandlerFunc(func(context.Context, contract.Job) error { return nil }),
	}))

	require.NoError(t, manager.Start(ctx))
	defer manager.Stop(ctx)

	// Two checks on consecutive ticks are one interval apart. With the lock
	// they could never be closer than its TTL, interval+500ms, so a gap of
	// three intervals separates the two behaviours with room on both sides.
	// One such pair is enough, which keeps a slow machine from failing this.
	testutil.AssertEventually(t, func() bool {
		gap, ok := schedule.shortestGap()
		return ok && gap < 3*interval
	}, 30*time.Second, "the scheduler should check its schedules on consecutive ticks")

	if gap, ok := schedule.shortestGap(); ok {
		t.Logf("shortest time between two checks: %v (tick interval %v)", gap, interval)
	}
}

// TestScheduler_OneDispatchPerOccurrenceAcrossInstances guards the other half:
// instances that all see an occurrence as due must dispatch it once between
// them. The last-run marker is what decides that, and reading it and writing
// it back in two steps does not: every instance that read the old marker
// before any of them wrote the new one dispatched. Only the instance whose
// write replaces the marker it read may dispatch.
func TestScheduler_OneDispatchPerOccurrenceAcrossInstances(t *testing.T) {
	first := newTestManager(t)
	defer first.redis.Close()
	// Same Redis and key prefix; newTestManager would flush the database.
	second, err := NewManager(getTestConfig(), &testLogger{t: t})
	require.NoError(t, err)
	defer second.redis.Close()

	ctx := context.Background()
	const name = "once-per-occurrence"

	for _, m := range []*Manager{first, second} {
		require.NoError(t, m.RegisterSchedule(&contract.ScheduledJob{
			Name:     name,
			Schedule: Every(time.Hour),
			// Overlap allowed: the uniqueness key of a non-overlapping
			// schedule would hide a second dispatch.
			Overlap: true,
			Handler: contract.JobHandlerFunc(func(context.Context, contract.Job) error { return nil }),
		}))
	}

	queueKey := first.queueKey("default")
	markerKey := first.scheduleLastRunKey(name)

	const rounds = 25
	const callersPerInstance = 4

	for round := range rounds {
		// The schedule last ran two hours ago, so one occurrence is due.
		require.NoError(t, first.redis.Del(ctx, queueKey).Err())
		lastRun := time.Now().Add(-2 * time.Hour).Format(time.RFC3339Nano)
		require.NoError(t, first.redis.Set(ctx, markerKey, lastRun, scheduleLastRunTTL).Err())

		// Every instance's tick fires at the same moment.
		now := time.Now()
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, m := range []*Manager{first, second} {
			for range callersPerInstance {
				wg.Go(func() {
					<-start
					m.dispatchDueSchedules(ctx, now)
				})
			}
		}
		close(start)
		wg.Wait()

		dispatched, err := first.redis.LLen(ctx, queueKey).Result()
		require.NoError(t, err)
		require.Equal(t, int64(1), dispatched,
			"round %d: one due occurrence must be dispatched exactly once", round)

		// And a later tick does not dispatch the same occurrence again.
		first.dispatchDueSchedules(ctx, now.Add(time.Second))
		second.dispatchDueSchedules(ctx, now.Add(time.Second))
		dispatched, err = first.redis.LLen(ctx, queueKey).Result()
		require.NoError(t, err)
		assert.Equal(t, int64(1), dispatched, "round %d: the occurrence was dispatched again", round)
	}
}
