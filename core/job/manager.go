package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"go.oease.dev/goe/v2/contract"
)

var (
	ErrJobNotFound       = errors.New("job not found")
	ErrHandlerNotFound   = errors.New("handler not found for job")
	ErrJobAlreadyExists  = errors.New("job with this unique key already exists")
	ErrManagerNotRunning = errors.New("job manager is not running")
	ErrScheduleExists    = errors.New("scheduled job with this name already exists")
	ErrScheduleNotFound  = errors.New("scheduled job not found")
	ErrInvalidSchedule   = errors.New("invalid scheduled job")
)

// promoteScript atomically moves due jobs from the scheduled sorted set to the
// ready list. Because ZRangeByScore + ZRem + LPush must be atomic to prevent
// duplicate processing across multiple app instances, this is done in a Lua
// script executed inside Redis.
//
// KEYS[1] = scheduled sorted-set key
// KEYS[2] = ready list key
// ARGV[1] = current time in milliseconds (max score)
//
// Returns the list of promoted job IDs.
var promoteScript = redis.NewScript(`
local jobs = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, 100)
local promoted = {}
for _, job_id in ipairs(jobs) do
    if redis.call('ZREM', KEYS[1], job_id) == 1 then
        redis.call('LPUSH', KEYS[2], job_id)
        table.insert(promoted, job_id)
    end
end
return promoted
`)

// replaceIfUnchangedScript is a compare-and-set on one string key: the new
// value is stored only if the key still holds the value the caller read.
//
// KEYS[1] = key
// ARGV[1] = the value that was read
// ARGV[2] = the value to store
//
// Returns 1 if the value was replaced, 0 if the key holds something else.
var replaceIfUnchangedScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
    redis.call('SET', KEYS[1], ARGV[2])
    return 1
end
return 0
`)

// deleteIfEqualScript deletes a key only if it holds the given value, so that
// an owner releases its own reservation and never a later one.
//
// KEYS[1] = key
// ARGV[1] = the value the key must hold
//
// Returns 1 if the key was deleted, 0 otherwise.
var deleteIfEqualScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('DEL', KEYS[1])
end
return 0
`)

// claimScheduleRunScript advances a schedule's last-run marker, but only for
// the instance that read the marker it replaces. Several instances can find
// the same occurrence due at the same moment; the marker changes hands once,
// so exactly one of them gets to dispatch.
//
// KEYS[1] = last-run marker of the schedule
// ARGV[1] = the marker value the caller read
// ARGV[2] = the new marker value
// ARGV[3] = marker TTL in milliseconds
//
// Returns 1 if the marker was advanced, 0 if it holds something else by now.
var claimScheduleRunScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
    redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
    return 1
end
return 0
`)

// Manager implements the contract.JobManager interface
type Manager struct {
	config  *Config
	logger  contract.Logger
	redis   redis.UniversalClient
	running atomic.Bool
	stopCh  chan struct{}
	wg      sync.WaitGroup

	// Handler registry
	handlers   map[string]contract.JobHandler
	handlersMu sync.RWMutex

	// Scheduled jobs
	schedules   map[string]*contract.ScheduledJob
	schedulesMu sync.RWMutex

	// Worker management
	workers     []*worker
	workersMu   sync.Mutex
	activeJobs  atomic.Int64
	totalQueues []string

	// popFailing is the number of workers whose last attempt to take a job
	// from Redis failed. An outage is logged when it leaves zero and the
	// recovery when it returns there, so one outage is one pair of lines
	// however many workers it hits.
	popFailing atomic.Int64

	// Leases of the jobs this process runs (lease.go). leaseMu guards leases
	// and renewFailing; the heartbeat goroutine renews the leases until
	// stopHeartbeat is closed, which Stop does after the last job ended.
	leaseMu       sync.Mutex
	leases        map[string]*lease
	renewFailing  bool
	stopHeartbeat chan struct{}
	heartbeatWG   sync.WaitGroup

	// jobsCtx is the context the handlers run under. Stop cancels it when
	// the jobs still running have not finished within ShutdownTimeout.
	jobsCtx    context.Context
	cancelJobs context.CancelFunc

	// Statistics
	stats *managerStats
}

// jobCancelGrace is how long Stop waits, once ShutdownTimeout has run out and
// the handlers' contexts are cancelled, for them to return and record their
// outcome. A handler that honours its context returns at once, and recording
// its outcome takes a few Redis round trips; five seconds covers that with a
// wide margin without holding a stop up much longer.
const jobCancelGrace = 5 * time.Second

// managerStats tracks job statistics
type managerStats struct {
	processed  atomic.Int64
	failed     atomic.Int64
	completed  atomic.Int64
	retried    atomic.Int64
	mu         sync.RWMutex
	queueStats map[string]*queueStatsInternal
}

type queueStatsInternal struct {
	running   atomic.Int64
	completed atomic.Int64
	failed    atomic.Int64
}

// newRedisClient builds the Redis client for the resolved configuration.
// Priority mirrors LoadConfig: a URL wins over hosts. Credentials from
// JOB_REDIS_USERNAME/JOB_REDIS_PASSWORD fill in whenever the URL does not
// embed its own, so credential-free URLs (and endpoints chosen in code) still
// authenticate from the environment.
func newRedisClient(config *Config) (redis.UniversalClient, error) {
	if config.RedisURL != "" {
		opt, err := redis.ParseURL(config.RedisURL)
		if err != nil {
			return nil, fmt.Errorf("failed to parse Redis URL: %w", err)
		}
		opt.PoolSize = config.RedisPoolSize
		if opt.Username == "" {
			opt.Username = config.RedisUsername
		}
		if opt.Password == "" {
			opt.Password = config.RedisPassword
		}
		return redis.NewClient(opt), nil
	}

	return redis.NewUniversalClient(&redis.UniversalOptions{
		Addrs:    config.RedisHosts,
		Username: config.RedisUsername,
		Password: config.RedisPassword,
		DB:       config.RedisDB,
		PoolSize: config.RedisPoolSize,
	}), nil
}

// initialQueues returns the queues a manager serves from start: the default
// queue, then the queues declared with JOB_QUEUES or WithQueues, each once.
func initialQueues(config *Config) []string {
	queues := []string{config.DefaultQueue}
	for _, queue := range config.Queues {
		if queue != "" && !slices.Contains(queues, queue) {
			queues = append(queues, queue)
		}
	}
	return queues
}

// NewManager creates a new job manager
func NewManager(config *Config, logger contract.Logger) (*Manager, error) {
	// Create Redis client
	redisClient, err := newRedisClient(config)
	if err != nil {
		return nil, err
	}

	// Test connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := redisClient.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("failed to connect to Redis: %w", err)
	}

	m := &Manager{
		config:      config,
		logger:      logger,
		redis:       redisClient,
		stopCh:      make(chan struct{}),
		handlers:    make(map[string]contract.JobHandler),
		schedules:   make(map[string]*contract.ScheduledJob),
		totalQueues: initialQueues(config),
		stats: &managerStats{
			queueStats: make(map[string]*queueStatsInternal),
		},
		leases: make(map[string]*lease),
	}
	m.jobsCtx, m.cancelJobs = context.WithCancel(context.Background())

	// The queues known from the start get their statistics entry the same
	// way a queue tracked later does.
	for _, queue := range m.totalQueues {
		m.stats.queueStats[queue] = &queueStatsInternal{}
	}

	return m, nil
}

// queues returns a snapshot of the queues this manager serves. totalQueues
// is appended to under workersMu by trackQueue, at any time and from any
// goroutine, so every reader goes through here.
func (m *Manager) queues() []string {
	m.workersMu.Lock()
	defer m.workersMu.Unlock()
	return slices.Clone(m.totalQueues)
}

// RegisterHandler registers a handler for a job name
func (m *Manager) RegisterHandler(name string, handler contract.JobHandler) {
	m.handlersMu.Lock()
	defer m.handlersMu.Unlock()
	m.handlers[name] = handler
	m.logger.Debug("Registered job handler", "name", name)
}

// RegisterSchedule registers a recurring scheduled job
func (m *Manager) RegisterSchedule(job *contract.ScheduledJob) error {
	// Validate before taking the lock. Without these checks a nil Schedule
	// panicked inside the scheduler goroutine, which has no recover and so took
	// the process down, and a mistyped cron expression registered happily and
	// then never fired — silently, since Cron() turns a parse failure into a
	// schedule whose next run is in the year 9999.
	if job == nil {
		return fmt.Errorf("%w: job must not be nil", ErrInvalidSchedule)
	}
	if job.Name == "" {
		return fmt.Errorf("%w: name must not be empty", ErrInvalidSchedule)
	}
	if job.Handler == nil {
		return fmt.Errorf("%w: %s: handler must not be nil", ErrInvalidSchedule, job.Name)
	}
	if job.Schedule == nil {
		return fmt.Errorf("%w: %s: schedule must not be nil", ErrInvalidSchedule, job.Name)
	}
	if err := scheduleErr(job.Schedule); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrInvalidSchedule, job.Name, err)
	}

	m.schedulesMu.Lock()

	if _, exists := m.schedules[job.Name]; exists {
		m.schedulesMu.Unlock()
		return ErrScheduleExists
	}

	// Set defaults
	if job.Queue == "" {
		job.Queue = m.config.DefaultQueue
	}
	if job.Timeout <= 0 {
		job.Timeout = m.config.DefaultTimeout
	}
	if job.MaxAttempts <= 0 {
		job.MaxAttempts = m.config.DefaultMaxAttempts
	}

	m.schedules[job.Name] = job
	queue := job.Queue
	m.schedulesMu.Unlock()

	// Serve the schedule's queue from now on. Its jobs may be waiting
	// already — retried or delayed before a restart, or dispatched by
	// another instance — and would otherwise wait until the scheduler in
	// this process dispatches to the queue, which an instance with the
	// scheduler switched off never does. Done outside schedulesMu: trackQueue
	// takes workersMu and can start workers.
	m.trackQueue(queue)

	m.logger.Debug("Registered scheduled job",
		"name", job.Name,
		"schedule", job.Schedule.String(),
		"queue", queue,
	)

	return nil
}

// UnregisterSchedule removes a scheduled job
func (m *Manager) UnregisterSchedule(name string) error {
	m.schedulesMu.Lock()
	defer m.schedulesMu.Unlock()

	if _, exists := m.schedules[name]; !exists {
		return ErrScheduleNotFound
	}

	delete(m.schedules, name)

	// Drop the shared last-run marker so re-registering the schedule later
	// anchors afresh rather than inheriting a stale occurrence. Guarded because
	// the schedule registry is usable without a Redis client, and unregistering
	// should not depend on one.
	if m.redis != nil {
		if err := m.redis.Del(context.Background(), m.scheduleLastRunKey(name)).Err(); err != nil {
			m.logger.Warn("Failed to clear schedule last-run time",
				"name", name, "error", err)
		}
	}

	m.logger.Debug("Unregistered scheduled job", "name", name)
	return nil
}

// Dispatch dispatches a job for immediate or delayed execution
func (m *Manager) Dispatch(ctx context.Context, def *contract.JobDefinition) (string, error) {
	// Apply defaults
	if def.Queue == "" {
		def.Queue = m.config.DefaultQueue
	}
	if def.MaxAttempts <= 0 {
		def.MaxAttempts = m.config.DefaultMaxAttempts
	}
	if def.Timeout <= 0 {
		def.Timeout = m.config.DefaultTimeout
	}
	if def.UniqueFor <= 0 {
		def.UniqueFor = m.config.DefaultUniqueTTL
	}

	// Create job first so we have the ID for the uniqueness key
	job, err := newJob(def)
	if err != nil {
		return "", fmt.Errorf("failed to create job: %w", err)
	}

	// Atomically reserve uniqueness key using SetNX (atomic check-and-set).
	// This prevents the TOCTOU race where two instances both pass an Exists
	// check before either sets the key.
	if def.UniqueKey != "" {
		uniqueKeyRedis := m.uniqueKey(def.Queue, def.UniqueKey)
		set, err := m.redis.SetNX(ctx, uniqueKeyRedis, job.id, def.UniqueFor).Result()
		if err != nil {
			return "", fmt.Errorf("failed to check job uniqueness: %w", err)
		}
		if !set {
			return "", ErrJobAlreadyExists
		}
	}

	// Serialize job
	jobData, err := job.toJobData()
	if err != nil {
		return "", fmt.Errorf("failed to serialize job: %w", err)
	}
	jobBytes, err := jobData.marshal()
	if err != nil {
		return "", fmt.Errorf("failed to marshal job: %w", err)
	}

	// Store job data
	jobKey := m.jobKey(job.id)
	if err := m.redis.Set(ctx, jobKey, jobBytes, 0).Err(); err != nil {
		return "", fmt.Errorf("failed to store job: %w", err)
	}

	// Add to appropriate queue
	if job.status == contract.JobStatusScheduled {
		// Add to scheduled queue (sorted set with score = scheduled time)
		scheduledKey := m.scheduledKey(job.queue)
		if err := m.redis.ZAdd(ctx, scheduledKey, redis.Z{
			Score:  float64(job.scheduledAt.UnixMilli()),
			Member: job.id,
		}).Err(); err != nil {
			return "", fmt.Errorf("failed to schedule job: %w", err)
		}
	} else {
		// Add to ready queue
		queueKey := m.queueKey(job.queue)
		if err := m.redis.LPush(ctx, queueKey, job.id).Err(); err != nil {
			return "", fmt.Errorf("failed to queue job: %w", err)
		}
	}

	// Track queue
	m.trackQueue(def.Queue) //nolint:contextcheck // trackQueue starts long-lived worker goroutines that must outlive the request context

	m.logger.Debug("Dispatched job",
		"id", job.id,
		"name", job.name,
		"queue", job.queue,
		"status", job.status,
		"scheduled_at", job.scheduledAt,
	)

	return job.id, nil
}

// DispatchMany dispatches multiple jobs in a batch
func (m *Manager) DispatchMany(ctx context.Context, jobs []*contract.JobDefinition) ([]string, error) {
	ids := make([]string, 0, len(jobs))
	for _, def := range jobs {
		id, err := m.Dispatch(ctx, def)
		if err != nil {
			// Continue on duplicate key errors
			if errors.Is(err, ErrJobAlreadyExists) {
				ids = append(ids, "")
				continue
			}
			return ids, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// Cancel cancels a pending or scheduled job.
//
// A cancelled job is not run: its id is taken out of the queue it was waiting
// in, and a worker that still gets hold of the id skips the job when it loads
// it and sees the cancelled status. The job's uniqueness key is released, so
// the same unique job can be dispatched again at once.
//
// Cancel does not interrupt work in progress. A job that a worker loaded
// before the cancellation was stored runs to its end.
func (m *Manager) Cancel(ctx context.Context, jobID string) error {
	job, err := m.getJobInternal(ctx, jobID)
	if err != nil {
		return err
	}

	// Can only cancel pending or scheduled jobs
	if job.status != contract.JobStatusPending && job.status != contract.JobStatusScheduled {
		return fmt.Errorf("cannot cancel job with status %s", job.status)
	}

	// Save original status before overwriting so we remove from the correct queue
	originalStatus := job.status

	// Update status
	job.status = contract.JobStatusCancelled
	job.completedAt = time.Now()

	// Save updated job
	if err := m.saveJob(ctx, job); err != nil {
		return err
	}

	// Remove from queues based on original status
	if originalStatus == contract.JobStatusScheduled {
		scheduledKey := m.scheduledKey(job.queue)
		m.redis.ZRem(ctx, scheduledKey, jobID)
	} else {
		queueKey := m.queueKey(job.queue)
		m.redis.LRem(ctx, queueKey, 0, jobID)
	}

	// Release the uniqueness key, as the worker does when a job ends. Only
	// this job's reservation: once UniqueFor has run out another job may hold
	// the key, and that one must keep it.
	if job.uniqueKey != "" {
		uniqueKeyRedis := m.uniqueKey(job.queue, job.uniqueKey)
		if err := deleteIfEqualScript.Run(ctx, m.redis, []string{uniqueKeyRedis}, jobID).Err(); err != nil {
			m.logger.Warn("Failed to release uniqueness key of cancelled job",
				"id", jobID, "unique_key", job.uniqueKey, "error", err)
		}
	}

	m.logger.Debug("Cancelled job", "id", jobID)
	return nil
}

// Get retrieves a job by ID
func (m *Manager) Get(ctx context.Context, jobID string) (contract.Job, error) {
	return m.getJobInternal(ctx, jobID)
}

func (m *Manager) getJobInternal(ctx context.Context, jobID string) (*jobImpl, error) {
	jobKey := m.jobKey(jobID)
	data, err := m.redis.Get(ctx, jobKey).Bytes()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, ErrJobNotFound
		}
		return nil, fmt.Errorf("failed to get job: %w", err)
	}

	jobData, err := unmarshalJobData(data)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal job: %w", err)
	}

	return fromJobData(jobData), nil
}

func (m *Manager) saveJob(ctx context.Context, job *jobImpl) error {
	jobData, err := job.toJobData()
	if err != nil {
		return err
	}
	jobBytes, err := jobData.marshal()
	if err != nil {
		return err
	}
	return m.redis.Set(ctx, m.jobKey(job.id), jobBytes, m.recordTTL(job.status)).Err()
}

// recordTTL keeps a finished job's record for Retention and a job still to run
// for good, so a waiting job can never lose its record.
func (m *Manager) recordTTL(status contract.JobStatus) time.Duration {
	switch status {
	case contract.JobStatusCompleted, contract.JobStatusFailed, contract.JobStatusCancelled:
		return m.config.Retention
	default:
		return 0
	}
}

// Start starts the job workers and scheduler
func (m *Manager) Start(_ context.Context) error {
	if m.running.Load() {
		return nil
	}

	m.running.Store(true)
	m.stopCh = make(chan struct{})

	// Use a background context for all long-running goroutines.
	// The Fx startup context passed here expires after StartTimeout (2 min),
	// which would kill all background goroutines. Graceful shutdown is handled
	// by closing stopCh in Stop().
	bgCtx := context.Background()

	// Start workers for each queue known so far: the default queue, the
	// declared ones (JOB_QUEUES / WithQueues) and those of the schedules and
	// dispatches that came before Start. Later ones get theirs in trackQueue.
	m.workersMu.Lock()
	for _, queue := range m.totalQueues {
		for i := 0; i < m.config.Concurrency; i++ {
			w := newWorker(m, queue, i)
			m.workers = append(m.workers, w)
			m.wg.Go(func() {
				w.run(bgCtx)
			})
		}
	}
	queues := slices.Clone(m.totalQueues)
	m.workersMu.Unlock()

	// Start scheduler if enabled
	if m.config.SchedulerEnabled {
		m.wg.Go(func() {
			m.runScheduler(bgCtx)
		})
	}

	// Start scheduled job promoter
	m.wg.Go(func() {
		m.runPromoter(bgCtx)
	})

	// Take back the jobs of stopped workers, and keep the leases of the
	// jobs run here. The heartbeat is not one of m.wg: it has to outlast the
	// workers, whose jobs it keeps leased while Stop waits for them.
	m.wg.Go(func() {
		m.runReaper(bgCtx)
	})
	m.stopHeartbeat = make(chan struct{})
	stop := m.stopHeartbeat
	m.heartbeatWG.Go(func() {
		m.runHeartbeat(stop)
	})

	m.logger.Info("Job manager started",
		"queues", queues,
		"workers_per_queue", m.config.Concurrency,
		"scheduler_enabled", m.config.SchedulerEnabled,
	)

	return nil
}

// Stop gracefully stops all workers.
//
// Workers take no new job and the jobs running are given ShutdownTimeout to
// finish, their leases renewed meanwhile. When that runs out, or ctx ends
// first, the handlers' contexts are cancelled; a handler that honours its
// context then returns, and its attempt is recorded as failed and retried.
// After a short grace the heartbeat stops and Redis is closed. A handler that
// still runs keeps its job leased until the lease expires; another instance
// then takes the job back and runs it again.
func (m *Manager) Stop(ctx context.Context) error {
	if !m.running.Load() {
		return nil
	}

	m.logger.Debug("Stopping job manager...")

	// Signal all goroutines to stop
	close(m.stopCh)
	m.running.Store(false)

	// Wait for graceful shutdown with timeout
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		m.logger.Info("Job manager stopped gracefully")
	case <-time.After(m.config.ShutdownTimeout):
		m.logger.Warn("Job manager shutdown timed out; cancelling the jobs still running",
			"active_jobs", m.activeJobs.Load())
		m.cancelJobs()
		select {
		case <-done:
		case <-time.After(jobCancelGrace):
		case <-ctx.Done():
		}
	case <-ctx.Done():
		m.logger.Warn("Job manager shutdown cancelled; cancelling the jobs still running",
			"active_jobs", m.activeJobs.Load())
		m.cancelJobs()
	}

	// Jobs still running past this point keep their leases until they expire.
	if m.stopHeartbeat != nil {
		close(m.stopHeartbeat)
		m.heartbeatWG.Wait()
	}

	// Close Redis connection
	if err := m.redis.Close(); err != nil {
		m.logger.Warn("Error closing Redis connection", "error", err)
	}

	return nil
}

// Health checks the health of the job system
func (m *Manager) Health(ctx context.Context) error {
	return m.redis.Ping(ctx).Err()
}

// Stats returns job system statistics
func (m *Manager) Stats(ctx context.Context) (*contract.JobStats, error) {
	// The worker list, the queue list and the schedule map all grow while
	// the manager runs, each under its own lock; read them the same way.
	m.workersMu.Lock()
	totalWorkers := len(m.workers)
	queues := slices.Clone(m.totalQueues)
	m.workersMu.Unlock()

	m.schedulesMu.RLock()
	registeredJobs := len(m.schedules)
	m.schedulesMu.RUnlock()

	stats := &contract.JobStats{
		Queues: make(map[string]*contract.QueueStats),
		Workers: &contract.WorkerStats{
			Total:  totalWorkers,
			Active: int(m.activeJobs.Load()),
		},
		Scheduler: &contract.SchedulerStats{
			RegisteredJobs: registeredJobs,
			Running:        m.running.Load() && m.config.SchedulerEnabled,
		},
	}

	stats.Workers.Idle = stats.Workers.Total - stats.Workers.Active

	// Get queue stats
	for _, queue := range queues {
		queueStats := &contract.QueueStats{Name: queue}

		// Count pending jobs
		queueKey := m.queueKey(queue)
		pending, _ := m.redis.LLen(ctx, queueKey).Result()
		queueStats.Pending = pending

		// Count scheduled jobs
		scheduledKey := m.scheduledKey(queue)
		scheduled, _ := m.redis.ZCard(ctx, scheduledKey).Result()
		queueStats.Scheduled = scheduled

		// Get internal stats if available
		m.stats.mu.RLock()
		if internal, ok := m.stats.queueStats[queue]; ok {
			queueStats.Running = internal.running.Load()
			queueStats.Completed = internal.completed.Load()
			queueStats.Failed = internal.failed.Load()
		}
		m.stats.mu.RUnlock()

		stats.Queues[queue] = queueStats
	}

	// Get next scheduled run time
	m.schedulesMu.RLock()
	var nextRun time.Time
	now := time.Now()
	for _, sched := range m.schedules {
		next := sched.Schedule.Next(now)
		if nextRun.IsZero() || next.Before(nextRun) {
			nextRun = next
		}
	}
	stats.Scheduler.NextRun = nextRun
	m.schedulesMu.RUnlock()

	return stats, nil
}

// scheduleLastRunTTL bounds how long a schedule's last-run marker survives
// without being refreshed, so markers for schedules that have been removed do
// not accumulate in Redis.
const scheduleLastRunTTL = 30 * 24 * time.Hour

// scheduleLastRunKey returns the Redis key holding the last dispatch time for a
// named schedule.
func (m *Manager) scheduleLastRunKey(name string) string {
	return m.config.KeyPrefix + "schedule:lastrun:" + name
}

// claimScheduleRun moves a schedule's last-run marker from the value the
// caller read to now, and reports whether it did. It fails, without an error,
// when the marker holds anything else by then: another instance was first.
func (m *Manager) claimScheduleRun(ctx context.Context, key, read string, now time.Time) (bool, error) {
	claimed, err := claimScheduleRunScript.Run(ctx, m.redis, []string{key},
		read, now.Format(time.RFC3339Nano), scheduleLastRunTTL.Milliseconds(),
	).Int()
	if err != nil {
		return false, err
	}
	return claimed == 1, nil
}

// runScheduler runs the scheduler for recurring jobs: on every tick it checks
// the registered schedules and dispatches the ones that are due.
//
// Every instance does this on every one of its ticks; nothing elects a single
// scheduler. What keeps several instances from dispatching the same
// occurrence is the claim in dispatchDueSchedules. (A lock per tick used to
// stand here. It was held for the tick interval plus 500ms and never
// released, so the instance holding it skipped its own next tick, and a
// single instance checked its schedules only every second tick.)
func (m *Manager) runScheduler(ctx context.Context) {
	ticker := time.NewTicker(m.config.SchedulerInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			m.dispatchDueSchedules(ctx, now)
		}
	}
}

// dispatchDueSchedules dispatches every schedule whose next occurrence has
// arrived. It is safe to call from any number of instances at once.
//
// Last-run times live in Redis rather than in process memory. Keeping them in a
// map meant an unseen schedule had a zero last-run, and Schedule.Next(zeroTime)
// returns a moment in year 1 — always in the past — so every schedule fired
// immediately on the first tick regardless of its period. A daily 03:00 report
// went out on every deploy.
//
// The shared marker is also what makes an occurrence dispatch once. An
// instance that finds a schedule due claims the occurrence by moving the
// marker from the value it read to now, in one atomic step, and dispatches
// only if that step succeeded. Every other instance that read the same marker
// loses the claim, and one that reads it afterwards finds the schedule not
// due. For schedules that do not allow overlap, the uniqueness key in
// Dispatch remains a second net.
func (m *Manager) dispatchDueSchedules(ctx context.Context, now time.Time) {
	// Snapshot under the read lock: Dispatch performs Redis round-trips, and
	// holding the read lock across them would stall RegisterSchedule and
	// UnregisterSchedule, which need the write lock.
	m.schedulesMu.RLock()
	due := make([]*contract.ScheduledJob, 0, len(m.schedules))
	for _, sched := range m.schedules {
		due = append(due, sched)
	}
	m.schedulesMu.RUnlock()

	for _, sched := range due {
		name := sched.Name
		key := m.scheduleLastRunKey(name)

		raw, err := m.redis.Get(ctx, key).Result()
		switch {
		case errors.Is(err, redis.Nil):
			// First time this schedule has been seen by any instance. Anchor it
			// to now so the first dispatch happens at its next legitimate
			// occurrence rather than immediately. Schedules are not backfilled.
			// SET NX: an instance that is late with its anchor must not put
			// the marker back behind an occurrence another one has claimed.
			if err := m.redis.SetNX(ctx, key, now.Format(time.RFC3339Nano), scheduleLastRunTTL).Err(); err != nil {
				m.logger.Error("Failed to anchor schedule last-run time",
					"name", name, "error", err)
			}
			continue
		case err != nil:
			m.logger.Error("Failed to read schedule last-run time",
				"name", name, "error", err)
			continue
		}

		lastRun, parseErr := time.Parse(time.RFC3339Nano, raw)
		if parseErr != nil {
			// Corrupt marker: re-anchor rather than firing off a zero-time run.
			m.logger.Error("Invalid schedule last-run time; re-anchoring",
				"name", name, "value", raw, "error", parseErr)
			if _, err := m.claimScheduleRun(ctx, key, raw, now); err != nil {
				m.logger.Error("Failed to re-anchor schedule last-run time",
					"name", name, "error", err)
			}
			continue
		}

		nextRun := sched.Schedule.Next(lastRun)
		if !nextRun.After(lastRun) || nextRun.After(now) {
			continue // not due yet
		}

		def := &contract.JobDefinition{
			Name:        name,
			Payload:     sched.Payload,
			Queue:       sched.Queue,
			MaxAttempts: sched.MaxAttempts,
			Timeout:     sched.Timeout,
			Tags:        sched.Tags,
		}

		// If no overlap allowed, use job name as unique key. The worker clears
		// this key when the job finishes, so it bounds concurrent runs rather
		// than rate-limiting the schedule.
		if !sched.Overlap {
			def.UniqueKey = fmt.Sprintf("scheduled:%s", name)
			def.UniqueFor = time.Hour
		}

		// Claim the occurrence before dispatching it: move the marker from the
		// value read above to now, and go on only if that worked. A claim that
		// is lost means another instance is dispatching this occurrence. A
		// claim that could not be made is retried on the next tick; without
		// it nothing would stop every instance from dispatching.
		//
		// The marker advances whether or not Dispatch then succeeds, so a
		// persistently failing schedule retries on its next occurrence instead
		// of every tick.
		claimed, err := m.claimScheduleRun(ctx, key, raw, now)
		if err != nil {
			m.logger.Error("Failed to record schedule last-run time",
				"name", name, "error", err)
			continue
		}
		if !claimed {
			continue
		}

		if _, err := m.Dispatch(ctx, def); err != nil {
			if !errors.Is(err, ErrJobAlreadyExists) {
				m.logger.Error("Failed to dispatch scheduled job",
					"name", name,
					"error", err,
				)
			}
			continue
		}
		m.logger.Debug("Dispatched scheduled job", "name", name)
	}
}

// runPromoter moves scheduled jobs to the ready queue when their time comes.
// Uses a Lua script for atomic promote to prevent duplicate processing when
// multiple app instances run concurrently.
func (m *Manager) runPromoter(ctx context.Context) {
	ticker := time.NewTicker(m.config.SchedulerInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := fmt.Sprintf("%d", time.Now().UnixMilli())

			for _, queue := range m.queues() {
				scheduledKey := m.scheduledKey(queue)
				queueKey := m.queueKey(queue)

				// Atomically: find due jobs, remove from sorted set, push to ready queue.
				// The Lua script ensures only one instance promotes each job, even if
				// multiple instances call ZRangeByScore at the same time.
				result, err := promoteScript.Run(ctx, m.redis,
					[]string{scheduledKey, queueKey}, now,
				).StringSlice()

				if err != nil && !errors.Is(err, redis.Nil) {
					m.logger.Warn("Failed to promote scheduled jobs", "queue", queue, "error", err)
					continue
				}

				// Update status for each promoted job
				for _, jobID := range result {
					m.markPromoted(ctx, jobID)
				}
			}
		}
	}
}

// markPromoted records that a job the promoter moved to the ready list is
// now pending — provided nothing else has touched the job since.
//
// The job is already in the ready list when this runs, so a worker may have
// taken it, and even finished it, and Cancel may have cancelled it. The
// record is therefore changed only while its status is still scheduled, and
// written with a compare-and-set against the bytes that were read: a record
// that moved on in the meantime is left as it is.
func (m *Manager) markPromoted(ctx context.Context, jobID string) {
	key := m.jobKey(jobID)

	read, err := m.redis.Get(ctx, key).Bytes()
	if err != nil {
		return
	}
	data, err := unmarshalJobData(read)
	if err != nil || data.Status != contract.JobStatusScheduled {
		return
	}

	data.Status = contract.JobStatusPending
	updated, err := data.marshal()
	if err != nil {
		return
	}
	if _, err := m.replaceIfUnchanged(ctx, key, read, updated); err != nil {
		m.logger.Warn("Failed to mark promoted job as pending", "job_id", jobID, "error", err)
	}
}

// replaceIfUnchanged stores updated under key only if the key still holds
// exactly the bytes in read, and reports whether it did.
func (m *Manager) replaceIfUnchanged(ctx context.Context, key string, read, updated []byte) (bool, error) {
	swapped, err := replaceIfUnchangedScript.Run(ctx, m.redis, []string{key}, read, updated).Int()
	if err != nil {
		return false, err
	}
	return swapped == 1, nil
}

// trackQueue ensures a queue is being watched: it joins the queues the
// promoter and Stats go through, and when the manager is running its workers
// are started. A queue that is already tracked is left as it is.
func (m *Manager) trackQueue(queue string) {
	m.workersMu.Lock()
	defer m.workersMu.Unlock()

	if slices.Contains(m.totalQueues, queue) {
		return
	}

	m.totalQueues = append(m.totalQueues, queue)

	// Start workers for new queue if manager is running
	if m.running.Load() {
		for i := 0; i < m.config.Concurrency; i++ {
			w := newWorker(m, queue, i)
			m.workers = append(m.workers, w)
			m.wg.Go(func() {
				w.run(context.Background())
			})
		}
	}

	// Initialize queue stats
	m.stats.mu.Lock()
	if _, ok := m.stats.queueStats[queue]; !ok {
		m.stats.queueStats[queue] = &queueStatsInternal{}
	}
	m.stats.mu.Unlock()
}

// Redis key helpers
func (m *Manager) jobKey(id string) string {
	return m.config.KeyPrefix + "data:" + id
}

func (m *Manager) queueKey(queue string) string {
	return m.config.KeyPrefix + "queue:" + queue
}

func (m *Manager) scheduledKey(queue string) string {
	return m.config.KeyPrefix + "scheduled:" + queue
}

func (m *Manager) uniqueKey(queue, key string) string {
	return m.config.KeyPrefix + "unique:" + queue + ":" + key
}

func (m *Manager) processingKey(queue string) string {
	return m.config.KeyPrefix + "processing:" + queue
}

func (m *Manager) dlqKey(queue string) string {
	return m.config.KeyPrefix + "dlq:" + queue
}

// getHandler returns the handler for a job name
func (m *Manager) getHandler(name string) (contract.JobHandler, bool) {
	m.handlersMu.RLock()
	defer m.handlersMu.RUnlock()

	// First check direct registration
	if handler, ok := m.handlers[name]; ok {
		return handler, true
	}

	// Then check scheduled jobs
	m.schedulesMu.RLock()
	defer m.schedulesMu.RUnlock()
	if sched, ok := m.schedules[name]; ok && sched.Handler != nil {
		return sched.Handler, true
	}

	return nil, false
}

// recordCompletion records job completion statistics
func (m *Manager) recordCompletion(queue string, success bool) {
	m.stats.mu.Lock()
	qs, ok := m.stats.queueStats[queue]
	if !ok {
		qs = &queueStatsInternal{}
		m.stats.queueStats[queue] = qs
	}
	m.stats.mu.Unlock()

	if success {
		qs.completed.Add(1)
		m.stats.completed.Add(1)
	} else {
		qs.failed.Add(1)
		m.stats.failed.Add(1)
	}
	m.stats.processed.Add(1)
}

// moveToDLQ moves a failed job to the dead letter queue
func (m *Manager) moveToDLQ(ctx context.Context, job *jobImpl) error {
	if !m.config.DLQEnabled {
		return nil
	}

	dlqKey := m.dlqKey(job.queue)

	// Store job data with DLQ metadata
	dlqData := map[string]any{
		"job_id":    job.id,
		"name":      job.name,
		"queue":     job.queue,
		"error":     job.lastError,
		"attempts":  job.attempts,
		"failed_at": time.Now().UnixMilli(),
	}

	dlqBytes, err := json.Marshal(dlqData)
	if err != nil {
		return err
	}

	// Add to DLQ with TTL
	pipe := m.redis.Pipeline()
	pipe.LPush(ctx, dlqKey, dlqBytes)
	if m.config.DLQMaxLen > 0 {
		pipe.LTrim(ctx, dlqKey, 0, int64(m.config.DLQMaxLen)-1)
	}
	pipe.Expire(ctx, dlqKey, m.config.DLQTTL)
	_, err = pipe.Exec(ctx)

	return err
}
