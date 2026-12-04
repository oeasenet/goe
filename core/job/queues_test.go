package job

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

// errRedisOffline is what every connection attempt of an offline client fails with.
var errRedisOffline = errors.New("dial tcp: connect: connection refused")

// newOfflineRedis returns a client whose connection attempts all fail at
// once, without touching the network. It stands for a Redis that is down, and
// lets the default test lane run a manager's goroutines with no server.
func newOfflineRedis() *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr: "redis.invalid:6379",
		Dialer: func(context.Context, string, string) (net.Conn, error) {
			return nil, errRedisOffline
		},
		// One attempt per command: no retries inside the client.
		MaxRetries:    -1,
		DialerRetries: 1,
	})
}

// newOfflineManager builds a manager on an offline Redis. NewManager cannot
// be used for that: it pings.
func newOfflineManager(logger contract.Logger) *Manager {
	cfg := DefaultConfig()
	cfg.Concurrency = 1
	cfg.PollInterval = 10 * time.Millisecond
	cfg.SchedulerInterval = 5 * time.Millisecond
	cfg.ShutdownTimeout = 10 * time.Second

	return &Manager{
		config:      cfg,
		logger:      logger,
		redis:       newOfflineRedis(),
		stopCh:      make(chan struct{}),
		handlers:    make(map[string]contract.JobHandler),
		schedules:   make(map[string]*contract.ScheduledJob),
		totalQueues: []string{cfg.DefaultQueue},
		stats:       &managerStats{queueStats: make(map[string]*queueStatsInternal)},
	}
}

// TestRegisterSchedule_TracksItsQueue: a schedule names the queue its jobs
// run on, but registering it did not make the manager serve that queue. The
// queue was picked up only when the scheduler in this process dispatched to
// it, so a job of that schedule that was already waiting — retried or delayed
// before a restart, or dispatched by another instance — sat there until then,
// and for ever on an instance with the scheduler switched off.
func TestRegisterSchedule_TracksItsQueue(t *testing.T) {
	m := newRegistryOnlyManager()
	m.totalQueues = []string{m.config.DefaultQueue}

	require.NoError(t, m.RegisterSchedule(&contract.ScheduledJob{
		Name:     "nightly-cleanup",
		Schedule: DailyAt(3, 0),
		Handler:  noopHandler(),
		Queue:    "maintenance",
	}))
	assert.Equal(t, []string{"default", "maintenance"}, m.totalQueues)

	// A schedule on the default queue adds nothing.
	require.NoError(t, m.RegisterSchedule(&contract.ScheduledJob{
		Name:     "heartbeat",
		Schedule: Every(time.Minute),
		Handler:  noopHandler(),
	}))
	assert.Equal(t, []string{"default", "maintenance"}, m.totalQueues)
}

// TestInitialQueues covers the queues a manager serves from start: the
// default queue, then the declared ones, each once.
func TestInitialQueues(t *testing.T) {
	cfg := DefaultConfig()
	assert.Equal(t, []string{"default"}, initialQueues(cfg))

	cfg.Queues = []string{"emails", "default", "reports", "emails", ""}
	assert.Equal(t, []string{"default", "emails", "reports"}, initialQueues(cfg))

	cfg.DefaultQueue = "critical"
	cfg.Queues = []string{"emails"}
	assert.Equal(t, []string{"critical", "emails"}, initialQueues(cfg))
}

// TestManager_QueueRegistryIsRaceFree is a -race test. The promoter and Stats
// read the manager's queue list, and Stats the worker list and the schedule
// map, without the locks that Dispatch and RegisterSchedule hold when they
// add to them. A queue used for the first time while the manager was running,
// or a /stats request during startup, was a data race; on the queue list that
// is a slice read while it is being appended to.
func TestManager_QueueRegistryIsRaceFree(t *testing.T) {
	m := newOfflineManager(&nopLogger{})
	// The scheduler is not what this test is about, and it would only log.
	m.config.SchedulerEnabled = false

	ctx := context.Background()
	require.NoError(t, m.Start(ctx))

	const n = 20
	var wg sync.WaitGroup

	// New queues appear while the manager runs, as with Dispatch to a queue
	// that has not been used before.
	wg.Go(func() {
		for i := range n {
			m.trackQueue("queue-" + strconv.Itoa(i))
		}
	})

	// Schedules are registered while the manager runs.
	wg.Go(func() {
		for i := range n {
			assert.NoError(t, m.RegisterSchedule(&contract.ScheduledJob{
				Name:     "schedule-" + strconv.Itoa(i),
				Schedule: Every(time.Hour),
				Handler:  noopHandler(),
				Queue:    "scheduled-" + strconv.Itoa(i),
			}))
		}
	})

	// Meanwhile somebody reads the statistics, and the promoter ticks every
	// 5ms on its own.
	wg.Go(func() {
		for range n {
			stats, err := m.Stats(ctx)
			assert.NoError(t, err)
			assert.NotNil(t, stats)
			time.Sleep(time.Millisecond)
		}
	})

	wg.Wait()
	require.NoError(t, m.Stop(ctx))

	stats, err := m.Stats(ctx)
	require.NoError(t, err)
	assert.Len(t, stats.Queues, 1+2*n)
	assert.Equal(t, 1+2*n, stats.Workers.Total, "one worker per queue")
	assert.Equal(t, n, stats.Scheduler.RegisteredJobs)
}
