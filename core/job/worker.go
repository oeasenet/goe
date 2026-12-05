package job

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"time"

	"github.com/redis/go-redis/v9"
	"go.oease.dev/goe/v2/contract"
)

// How long a worker waits before it tries to take a job again after the
// attempt failed: the pause doubles from the initial value with every further
// failure, up to the maximum, and starts over once an attempt succeeds.
const (
	popRetryInitialDelay = 500 * time.Millisecond
	popRetryMaxDelay     = 15 * time.Second
)

// worker processes jobs from a specific queue
type worker struct {
	manager *Manager
	queue   string
	id      int
	running bool

	// popFailures counts the attempts to take a job that have failed in a
	// row. Only the worker's own goroutine touches it.
	popFailures int
	// popRetryInitial and popRetryMax bound the pause after a failed attempt.
	popRetryInitial time.Duration
	popRetryMax     time.Duration
}

// newWorker creates a new worker
func newWorker(manager *Manager, queue string, id int) *worker {
	return &worker{
		manager:         manager,
		queue:           queue,
		id:              id,
		popRetryInitial: popRetryInitialDelay,
		popRetryMax:     popRetryMaxDelay,
	}
}

// run starts the worker loop
func (w *worker) run(ctx context.Context) {
	w.running = true
	w.manager.logger.Debug("Worker started", "queue", w.queue, "worker_id", w.id)
	defer w.popAbandoned()

	for {
		select {
		case <-w.manager.stopCh:
			w.running = false
			w.manager.logger.Debug("Worker stopped", "queue", w.queue, "worker_id", w.id)
			return
		case <-ctx.Done():
			w.running = false
			return
		default:
		}

		err := w.processNextJob(ctx)
		if err == nil {
			w.popSucceeded()
			continue
		}

		// A stop closes the Redis client under workers that are still
		// polling. That error is the shutdown, not an outage: leave it to
		// the select above.
		if w.stopping(ctx) {
			continue
		}

		// Redis could not be asked for a job. Say so, and wait before the
		// next attempt instead of spinning on a server that is not there.
		// The wait ends at once when the worker is stopped.
		pause := time.NewTimer(w.popFailed(err))
		select {
		case <-w.manager.stopCh:
		case <-ctx.Done():
		case <-pause.C:
		}
		pause.Stop()
	}
}

// stopping reports whether the worker has been told to stop.
func (w *worker) stopping(ctx context.Context) bool {
	select {
	case <-w.manager.stopCh:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// isPopFailure reports whether err, returned by the blocking pop, means that
// Redis could not be asked. redis.Nil does not: it is the ordinary answer
// when the queue stayed empty for the poll interval.
func isPopFailure(err error) bool {
	return err != nil && !errors.Is(err, redis.Nil)
}

// popFailed records a failed attempt to take a job and returns how long to
// wait before the next one.
//
// An outage hits every worker of the process at once and can last a long
// time, so it is logged on the change of state and not per attempt: one
// error when the first worker starts failing, one line when the last is back.
func (w *worker) popFailed(err error) time.Duration {
	w.popFailures++

	// The pause doubles with every failure in a row. The loop stops at the
	// cap, so the duration cannot overflow however long the outage lasts.
	delay := w.popRetryInitial
	for i := 1; i < w.popFailures && delay < w.popRetryMax; i++ {
		delay *= 2
	}
	delay = min(delay, w.popRetryMax)

	if w.popFailures == 1 && w.manager.popFailing.Add(1) == 1 {
		w.manager.logger.Error("Job workers cannot take jobs from Redis; retrying with backoff",
			"queue", w.queue,
			"worker_id", w.id,
			"error", err,
			"retry_in", delay,
			"max_retry_in", w.popRetryMax,
		)
	}

	return delay
}

// popSucceeded records that Redis answered the attempt to take a job, with a
// job or with an empty queue.
func (w *worker) popSucceeded() {
	if w.popFailures == 0 {
		return
	}
	w.popFailures = 0

	if w.manager.popFailing.Add(-1) == 0 {
		w.manager.logger.Info("Job workers can take jobs from Redis again",
			"queue", w.queue,
			"worker_id", w.id,
		)
	}
}

// popAbandoned is popSucceeded for a worker that stops while it is failing:
// it no longer counts towards the outage, and no recovery is claimed.
func (w *worker) popAbandoned() {
	if w.popFailures == 0 {
		return
	}
	w.popFailures = 0
	w.manager.popFailing.Add(-1)
}

// processNextJob attempts to process the next job from the queue. It returns
// an error only when Redis could not be asked for one; an empty queue and
// everything that happens to a job once it has been taken are not errors here.
func (w *worker) processNextJob(ctx context.Context) error {
	// Use BRPOPLPUSH for atomic dequeue
	queueKey := w.manager.queueKey(w.queue)
	processingKey := w.manager.processingKey(w.queue)

	// Block with timeout waiting for a job
	result, err := w.manager.redis.BRPopLPush(ctx, queueKey, processingKey, w.manager.config.PollInterval).Result()
	if err != nil {
		if isPopFailure(err) {
			return err
		}
		// The queue stayed empty for the poll interval.
		return nil
	}

	jobID := result

	// Lease the job before anything else (lease.go). Without a lease the job
	// is not run: it stays in the processing list, and the reaper puts it
	// back on the queue once the lease it grants there runs out.
	leased, err := w.manager.takeLease(ctx, w.queue, jobID)
	if err != nil {
		return err
	}
	if !leased {
		// Taken back already; whoever takes it from the queue runs it.
		return nil
	}

	// Get job data
	job, err := w.manager.getJobInternal(ctx, jobID)
	if err != nil {
		w.manager.logger.Error("Failed to get job", "job_id", jobID, "error", err)
		w.manager.finishLease(ctx, jobID)
		return nil
	}

	switch job.status {
	case contract.JobStatusCancelled:
		// A cancelled job is not run. Its id can still arrive here: Cancel
		// only removes it from the queue it believes the job is in, and the
		// job may have been moved, or taken off the queue, in the same moment.
		w.manager.logger.Debug("Skipping cancelled job", "job_id", jobID, "name", job.name)
		w.manager.finishLease(ctx, jobID)
		return nil
	case contract.JobStatusCompleted, contract.JobStatusFailed:
		// Finished already: its worker recorded the outcome and stopped
		// before it released the job, or ran it on after its lease was taken
		// back. It is not run again, only cleared away.
		w.manager.logger.Debug("Skipping finished job", "job_id", jobID, "name", job.name, "status", job.status)
		w.manager.releaseUniqueKey(ctx, job)
		w.manager.finishLease(ctx, jobID)
		return nil
	}

	w.processJob(ctx, job)
	w.manager.finishLease(ctx, jobID)
	return nil
}

// processJob executes a single job
func (w *worker) processJob(ctx context.Context, job *jobImpl) {
	// Count the attempt before anything can fail. A job this process has no
	// handler for is a failed attempt like any other: counted here, it goes
	// through the retry budget and ends in the failed state and the dead
	// letter queue. Counted after the lookup, it was retried forever.
	job.attempts++

	// A job whose worker stopped during its last allowed attempt arrives here
	// once more, taken back by the reaper. It is not run again: a job that
	// takes its worker down every time would otherwise do so for ever.
	if job.attempts > job.maxAttempts {
		w.handleFailure(ctx, job, ErrWorkerStopped)
		return
	}

	// Get handler
	handler, ok := w.manager.getHandler(job.name)
	if !ok {
		w.manager.logger.Error("No handler registered for job", "name", job.name, "job_id", job.id)
		w.handleFailure(ctx, job, ErrHandlerNotFound)
		return
	}

	// Update job status
	job.status = contract.JobStatusRunning
	job.startedAt = time.Now()
	_ = w.manager.saveJob(ctx, job)

	// Track active jobs
	w.manager.activeJobs.Add(1)
	defer w.manager.activeJobs.Add(-1)

	// Update queue stats
	w.manager.stats.mu.Lock()
	if qs, ok := w.manager.stats.queueStats[job.queue]; ok {
		qs.running.Add(1)
	}
	w.manager.stats.mu.Unlock()
	defer func() {
		w.manager.stats.mu.Lock()
		if qs, ok := w.manager.stats.queueStats[job.queue]; ok {
			qs.running.Add(-1)
		}
		w.manager.stats.mu.Unlock()
	}()

	// Create job context with timeout. It derives from the manager's jobs
	// context, which Stop cancels when the shutdown timeout runs out.
	jobCtx, cancel := context.WithTimeout(w.manager.jobsCtx, job.timeout)
	defer cancel()

	// Update job context
	job.ctx = jobCtx

	// Execute with panic recovery
	err := w.executeWithRecovery(jobCtx, handler, job)

	// A job taken back while it ran here belongs to whichever worker runs it
	// next, which records its own outcome. A success is still recorded, so
	// that a copy not yet started is found finished and skipped; nothing
	// else is written.
	if !w.manager.holdsLease(ctx, job.id) {
		w.manager.logger.Warn("Job finished after it was taken back as abandoned; another worker runs it",
			"job_id", job.id, "name", job.name, "error", err)
		if err == nil {
			job.status = contract.JobStatusCompleted
			job.completedAt = time.Now()
			job.lastError = ""
			_ = w.manager.saveJob(ctx, job)
		}
		return
	}

	if err != nil {
		w.handleFailure(ctx, job, err)
	} else {
		w.handleSuccess(ctx, job)
	}
}

// executeWithRecovery executes the handler with panic recovery
func (w *worker) executeWithRecovery(ctx context.Context, handler contract.JobHandler, job *jobImpl) (err error) {
	defer func() {
		if r := recover(); r != nil {
			stack := debug.Stack()
			err = fmt.Errorf("panic in job handler: %v\n%s", r, string(stack))
			w.manager.logger.Error("Panic in job handler",
				"job_id", job.id,
				"name", job.name,
				"panic", r,
				"stack", string(stack),
			)
		}
	}()

	return handler.Handle(ctx, job)
}

// handleSuccess handles successful job completion
func (w *worker) handleSuccess(ctx context.Context, job *jobImpl) {
	job.status = contract.JobStatusCompleted
	job.completedAt = time.Now()
	job.lastError = ""

	if err := w.manager.saveJob(ctx, job); err != nil {
		w.manager.logger.Error("Failed to save completed job", "job_id", job.id, "error", err)
	}

	// Record statistics
	w.manager.recordCompletion(job.queue, true)

	w.manager.releaseUniqueKey(ctx, job)

	w.manager.logger.Debug("Job completed successfully",
		"job_id", job.id,
		"name", job.name,
		"attempts", job.attempts,
		"duration", job.completedAt.Sub(job.startedAt),
	)
}

// handleFailure handles job failure with retry logic
func (w *worker) handleFailure(ctx context.Context, job *jobImpl, err error) {
	job.lastError = err.Error()

	w.manager.logger.Warn("Job failed",
		"job_id", job.id,
		"name", job.name,
		"attempt", job.attempts,
		"max_attempts", job.maxAttempts,
		"error", err,
	)

	// Check if we should retry
	if job.attempts < job.maxAttempts {
		// Calculate backoff
		backoff := w.calculateBackoff(job.attempts)

		// Schedule for retry
		job.status = contract.JobStatusScheduled
		job.scheduledAt = time.Now().Add(backoff)

		if err := w.manager.saveJob(ctx, job); err != nil {
			w.manager.logger.Error("Failed to save job for retry", "job_id", job.id, "error", err)
			return
		}

		// Add to scheduled queue
		scheduledKey := w.manager.scheduledKey(job.queue)
		w.manager.redis.ZAdd(ctx, scheduledKey, struct {
			Score  float64
			Member any
		}{
			Score:  float64(job.scheduledAt.UnixMilli()),
			Member: job.id,
		})

		w.manager.stats.retried.Add(1)

		w.manager.logger.Debug("Job scheduled for retry",
			"job_id", job.id,
			"name", job.name,
			"attempt", job.attempts,
			"next_attempt_at", job.scheduledAt,
			"backoff", backoff,
		)
	} else {
		// Max retries exceeded - mark as failed
		job.status = contract.JobStatusFailed
		job.completedAt = time.Now()

		if err := w.manager.saveJob(ctx, job); err != nil {
			w.manager.logger.Error("Failed to save failed job", "job_id", job.id, "error", err)
		}

		// Move to DLQ
		if err := w.manager.moveToDLQ(ctx, job); err != nil {
			w.manager.logger.Error("Failed to move job to DLQ", "job_id", job.id, "error", err)
		}

		// Record statistics
		w.manager.recordCompletion(job.queue, false)

		w.manager.releaseUniqueKey(ctx, job)

		w.manager.logger.Error("Job failed after max retries",
			"job_id", job.id,
			"name", job.name,
			"attempts", job.attempts,
			"error", job.lastError,
		)
	}
}

// calculateBackoff calculates the backoff duration for a retry attempt
func (w *worker) calculateBackoff(attempt int) time.Duration {
	backoff := w.manager.config.RetryBackoff

	// Apply exponential backoff
	for i := 1; i < attempt; i++ {
		backoff = time.Duration(float64(backoff) * w.manager.config.RetryBackoffFactor)
	}

	// Cap at max backoff
	if backoff > w.manager.config.MaxRetryBackoff {
		backoff = w.manager.config.MaxRetryBackoff
	}

	return backoff
}
