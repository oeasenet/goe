package job

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
	"go.oease.dev/goe/v2/contract"
)

// Leases are how a job survives the death of the worker running it.
//
// A worker that takes a job from a queue moves its id to the queue's
// processing list. Next to that list, the sorted set inflight:<queue> holds a
// lease for every id in it: the member is the job id and the score the
// moment the lease expires, in milliseconds of Redis server time, so the
// clocks of the instances never matter. The process running the job renews
// its lease on every heartbeat (Config.HeartbeatInterval); a lease lasts
// leaseIntervals heartbeats. A reaper on every instance looks at the
// processing lists of the queues it serves, and puts every job whose lease
// has expired back at the front of its queue, where the next free worker
// takes it. A job therefore runs again when its process was killed, lost
// Redis for a whole lease, or did not finish within its shutdown deadline.
//
// The score also identifies the holder. A worker that took a job remembers
// the score it last wrote; when it finishes it removes the job only if the
// lease still has that score. A worker whose job was taken back meanwhile
// finds another score, or none, and leaves the job to its new holder.

// leaseIntervals is how many heartbeats a lease lasts. Three tolerate a
// missed heartbeat or two, from a pause or a slow Redis, before a job
// counts as abandoned.
const leaseIntervals = 3

// ErrWorkerStopped is the error recorded for a job whose worker stopped while
// running it, and whose last allowed attempt that was.
var ErrWorkerStopped = errors.New("the worker running the job stopped before it finished")

// takeLeaseScript gives the worker that has just moved a job to the
// processing list a lease on it. It refuses, returning -1, when the id is no
// longer in the list: the job was taken back already and belongs to whoever
// runs it next.
//
// KEYS[1] = processing list, KEYS[2] = lease set
// ARGV[1] = job id, ARGV[2] = lease length in milliseconds
//
// Returns the expiry of the lease, or -1.
var takeLeaseScript = redis.NewScript(`
if not redis.call('LPOS', KEYS[1], ARGV[1]) then
    return -1
end
local t = redis.call('TIME')
local expiry = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000) + tonumber(ARGV[2])
redis.call('ZADD', KEYS[2], expiry, ARGV[1])
return expiry
`)

// renewLeasesScript renews the leases of one queue that still have the score
// their holder last wrote. A lease that has another score, or none, was taken
// back, and is not recreated.
//
// KEYS[1] = lease set
// ARGV[1] = lease length in milliseconds, then pairs of job id and score
//
// Returns, for each pair, the new expiry, or -1 for a lease that is lost.
var renewLeasesScript = redis.NewScript(`
local t = redis.call('TIME')
local expiry = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000) + tonumber(ARGV[1])
local renewed = {}
for i = 2, #ARGV, 2 do
    local score = redis.call('ZSCORE', KEYS[1], ARGV[i])
    if score and tonumber(score) == tonumber(ARGV[i + 1]) then
        redis.call('ZADD', KEYS[1], expiry, ARGV[i])
        renewed[#renewed + 1] = expiry
    else
        renewed[#renewed + 1] = -1
    end
end
return renewed
`)

// finishLeaseScript removes a finished job from the processing list and its
// lease from the lease set, together and only while the lease still has the
// holder's score. Removing the two in separate steps would let the reaper,
// in between, find the id without a lease and give it one nobody removes.
//
// KEYS[1] = processing list, KEYS[2] = lease set
// ARGV[1] = job id, ARGV[2] = the holder's score
//
// Returns 1 if the job was removed, 0 if the lease is no longer the holder's.
var finishLeaseScript = redis.NewScript(`
local score = redis.call('ZSCORE', KEYS[2], ARGV[1])
if not score or tonumber(score) ~= tonumber(ARGV[2]) then
    return 0
end
redis.call('LREM', KEYS[1], 1, ARGV[1])
redis.call('ZREM', KEYS[2], ARGV[1])
return 1
`)

// reapScript takes back the jobs of one queue whose lease has expired.
//
// An id in the processing list without a lease gets one. That covers a
// worker that died between taking the job and taking its lease, and the
// processing entries of GOE versions that had no leases; a live worker that
// is about to take its own lease simply overwrites it. An id whose lease has
// expired is moved from the processing list back to the end of the queue the
// workers pop from, and its lease removed, in this one step, so a reaper that
// dies midway loses no job.
//
// KEYS[1] = processing list, KEYS[2] = lease set, KEYS[3] = queue
// ARGV[1] = lease length in milliseconds
//
// Returns the ids that were taken back.
var reapScript = redis.NewScript(`
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local recovered = {}
local seen = {}
for _, id in ipairs(redis.call('LRANGE', KEYS[1], 0, -1)) do
    if not seen[id] then
        seen[id] = true
        local score = redis.call('ZSCORE', KEYS[2], id)
        if not score then
            redis.call('ZADD', KEYS[2], now + tonumber(ARGV[1]), id)
        elseif tonumber(score) < now then
            redis.call('LREM', KEYS[1], 0, id)
            redis.call('ZREM', KEYS[2], id)
            redis.call('RPUSH', KEYS[3], id)
            recovered[#recovered + 1] = id
        end
    end
end
return recovered
`)

// lease is this process's record of the lease on a job it runs.
type lease struct {
	queue string
	// score is the expiry this process last wrote for the lease.
	score int64
	// lost is set when a renewal found the lease taken back.
	lost bool
}

// inflightKey returns the key of a queue's lease set.
func (m *Manager) inflightKey(queue string) string {
	return m.config.KeyPrefix + "inflight:" + queue
}

// leaseLength returns how long a lease lasts without being renewed.
func (m *Manager) leaseLength() time.Duration {
	return leaseIntervals * m.config.HeartbeatInterval
}

// takeLease gives this process the lease on a job a worker has just moved to
// the queue's processing list. It reports false when the job was taken back
// before the lease could be written; the job is then someone else's to run.
func (m *Manager) takeLease(ctx context.Context, queue, jobID string) (bool, error) {
	expiry, err := takeLeaseScript.Run(ctx, m.redis,
		[]string{m.processingKey(queue), m.inflightKey(queue)},
		jobID, m.leaseLength().Milliseconds(),
	).Int64()
	if err != nil {
		return false, err
	}
	if expiry < 0 {
		return false, nil
	}

	m.leaseMu.Lock()
	m.leases[jobID] = &lease{queue: queue, score: expiry}
	m.leaseMu.Unlock()
	return true, nil
}

// holdsLease reports whether this process still holds the lease on a job it
// runs. When Redis cannot be asked it answers true: the outcome is then
// written as if the lease were held, which is what happened before leases
// existed, rather than thrown away.
func (m *Manager) holdsLease(ctx context.Context, jobID string) bool {
	m.leaseMu.Lock()
	defer m.leaseMu.Unlock()

	l, ok := m.leases[jobID]
	if !ok || l.lost {
		return false
	}
	score, err := m.redis.ZScore(ctx, m.inflightKey(l.queue), jobID).Result()
	switch {
	case errors.Is(err, redis.Nil):
		return false
	case err != nil:
		return true
	}
	return int64(score) == l.score
}

// finishLease ends this process's hold on a job: the job leaves the
// processing list and its lease the lease set, if the lease is still this
// process's. It reports whether it was.
func (m *Manager) finishLease(ctx context.Context, jobID string) bool {
	m.leaseMu.Lock()
	defer m.leaseMu.Unlock()

	l, ok := m.leases[jobID]
	if !ok {
		return false
	}
	delete(m.leases, jobID)
	if l.lost {
		return false
	}

	removed, err := finishLeaseScript.Run(ctx, m.redis,
		[]string{m.processingKey(l.queue), m.inflightKey(l.queue)},
		jobID, l.score,
	).Int()
	if err != nil {
		// The job stays in the processing list with its lease, which runs
		// out; the reaper then puts it back on the queue, and the worker
		// that takes it finds it finished and only clears it away.
		m.logger.Warn("Failed to release a finished job; it is cleared once its lease expires",
			"job_id", jobID, "queue", l.queue, "error", err)
		return false
	}
	return removed == 1
}

// runHeartbeat renews the leases of the jobs this process runs every
// heartbeat interval, until stop is closed.
func (m *Manager) runHeartbeat(stop <-chan struct{}) {
	ticker := time.NewTicker(m.config.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			m.renewLeases()
		}
	}
}

// renewLeases renews, in one round trip, every lease this process holds.
//
// It holds leaseMu for that round trip, so that the scores a worker compares
// against are never older than what Redis holds.
func (m *Manager) renewLeases() {
	m.leaseMu.Lock()
	defer m.leaseMu.Unlock()

	byQueue := make(map[string][]string)
	for id, l := range m.leases {
		if !l.lost {
			byQueue[l.queue] = append(byQueue[l.queue], id)
		}
	}
	if len(byQueue) == 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), m.config.HeartbeatInterval)
	defer cancel()

	cmds := make(map[string]*redis.Cmd, len(byQueue))
	_, err := m.redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for queue, ids := range byQueue {
			args := make([]any, 0, 1+2*len(ids))
			args = append(args, m.leaseLength().Milliseconds())
			for _, id := range ids {
				args = append(args, id, strconv.FormatInt(m.leases[id].score, 10))
			}
			// Eval, not Run: Run falls back from EVALSHA to EVAL when Redis
			// does not know the script yet, which it cannot do inside a
			// pipeline, and the whole renewal would fail on a cold cache.
			cmds[queue] = renewLeasesScript.Eval(ctx, pipe, []string{m.inflightKey(queue)}, args...)
		}
		return nil
	})
	if err != nil {
		// The leases run on; a renewal that succeeds before they expire
		// keeps every job. Reported once per outage.
		if !m.renewFailing {
			m.renewFailing = true
			m.logger.Warn("Failed to renew the leases of running jobs; they are taken back if this lasts a lease",
				"jobs", len(m.leases), "lease", m.leaseLength(), "error", err)
		}
		return
	}
	if m.renewFailing {
		m.renewFailing = false
		m.logger.Info("Leases of running jobs renewed again")
	}

	for queue, ids := range byQueue {
		expiries, err := cmds[queue].Int64Slice()
		if err != nil || len(expiries) != len(ids) {
			continue
		}
		for i, id := range ids {
			l := m.leases[id]
			if expiries[i] < 0 {
				l.lost = true
				m.logger.Warn("Job was taken back as abandoned while it ran here; it may run twice",
					"job_id", id, "queue", queue)
				continue
			}
			l.score = expiries[i]
		}
	}
}

// runReaper takes back the jobs whose lease expired, every heartbeat
// interval, until the manager stops.
func (m *Manager) runReaper(ctx context.Context) {
	ticker := time.NewTicker(m.config.HeartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, queue := range m.queues() {
				m.reap(ctx, queue)
			}
		}
	}
}

// reap takes back the jobs of one queue whose lease expired and marks them
// pending again.
func (m *Manager) reap(ctx context.Context, queue string) {
	recovered, err := reapScript.Run(ctx, m.redis,
		[]string{m.processingKey(queue), m.inflightKey(queue), m.queueKey(queue)},
		m.leaseLength().Milliseconds(),
	).StringSlice()
	if err != nil {
		// A Redis outage is reported by the workers; the next round retries.
		m.logger.Debug("Failed to check for abandoned jobs", "queue", queue, "error", err)
		return
	}
	if len(recovered) == 0 {
		return
	}

	for _, id := range recovered {
		m.markRecovered(ctx, id)
	}
	m.logger.Warn("Recovered jobs whose worker stopped while running them; they run again",
		"queue", queue, "count", len(recovered), "job_ids", recovered)
}

// markRecovered records that a job taken back from a stopped worker is
// pending again, provided its record still says it is running: a worker may
// already have taken it from the queue again.
func (m *Manager) markRecovered(ctx context.Context, jobID string) {
	key := m.jobKey(jobID)

	read, err := m.redis.Get(ctx, key).Bytes()
	if err != nil {
		return
	}
	data, err := unmarshalJobData(read)
	if err != nil || data.Status != contract.JobStatusRunning {
		return
	}

	data.Status = contract.JobStatusPending
	data.LastError = ErrWorkerStopped.Error()
	updated, err := data.marshal()
	if err != nil {
		return
	}
	if _, err := m.replaceIfUnchanged(ctx, key, read, updated); err != nil {
		m.logger.Warn("Failed to mark recovered job as pending", "job_id", jobID, "error", err)
	}
}

// releaseUniqueKey releases a job's uniqueness key, but only while it still
// holds this job's reservation: once UniqueFor has run out another job of the
// same key may hold it, and that one keeps it.
func (m *Manager) releaseUniqueKey(ctx context.Context, job *jobImpl) {
	if job.uniqueKey == "" {
		return
	}
	key := m.uniqueKey(job.queue, job.uniqueKey)
	if err := deleteIfEqualScript.Run(ctx, m.redis, []string{key}, job.id).Err(); err != nil {
		m.logger.Warn("Failed to release uniqueness key", "job_id", job.id, "unique_key", job.uniqueKey, "error", err)
	}
}
