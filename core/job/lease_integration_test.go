//go:build integration

package job

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	"go.oease.dev/goe/v2/core/internal/testutil"
)

// leaseTestHeartbeat is the heartbeat interval of the managers in the lease
// and recovery tests: a lease lasts three of them.
const leaseTestHeartbeat = 100 * time.Millisecond

// newLeaseTestManager builds a manager on the test Redis with a short
// heartbeat. Only the first manager of a test flushes the database; the
// others share what it holds, as instances of one application do. A nil
// logger logs to the test.
func newLeaseTestManager(t *testing.T, logger contract.Logger, flush bool, tune func(*Config)) *Manager {
	t.Helper()
	cfg := getTestConfig()
	cfg.HeartbeatInterval = leaseTestHeartbeat
	if tune != nil {
		tune(cfg)
	}
	if logger == nil {
		logger = &testLogger{t: t}
	}
	m, err := NewManager(cfg, logger)
	require.NoErrorf(t, err, "Redis unreachable at %s; set GOE_TEST_REDIS_ADDR", testRedisAddr())
	if flush {
		require.NoError(t, m.redis.FlushDB(context.Background()).Err())
	}
	return m
}

// blocker is a handler that reports each job it starts and then holds on to
// it until released, whatever its context says: a handler in the middle of
// its work when its process dies.
type blocker struct {
	started chan string
	release chan struct{}
	runs    atomic.Int32
}

func newBlocker() *blocker {
	return &blocker{started: make(chan string, 16), release: make(chan struct{})}
}

func (b *blocker) handler() contract.JobHandler {
	return contract.JobHandlerFunc(func(_ context.Context, j contract.Job) error {
		b.runs.Add(1)
		b.started <- j.ID()
		<-b.release
		return nil
	})
}

// waitStarted returns the id of the next job the blocker started.
func (b *blocker) waitStarted(t *testing.T) string {
	t.Helper()
	select {
	case id := <-b.started:
		return id
	case <-time.After(30 * time.Second):
		t.Fatal("no job was started")
		return ""
	}
}

// leaseScore returns the lease expiry of a job, if it has a lease.
func leaseScore(t *testing.T, m *Manager, queue, jobID string) (float64, bool) {
	t.Helper()
	score, err := m.redis.ZScore(context.Background(), m.inflightKey(queue), jobID).Result()
	if errors.Is(err, redis.Nil) {
		return 0, false
	}
	require.NoError(t, err)
	return score, true
}

// warnings returns the warnings whose message contains text.
func (l *recordingLogger) warnings(text string) []logEntry {
	var out []logEntry
	for _, e := range l.at("warn") {
		if strings.Contains(e.msg, text) {
			out = append(out, e)
		}
	}
	return out
}

// TestLease_RunningJobHoldsARenewedLease: a worker that takes a job gives
// itself a lease, the heartbeat keeps extending it while the handler runs,
// and finishing the job removes it from the processing list and the lease
// set together.
func TestLease_RunningJobHoldsARenewedLease(t *testing.T) {
	m := newLeaseTestManager(t, nil, true, nil)
	ctx := context.Background()

	b := newBlocker()
	m.RegisterHandler("leased", b.handler())
	require.NoError(t, m.Start(ctx))
	defer func() { _ = m.Stop(ctx) }()

	jobID, err := m.Dispatch(ctx, &contract.JobDefinition{Name: "leased", Payload: "x"})
	require.NoError(t, err)
	require.Equal(t, jobID, b.waitStarted(t))

	first, ok := leaseScore(t, m, "default", jobID)
	require.True(t, ok, "a job being run has a lease")

	// The lease is renewed while the handler runs, well past its first
	// expiry.
	require.True(t, testutil.AssertEventually(t, func() bool {
		score, ok := leaseScore(t, m, "default", jobID)
		return ok && score >= first+float64(2*m.leaseLength().Milliseconds())
	}, 30*time.Second, "the heartbeat should renew the lease"))

	close(b.release)
	waitForJobStatus(t, m, jobID, contract.JobStatusCompleted)

	require.True(t, testutil.AssertEventually(t, func() bool {
		_, leased := leaseScore(t, m, "default", jobID)
		n, err := m.redis.LLen(ctx, m.processingKey("default")).Result()
		return err == nil && n == 0 && !leased
	}, 10*time.Second, "a finished job leaves neither a processing entry nor a lease"))
}

// TestLease_LostLeaseIsReportedOnce: a lease that is gone when the heartbeat
// renews it was taken back as abandoned, so the job may run twice. The
// worker says so once, and does not recreate the lease.
func TestLease_LostLeaseIsReportedOnce(t *testing.T) {
	logger := &recordingLogger{}
	m := newLeaseTestManager(t, logger, true, nil)
	ctx := context.Background()

	b := newBlocker()
	m.RegisterHandler("leased", b.handler())
	require.NoError(t, m.Start(ctx))
	defer func() { _ = m.Stop(ctx) }()

	jobID, err := m.Dispatch(ctx, &contract.JobDefinition{Name: "leased", Payload: "x"})
	require.NoError(t, err)
	require.Equal(t, jobID, b.waitStarted(t))

	// What a reaper does when it takes the job back, short of putting it
	// on the queue again (which would only start a second run here).
	require.NoError(t, m.redis.LRem(ctx, m.processingKey("default"), 0, jobID).Err())
	require.NoError(t, m.redis.ZRem(ctx, m.inflightKey("default"), jobID).Err())

	require.True(t, testutil.AssertEventually(t, func() bool {
		return len(logger.warnings("may run twice")) > 0
	}, 30*time.Second, "the lost lease should be reported"))

	// Several more heartbeats: no second warning, and no lease recreated.
	start := time.Now()
	require.True(t, testutil.AssertEventually(t, func() bool {
		return time.Since(start) > 5*leaseTestHeartbeat
	}, 10*time.Second))
	_, leased := leaseScore(t, m, "default", jobID)
	assert.False(t, leased, "a lease taken back must not be recreated")

	close(b.release)
	waitForJobStatus(t, m, jobID, contract.JobStatusCompleted)

	lost := logger.warnings("may run twice")
	require.Len(t, lost, 1, "one warning per job")
	assert.Contains(t, lost[0].args, jobID)
}

// TestLease_FinishReleasesOnlyItsOwnUniqueKey: a worker that finishes a
// unique job releases the key only while it holds the job's reservation.
// It used a plain DEL: once UniqueFor had run out and another job had
// reserved the key, the first job's end released the second job's
// reservation.
func TestLease_FinishReleasesOnlyItsOwnUniqueKey(t *testing.T) {
	m := newLeaseTestManager(t, nil, true, nil)
	ctx := context.Background()

	b := newBlocker()
	m.RegisterHandler("unique", b.handler())
	require.NoError(t, m.Start(ctx))
	defer func() { _ = m.Stop(ctx) }()

	jobID, err := m.Dispatch(ctx, &contract.JobDefinition{
		Name: "unique", Payload: "x", UniqueKey: "monthly-report",
	})
	require.NoError(t, err)
	require.Equal(t, jobID, b.waitStarted(t))

	// The first job's reservation ran out and another job took the key.
	key := m.uniqueKey("default", "monthly-report")
	require.NoError(t, m.redis.Set(ctx, key, "another-job-id", time.Hour).Err())

	close(b.release)
	waitForJobStatus(t, m, jobID, contract.JobStatusCompleted)

	holder, err := m.redis.Get(ctx, key).Result()
	require.NoError(t, err, "the other job's reservation must survive")
	assert.Equal(t, "another-job-id", holder)
}

// TestLease_WorkerThatLostItsLeaseLeavesTheJobAlone: a worker whose lease was
// taken back no longer owns the job. When its handler returns it must not
// release the job's uniqueness key or touch the processing list: the job now
// belongs to whichever worker runs it next, which releases the key when it
// finishes.
func TestLease_WorkerThatLostItsLeaseLeavesTheJobAlone(t *testing.T) {
	logger := &recordingLogger{}
	m := newLeaseTestManager(t, logger, true, nil)
	ctx := context.Background()

	b := newBlocker()
	m.RegisterHandler("unique", b.handler())
	require.NoError(t, m.Start(ctx))
	defer func() { _ = m.Stop(ctx) }()

	jobID, err := m.Dispatch(ctx, &contract.JobDefinition{
		Name: "unique", Payload: "x", UniqueKey: "nightly",
	})
	require.NoError(t, err)
	require.Equal(t, jobID, b.waitStarted(t))

	// Another worker now owns the job: its lease has a different expiry, an
	// hour away, so the reaper leaves it alone.
	otherScore := float64(time.Now().Add(time.Hour).UnixMilli())
	require.NoError(t, m.redis.ZAdd(ctx, m.inflightKey("default"),
		redis.Z{Score: otherScore, Member: jobID}).Err())
	require.True(t, testutil.AssertEventually(t, func() bool {
		return len(logger.warnings("may run twice")) > 0
	}, 30*time.Second, "the lost lease should be reported"))

	close(b.release)
	waitForJobStatus(t, m, jobID, contract.JobStatusCompleted)
	require.True(t, testutil.AssertEventually(t, func() bool {
		return m.activeJobs.Load() == 0
	}, 10*time.Second))

	holder, err := m.redis.Get(ctx, m.uniqueKey("default", "nightly")).Result()
	require.NoError(t, err, "the key stays reserved for the run that owns the job")
	assert.Equal(t, jobID, holder)

	entries, err := m.redis.LRange(ctx, m.processingKey("default"), 0, -1).Result()
	require.NoError(t, err)
	assert.Equal(t, []string{jobID}, entries, "the owner's processing entry stays")
	score, ok := leaseScore(t, m, "default", jobID)
	assert.True(t, ok)
	assert.Equal(t, otherScore, score, "the owner's lease stays")
}

// TestLease_FinishedJobFoundAgainIsNotRun: a worker that recorded a job's
// outcome and died before it released the job leaves the id behind, and
// recovery puts it back on the queue. The record says the job is finished;
// it is not run a second time, and its uniqueness key is released.
func TestLease_FinishedJobFoundAgainIsNotRun(t *testing.T) {
	m := newLeaseTestManager(t, nil, true, nil)
	ctx := context.Background()

	for _, status := range []contract.JobStatus{contract.JobStatusCompleted, contract.JobStatusFailed} {
		t.Run(string(status), func(t *testing.T) {
			jobID, err := m.Dispatch(ctx, &contract.JobDefinition{
				Name: "finished", Payload: "x", UniqueKey: "finished-" + string(status),
			})
			require.NoError(t, err)
			job, err := m.getJobInternal(ctx, jobID)
			require.NoError(t, err)
			job.status = status
			job.attempts = 1
			require.NoError(t, m.saveJob(ctx, job))

			var runs atomic.Int32
			m.RegisterHandler("finished", contract.JobHandlerFunc(
				func(context.Context, contract.Job) error { runs.Add(1); return nil }))

			w := newWorker(m, "default", 0)
			require.NoError(t, w.processNextJob(ctx))

			assert.Zero(t, runs.Load(), "a finished job is not run again")
			stored, err := m.Get(ctx, jobID)
			require.NoError(t, err)
			assert.Equal(t, status, stored.Status())

			n, err := m.redis.LLen(ctx, m.processingKey("default")).Result()
			require.NoError(t, err)
			assert.Zero(t, n)
			_, leased := leaseScore(t, m, "default", jobID)
			assert.False(t, leased)
			exists, err := m.redis.Exists(ctx, m.uniqueKey("default", "finished-"+string(status))).Result()
			require.NoError(t, err)
			assert.Zero(t, exists, "the uniqueness key is released")
		})
	}
}

// crash makes a manager behave like a process that died: its heartbeat stops,
// and its workers, reaper and scheduler take nothing more, while a handler
// that is running stays where it is. Close the manager's Redis client once
// the test is done with it; Stop must not be called.
func crash(t *testing.T, m *Manager) {
	t.Helper()
	close(m.stopHeartbeat)
	m.heartbeatWG.Wait()
	close(m.stopCh)
	m.running.Store(false)
}

// TestRecovery_JobOfACrashedWorkerRunsElsewhere: the job a dead instance was
// running is taken back once its lease expires, and run by another instance.
// The dead instance's handler, should it return after all, records the
// success without running anything again, and says another worker ran it.
func TestRecovery_JobOfACrashedWorkerRunsElsewhere(t *testing.T) {
	ctx := context.Background()

	// One worker, busy with the job: a second, idle one could still be in a
	// blocking pop when the crash comes and take the recovered job, which a
	// dead process does not.
	deadLogger := &recordingLogger{}
	dead := newLeaseTestManager(t, deadLogger, true, func(cfg *Config) { cfg.Concurrency = 1 })
	b := newBlocker()
	dead.RegisterHandler("report", b.handler())
	require.NoError(t, dead.Start(ctx))

	jobID, err := dead.Dispatch(ctx, &contract.JobDefinition{Name: "report", Payload: "x", UniqueKey: "report"})
	require.NoError(t, err)
	require.Equal(t, jobID, b.waitStarted(t))
	crash(t, dead)
	defer func() { _ = dead.redis.Close() }()

	liveLogger := &recordingLogger{}
	live := newLeaseTestManager(t, liveLogger, false, nil)
	var runs atomic.Int32
	live.RegisterHandler("report", contract.JobHandlerFunc(func(context.Context, contract.Job) error {
		runs.Add(1)
		return nil
	}))
	require.NoError(t, live.Start(ctx))
	defer func() { _ = live.Stop(ctx) }()

	job := waitForJobStatus(t, live, jobID, contract.JobStatusCompleted)
	assert.EqualValues(t, 1, runs.Load())
	assert.Equal(t, 2, job.Attempts(), "the crashed run counts as an attempt")
	assert.Len(t, liveLogger.warnings("Recovered jobs"), 1)

	// The worker records the status first and releases the key after it.
	require.True(t, testutil.AssertEventually(t, func() bool {
		exists, err := live.redis.Exists(ctx, live.uniqueKey("default", "report")).Result()
		return err == nil && exists == 0
	}, 10*time.Second, "the run that completed released the uniqueness key"))
	require.True(t, testutil.AssertEventually(t, func() bool {
		n, _ := live.redis.LLen(ctx, live.processingKey("default")).Result()
		m, _ := live.redis.ZCard(ctx, live.inflightKey("default")).Result()
		return n == 0 && m == 0
	}, 10*time.Second, "nothing is left in the processing list or the lease set"))

	// The dead instance's handler returns after all.
	close(b.release)
	require.True(t, testutil.AssertEventually(t, func() bool {
		return len(deadLogger.warnings("another worker runs it")) == 1
	}, 10*time.Second))
	assert.EqualValues(t, 1, runs.Load(), "nothing ran a third time")
}

// TestRecovery_ProcessingEntryWithoutLease: a processing list entry with no
// lease — left by a worker that died between taking the job and its lease, or
// by a GOE version without leases — is given one and taken back when it
// expires.
func TestRecovery_ProcessingEntryWithoutLease(t *testing.T) {
	ctx := context.Background()
	m := newLeaseTestManager(t, nil, true, nil)

	jobID, err := m.Dispatch(ctx, &contract.JobDefinition{Name: "legacy", Payload: "x"})
	require.NoError(t, err)
	// Where an older worker left it: taken, marked running, never finished.
	require.NoError(t, m.redis.LMove(ctx, m.queueKey("default"), m.processingKey("default"), "RIGHT", "LEFT").Err())
	job, err := m.getJobInternal(ctx, jobID)
	require.NoError(t, err)
	job.status = contract.JobStatusRunning
	job.attempts = 1
	require.NoError(t, m.saveJob(ctx, job))

	var runs atomic.Int32
	m.RegisterHandler("legacy", contract.JobHandlerFunc(func(context.Context, contract.Job) error {
		runs.Add(1)
		return nil
	}))
	require.NoError(t, m.Start(ctx))
	defer func() { _ = m.Stop(ctx) }()

	waitForJobStatus(t, m, jobID, contract.JobStatusCompleted)
	assert.EqualValues(t, 1, runs.Load())
}

// TestRecovery_PoisonJobEndsInTheDeadLetterQueue: a job whose worker died
// during its last allowed attempt is not run again — a job that kills its
// worker every time would otherwise do so for ever. It fails, with an error
// saying why, and moves to the dead-letter queue.
func TestRecovery_PoisonJobEndsInTheDeadLetterQueue(t *testing.T) {
	ctx := context.Background()
	m := newLeaseTestManager(t, nil, true, nil)

	jobID, err := m.Dispatch(ctx, &contract.JobDefinition{
		Name: "poison", Payload: "x", MaxAttempts: 2, UniqueKey: "poison",
	})
	require.NoError(t, err)
	require.NoError(t, m.redis.LMove(ctx, m.queueKey("default"), m.processingKey("default"), "RIGHT", "LEFT").Err())
	job, err := m.getJobInternal(ctx, jobID)
	require.NoError(t, err)
	job.status = contract.JobStatusRunning
	job.attempts = 2 // its worker died during attempt 2 of 2
	require.NoError(t, m.saveJob(ctx, job))

	var runs atomic.Int32
	m.RegisterHandler("poison", contract.JobHandlerFunc(func(context.Context, contract.Job) error {
		runs.Add(1)
		return nil
	}))
	require.NoError(t, m.Start(ctx))
	defer func() { _ = m.Stop(ctx) }()

	failed := waitForJobStatus(t, m, jobID, contract.JobStatusFailed)
	assert.Zero(t, runs.Load(), "the handler is not run again")
	assert.Contains(t, failed.LastError(), ErrWorkerStopped.Error())

	// The worker records the status first, then moves the job to the
	// dead-letter queue and releases its key.
	var entries []string
	require.True(t, testutil.AssertEventually(t, func() bool {
		entries, err = m.redis.LRange(ctx, m.dlqKey("default"), 0, -1).Result()
		return err == nil && len(entries) == 1
	}, 10*time.Second, "the job is in the dead-letter queue"))
	assert.Contains(t, entries[0], jobID)
	require.True(t, testutil.AssertEventually(t, func() bool {
		exists, err := m.redis.Exists(ctx, m.uniqueKey("default", "poison")).Result()
		return err == nil && exists == 0
	}, 10*time.Second, "its uniqueness key is released"))
}

// TestStop_CancelsJobsStillRunningAtTheShutdownTimeout: handlers run under a
// context Stop cancels when ShutdownTimeout runs out. A handler that honours
// it returns, and its attempt is recorded and retried like any failure.
func TestStop_CancelsJobsStillRunningAtTheShutdownTimeout(t *testing.T) {
	ctx := context.Background()
	m := newLeaseTestManager(t, nil, true, func(cfg *Config) {
		cfg.ShutdownTimeout = 300 * time.Millisecond
	})

	started := make(chan string, 1)
	m.RegisterHandler("long", contract.JobHandlerFunc(func(ctx context.Context, j contract.Job) error {
		started <- j.ID()
		<-ctx.Done()
		return ctx.Err()
	}))
	require.NoError(t, m.Start(ctx))

	jobID, err := m.Dispatch(ctx, &contract.JobDefinition{Name: "long", Payload: "x", MaxAttempts: 3})
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("the job did not start")
	}

	begin := time.Now()
	require.NoError(t, m.Stop(ctx))
	assert.Less(t, time.Since(begin), 300*time.Millisecond+jobCancelGrace,
		"Stop returns once the cancelled handler has returned")

	// Stop closed this manager's client; read the record with a new one.
	reader := newLeaseTestManager(t, nil, false, nil)
	defer func() { _ = reader.redis.Close() }()
	job, err := reader.Get(ctx, jobID)
	require.NoError(t, err)
	assert.Equal(t, contract.JobStatusScheduled, job.Status(), "the cancelled attempt is retried")
	assert.Contains(t, job.LastError(), context.Canceled.Error())
}
