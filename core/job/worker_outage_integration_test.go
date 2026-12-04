//go:build integration

package job

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	"go.oease.dev/goe/v2/core/internal/testutil"
)

// logged reports whether a line at level whose message contains text was recorded.
func (l *recordingLogger) logged(level, text string) bool {
	for _, e := range l.at(level) {
		if strings.Contains(e.msg, text) {
			return true
		}
	}
	return false
}

// TestManagerIntegration_WorkersRecoverFromRedisOutage runs an outage from
// start to end against a real server: the workers of a manager that cannot
// reach Redis say so and back off, and when Redis is reachable again they
// take up the queue on their own and say that too.
func TestManagerIntegration_WorkersRecoverFromRedisOutage(t *testing.T) {
	// The replica that dispatches. Its connection is not affected.
	web := newTestManager(t)
	defer web.redis.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	logger := &recordingLogger{}
	worker, err := NewManager(getTestConfig(), logger)
	require.NoError(t, err)

	// Give the worker replica a connection that can be cut: while offline is
	// set no connection to Redis can be opened, as when the server is down.
	var offline atomic.Bool
	offline.Store(true)
	require.NoError(t, worker.redis.Close())
	worker.redis = redis.NewClient(&redis.Options{
		Addr: testRedisAddr(),
		DB:   worker.config.RedisDB,
		Dialer: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if offline.Load() {
				return nil, errRedisOffline
			}
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	})

	var ran atomic.Bool
	worker.RegisterHandler("after-outage", contract.JobHandlerFunc(
		func(context.Context, contract.Job) error {
			ran.Store(true)
			return nil
		},
	))

	require.NoError(t, worker.Start(ctx))
	defer worker.Stop(ctx)

	testutil.AssertEventually(t, func() bool {
		return logger.logged("error", "cannot take jobs from Redis")
	}, 30*time.Second, "the outage should be reported")

	_, err = web.Dispatch(ctx, &contract.JobDefinition{Name: "after-outage", Payload: "test"})
	require.NoError(t, err)

	// Redis is back.
	offline.Store(false)

	testutil.AssertEventually(t, ran.Load, 60*time.Second,
		"the workers should take up the queue again without a restart")
	testutil.AssertEventually(t, func() bool {
		return logger.logged("info", "can take jobs from Redis again")
	}, 30*time.Second, "the recovery should be reported")

	outages := 0
	for _, e := range logger.at("error") {
		if strings.Contains(e.msg, "cannot take jobs from Redis") {
			outages++
		}
	}
	require.Equal(t, 1, outages, "one outage is one error line, whatever the number of workers and attempts")
}
