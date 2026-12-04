//go:build integration

package job

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

// promoteDue moves the due jobs of the default queue to the ready list the
// way the promoter's first step does, and returns their ids. It leaves each
// job's stored status alone: that is the promoter's second step, and the gap
// between the two is what several tests below stand in.
func promoteDue(t *testing.T, m *Manager) []string {
	t.Helper()
	ids, err := promoteScript.Run(context.Background(), m.redis,
		[]string{m.scheduledKey("default"), m.queueKey("default")},
		fmt.Sprintf("%d", time.Now().UnixMilli()),
	).StringSlice()
	require.NoError(t, err)
	return ids
}

// TestManagerIntegration_CancelledJobIsNotRun guards the meaning of Cancel.
// The worker never looked at a job's status after taking it off the queue, so
// a job whose id was still in the ready list ran although Cancel had returned
// nil for it. The id is there whenever the cancellation crosses the promoter:
// the job is moved to the ready list first and marked pending afterwards, and
// in between Cancel still sees it as scheduled and only looks for it in the
// scheduled set.
func TestManagerIntegration_CancelledJobIsNotRun(t *testing.T) {
	manager := newTestManager(t)
	defer manager.redis.Close()
	ctx := context.Background()

	var ran atomic.Bool
	manager.RegisterHandler("cancel-crossing", contract.JobHandlerFunc(
		func(context.Context, contract.Job) error {
			ran.Store(true)
			return nil
		},
	))

	// A job that is due, so the promoter picks it up at once.
	jobID, err := manager.Dispatch(ctx, &contract.JobDefinition{
		Name:        "cancel-crossing",
		Payload:     "must-not-run",
		ScheduledAt: time.Now().Add(-time.Second),
	})
	require.NoError(t, err)

	require.Equal(t, []string{jobID}, promoteDue(t, manager))
	require.NoError(t, manager.Cancel(ctx, jobID))

	queued, err := manager.redis.LLen(ctx, manager.queueKey("default")).Result()
	require.NoError(t, err)
	require.Equal(t, int64(1), queued,
		"the test needs the cancelled job's id in the ready list; if Cancel now removes it, model the crossing another way")

	// One worker takes the id off the queue, exactly as a running manager would.
	newWorker(manager, "default", 0).processNextJob(ctx)

	assert.False(t, ran.Load(), "a cancelled job must not run")

	job, err := manager.Get(ctx, jobID)
	require.NoError(t, err)
	assert.Equal(t, contract.JobStatusCancelled, job.Status(), "the job must stay cancelled")
	assert.Zero(t, job.Attempts())

	for name, key := range map[string]string{
		"ready":      manager.queueKey("default"),
		"processing": manager.processingKey("default"),
	} {
		n, err := manager.redis.LLen(ctx, key).Result()
		require.NoError(t, err)
		assert.Zero(t, n, "the cancelled job must not be left in the %s list", name)
	}
}

// TestManagerIntegration_CancelPendingJobLeavesTheReadyList pins the ordinary
// case, which already worked: a job that is waiting in the ready list and is
// recorded as pending is taken out of that list by Cancel.
func TestManagerIntegration_CancelPendingJobLeavesTheReadyList(t *testing.T) {
	manager := newTestManager(t)
	defer manager.redis.Close()
	ctx := context.Background()

	jobID, err := manager.Dispatch(ctx, &contract.JobDefinition{Name: "cancel-pending", Payload: "test"})
	require.NoError(t, err)
	require.NoError(t, manager.Cancel(ctx, jobID))

	queued, err := manager.redis.LLen(ctx, manager.queueKey("default")).Result()
	require.NoError(t, err)
	assert.Zero(t, queued)
}

// TestManagerIntegration_CancelFreesUniqueKey: Cancel left the job's
// uniqueness key in place, so a cancelled unique job went on blocking every
// dispatch with the same key until UniqueFor ran out — an hour by default.
func TestManagerIntegration_CancelFreesUniqueKey(t *testing.T) {
	manager := newTestManager(t)
	defer manager.redis.Close()
	ctx := context.Background()

	unique := func() *contract.JobDefinition {
		return &contract.JobDefinition{
			Name:      "cancel-unique",
			Payload:   "test",
			Delay:     time.Hour,
			UniqueKey: "report-2026-12",
			UniqueFor: time.Hour,
		}
	}

	t.Run("the cancelled job's key is released", func(t *testing.T) {
		jobID, err := manager.Dispatch(ctx, unique())
		require.NoError(t, err)

		_, err = manager.Dispatch(ctx, unique())
		require.ErrorIs(t, err, ErrJobAlreadyExists, "the key is taken while the job is waiting")

		require.NoError(t, manager.Cancel(ctx, jobID))

		replacement, err := manager.Dispatch(ctx, unique())
		require.NoError(t, err, "a cancelled job must not block its replacement")
		require.NoError(t, manager.Cancel(ctx, replacement))
	})

	t.Run("a key that another job holds by now is left alone", func(t *testing.T) {
		jobID, err := manager.Dispatch(ctx, unique())
		require.NoError(t, err)

		// The first job's reservation ran out and another job took the key.
		key := manager.uniqueKey("default", "report-2026-12")
		require.NoError(t, manager.redis.Set(ctx, key, "another-job-id", time.Hour).Err())

		require.NoError(t, manager.Cancel(ctx, jobID))

		holder, err := manager.redis.Get(ctx, key).Result()
		require.NoError(t, err, "the other job's reservation must survive")
		assert.Equal(t, "another-job-id", holder)
	})
}

// TestManagerIntegration_PromoterKeepsAdvancedStatus guards the job record
// against the promoter. It moves a due job to the ready list and marks it
// pending in a second step, from a copy it reads in between. A worker can take
// the job and finish it — or Cancel can cancel it — before that second step,
// which then wrote the stale copy back: the record of a job that had completed,
// failed for good or been cancelled said pending again, with the attempt count
// it had before.
func TestManagerIntegration_PromoterKeepsAdvancedStatus(t *testing.T) {
	manager := newTestManager(t)
	defer manager.redis.Close()
	ctx := context.Background()

	due := func(t *testing.T) string {
		t.Helper()
		jobID, err := manager.Dispatch(ctx, &contract.JobDefinition{
			Name:        "promoted",
			Payload:     "test",
			ScheduledAt: time.Now().Add(-time.Second),
		})
		require.NoError(t, err)
		require.Equal(t, []string{jobID}, promoteDue(t, manager))
		return jobID
	}

	t.Run("a job that is still scheduled becomes pending", func(t *testing.T) {
		jobID := due(t)

		manager.markPromoted(ctx, jobID)

		job, err := manager.Get(ctx, jobID)
		require.NoError(t, err)
		assert.Equal(t, contract.JobStatusPending, job.Status())
	})

	t.Run("a job cancelled in between stays cancelled", func(t *testing.T) {
		jobID := due(t)
		require.NoError(t, manager.Cancel(ctx, jobID))

		manager.markPromoted(ctx, jobID)

		job, err := manager.Get(ctx, jobID)
		require.NoError(t, err)
		assert.Equal(t, contract.JobStatusCancelled, job.Status())
	})

	t.Run("a job a worker finished in between stays finished", func(t *testing.T) {
		jobID := due(t)

		// A worker took the job as soon as it was in the ready list.
		job, err := manager.getJobInternal(ctx, jobID)
		require.NoError(t, err)
		job.status = contract.JobStatusFailed
		job.attempts = 3
		job.lastError = "boom"
		require.NoError(t, manager.saveJob(ctx, job))

		manager.markPromoted(ctx, jobID)

		stored, err := manager.Get(ctx, jobID)
		require.NoError(t, err)
		assert.Equal(t, contract.JobStatusFailed, stored.Status())
		assert.Equal(t, 3, stored.Attempts())
		assert.Equal(t, "boom", stored.LastError())
	})

	t.Run("a job that changes between the read and the write is not overwritten", func(t *testing.T) {
		jobID := due(t)
		key := manager.jobKey(jobID)

		// What the promoter read: the job, still scheduled.
		read, err := manager.redis.Get(ctx, key).Bytes()
		require.NoError(t, err)

		// A worker finishes the job before the promoter writes.
		job, err := manager.getJobInternal(ctx, jobID)
		require.NoError(t, err)
		job.status = contract.JobStatusCompleted
		job.attempts = 1
		require.NoError(t, manager.saveJob(ctx, job))

		data, err := unmarshalJobData(read)
		require.NoError(t, err)
		data.Status = contract.JobStatusPending
		stale, err := data.marshal()
		require.NoError(t, err)

		swapped, err := manager.replaceIfUnchanged(ctx, key, read, stale)
		require.NoError(t, err)
		assert.False(t, swapped, "the record changed after it was read")

		stored, err := manager.Get(ctx, jobID)
		require.NoError(t, err)
		assert.Equal(t, contract.JobStatusCompleted, stored.Status())
		assert.Equal(t, 1, stored.Attempts())
	})
}
