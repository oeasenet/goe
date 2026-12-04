//go:build integration

package job

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	"go.oease.dev/goe/v2/core/internal/testutil"
)

// newPeerManager builds a second manager on the same Redis and key prefix as
// one made with newTestManager, which would flush the database. It stands for
// another replica of the application.
func newPeerManager(t *testing.T, configure func(*Config)) *Manager {
	t.Helper()
	cfg := getTestConfig()
	if configure != nil {
		configure(cfg)
	}
	peer, err := NewManager(cfg, &testLogger{t: t})
	require.NoError(t, err)
	return peer
}

// TestManagerIntegration_DeclaredQueuesAreServedFromStart guards the replica
// that consumes but does not dispatch. A manager served the default queue and
// whatever queue its own Dispatch had named; nothing else told it which
// queues exist. A worker-only replica therefore never consumed the "emails"
// queue the web replicas dispatch to, and after any restart the delayed and
// retried jobs of a non-default queue waited until some Dispatch to that
// queue happened in the new process.
func TestManagerIntegration_DeclaredQueuesAreServedFromStart(t *testing.T) {
	// The dispatching replica. It is never started: it only enqueues.
	web := newTestManager(t)
	defer web.redis.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Both jobs are waiting before the worker replica exists.
	_, err := web.Dispatch(ctx, &contract.JobDefinition{
		Name: "send-email", Payload: "now", Queue: "emails",
	})
	require.NoError(t, err)
	_, err = web.Dispatch(ctx, &contract.JobDefinition{
		Name: "send-email", Payload: "later", Queue: "emails", Delay: 200 * time.Millisecond,
	})
	require.NoError(t, err)

	// The worker replica: it declares the queue and dispatches nothing.
	worker := newPeerManager(t, func(cfg *Config) { cfg.Queues = []string{"emails"} })

	var immediate, delayed atomic.Bool
	worker.RegisterHandler("send-email", contract.JobHandlerFunc(
		func(_ context.Context, j contract.Job) error {
			switch j.Payload() {
			case "now":
				immediate.Store(true)
			case "later":
				delayed.Store(true)
			}
			return nil
		},
	))
	require.NoError(t, worker.Start(ctx))
	defer worker.Stop(ctx)

	testutil.AssertEventually(t, immediate.Load, 30*time.Second,
		"a declared queue should be consumed without a Dispatch in this process")
	testutil.AssertEventually(t, delayed.Load, 30*time.Second,
		"a delayed job on a declared queue should be promoted and consumed")
}

// TestManagerIntegration_ScheduleQueueIsServedFromStart is the same gap for
// the queue a schedule names: registering the schedule is what tells this
// replica that the queue exists, also when its own scheduler is switched off
// and another replica does the dispatching.
func TestManagerIntegration_ScheduleQueueIsServedFromStart(t *testing.T) {
	// The replica whose scheduler dispatches. Here it is played by hand.
	scheduler := newTestManager(t)
	defer scheduler.redis.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A replica that runs the schedule's jobs and leaves the scheduling to others.
	worker := newPeerManager(t, func(cfg *Config) { cfg.SchedulerEnabled = false })

	var ran atomic.Bool
	require.NoError(t, worker.RegisterSchedule(&contract.ScheduledJob{
		Name:     "nightly-cleanup",
		Schedule: DailyAt(3, 0),
		Queue:    "maintenance",
		Handler: contract.JobHandlerFunc(func(context.Context, contract.Job) error {
			ran.Store(true)
			return nil
		}),
	}))
	require.NoError(t, worker.Start(ctx))
	defer worker.Stop(ctx)

	_, err := scheduler.Dispatch(ctx, &contract.JobDefinition{
		Name: "nightly-cleanup", Queue: "maintenance",
	})
	require.NoError(t, err)

	testutil.AssertEventually(t, ran.Load, 30*time.Second,
		"the queue of a registered schedule should be consumed")
}
