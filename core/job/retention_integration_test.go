//go:build integration

package job

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

// A finished job's record expires after Retention; a job still to run keeps its
// record, so nothing waiting can vanish.
func TestManagerIntegration_FinishedRecordsExpire(t *testing.T) {
	manager := newTestManager(t)
	manager.config.Retention = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	manager.RegisterHandler("ok", contract.JobHandlerFunc(func(context.Context, contract.Job) error { return nil }))
	require.NoError(t, manager.Start(ctx))
	defer manager.Stop(ctx)

	ttl := func(id string) time.Duration {
		d, err := manager.redis.TTL(ctx, manager.jobKey(id)).Result()
		require.NoError(t, err)
		return d
	}
	assertRetained := func(id, what string) {
		d := ttl(id)
		assert.True(t, d > time.Hour-time.Minute && d <= time.Hour, "%s: TTL %v, want about an hour", what, d)
	}

	completed, err := manager.Dispatch(ctx, &contract.JobDefinition{Name: "ok"})
	require.NoError(t, err)
	waitForJobStatus(t, manager, completed, contract.JobStatusCompleted)
	assertRetained(completed, "completed")

	failed, err := manager.Dispatch(ctx, &contract.JobDefinition{Name: "nobody-handles-this", MaxAttempts: 1})
	require.NoError(t, err)
	waitForJobStatus(t, manager, failed, contract.JobStatusFailed)
	assertRetained(failed, "failed")

	scheduled, err := manager.Dispatch(ctx, &contract.JobDefinition{Name: "ok", Delay: time.Hour})
	require.NoError(t, err)
	assert.Equal(t, time.Duration(-1), ttl(scheduled), "a scheduled job's record must not expire")

	require.NoError(t, manager.Cancel(ctx, scheduled))
	assertRetained(scheduled, "cancelled")
}

// The dead-letter list keeps its newest DLQMaxLen entries.
func TestManagerIntegration_DLQIsCapped(t *testing.T) {
	manager := newTestManager(t)
	manager.config.DLQMaxLen = 3
	ctx := context.Background()

	for _, id := range []string{"j1", "j2", "j3", "j4", "j5"} {
		require.NoError(t, manager.moveToDLQ(ctx, &jobImpl{id: id, name: "x", queue: "default"}))
	}

	entries, err := manager.redis.LRange(ctx, manager.dlqKey("default"), 0, -1).Result()
	require.NoError(t, err)
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		var d struct {
			JobID string `json:"job_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(e), &d))
		ids = append(ids, d.JobID)
	}
	assert.Equal(t, []string{"j5", "j4", "j3"}, ids)
}
