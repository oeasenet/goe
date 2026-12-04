package job

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

// logEntry is one line a recordingLogger received.
type logEntry struct {
	level string
	msg   string
	args  []any
}

// recordingLogger keeps the Info, Warn and Error lines it is given.
type recordingLogger struct {
	nopLogger

	mu      sync.Mutex
	entries []logEntry
}

func (l *recordingLogger) add(level, msg string, args []any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, logEntry{level: level, msg: msg, args: args})
}

func (l *recordingLogger) Info(msg string, args ...any)  { l.add("info", msg, args) }
func (l *recordingLogger) Warn(msg string, args ...any)  { l.add("warn", msg, args) }
func (l *recordingLogger) Error(msg string, args ...any) { l.add("error", msg, args) }

func (l *recordingLogger) With(...any) contract.Logger                 { return l }
func (l *recordingLogger) WithContext(context.Context) contract.Logger { return l }
func (l *recordingLogger) WithError(error) contract.Logger             { return l }

// at returns the lines logged at level.
func (l *recordingLogger) at(level string) []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []logEntry
	for _, e := range l.entries {
		if e.level == level {
			out = append(out, e)
		}
	}
	return out
}

// popCounter is a go-redis hook that counts the blocking pops a client is
// asked to run, whether or not they reach a server.
type popCounter struct {
	pops atomic.Int64
}

func (h *popCounter) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *popCounter) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "brpoplpush" {
			h.pops.Add(1)
		}
		return next(ctx, cmd)
	}
}

func (h *popCounter) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// TestWorker_RedisOutageIsLoggedAndBackedOff guards the workers against a
// Redis they cannot reach. Every error of the blocking pop was swallowed —
// connection refused and pool timeouts as much as the ordinary "nothing to
// do" — and the loop went straight into the next attempt: no log line, no
// pause. An outage showed up as a process spinning on reconnects and saying
// nothing.
func TestWorker_RedisOutageIsLoggedAndBackedOff(t *testing.T) {
	logger := &recordingLogger{}
	m := newOfflineManager(logger)
	defer func() { _ = m.redis.Close() }()

	pops := &popCounter{}
	m.redis.AddHook(pops)

	w := newWorker(m, "emails", 0)
	// A pause far longer than the test: after its first failed attempt the
	// worker must be waiting, and must still stop at once when told to.
	w.popRetryInitial = time.Hour
	w.popRetryMax = time.Hour

	done := make(chan struct{})
	go func() {
		defer close(done)
		w.run(context.Background())
	}()

	// The failure is reported...
	deadline := time.Now().Add(10 * time.Second)
	for len(logger.at("error")) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	logged := logger.at("error")
	if assert.Len(t, logged, 1, "the worker should report that it cannot take jobs, once") {
		assert.Contains(t, logged[0].args, "emails", "the line should name the queue")
		carriesCause := false
		for _, arg := range logged[0].args {
			if err, ok := arg.(error); ok && errors.Is(err, errRedisOffline) {
				carriesCause = true
			}
		}
		assert.True(t, carriesCause, "the line should carry the cause, got %v", logged[0].args)
	}

	// ...and the worker is not hammering Redis: it made its one attempt and
	// is now waiting out the pause.
	assert.Equal(t, int64(1), pops.pops.Load(), "attempts to take a job so far")

	// A stop ends the pause promptly.
	close(m.stopCh)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not stop while it was backing off")
	}

	assert.Equal(t, int64(1), pops.pops.Load(), "no further attempt after the stop")
	assert.Len(t, logger.at("error"), 1, "a stop is not a second failure")
}

// TestWorker_PopFailureBackoff checks the pause between attempts: it doubles
// from the initial value up to the cap, and starts over after a success.
func TestWorker_PopFailureBackoff(t *testing.T) {
	m := newOfflineManager(&nopLogger{})
	defer func() { _ = m.redis.Close() }()

	w := newWorker(m, "default", 0)
	require.Equal(t, popRetryInitialDelay, w.popRetryInitial)
	require.Equal(t, popRetryMaxDelay, w.popRetryMax)
	w.popRetryInitial = 500 * time.Millisecond
	w.popRetryMax = 15 * time.Second

	want := []time.Duration{
		500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second,
		8 * time.Second, 15 * time.Second, 15 * time.Second,
	}
	for i, d := range want {
		assert.Equal(t, d, w.popFailed(errRedisOffline), "pause after failure %d", i+1)
	}

	// Far more failures than it takes to overflow a doubling duration.
	for range 200 {
		assert.Equal(t, 15*time.Second, w.popFailed(errRedisOffline))
	}

	w.popSucceeded()
	assert.Equal(t, 500*time.Millisecond, w.popFailed(errRedisOffline), "the pause starts over after a success")
}

// TestWorker_OutageIsLoggedOncePerManager: an outage hits every worker of a
// process at the same moment. It is one event and is reported as one: an
// error when the first worker fails, a line when the last one is back.
func TestWorker_OutageIsLoggedOncePerManager(t *testing.T) {
	logger := &recordingLogger{}
	m := newOfflineManager(logger)
	defer func() { _ = m.redis.Close() }()

	a, b := newWorker(m, "default", 0), newWorker(m, "emails", 0)

	// Both workers fail, repeatedly.
	for range 3 {
		a.popFailed(errRedisOffline)
		b.popFailed(errRedisOffline)
	}
	require.Len(t, logger.at("error"), 1, "one outage, one error line")
	assert.Empty(t, logger.at("info"))

	// One worker is back; the other is still failing.
	a.popSucceeded()
	a.popSucceeded()
	assert.Empty(t, logger.at("info"), "not recovered while a worker still fails")

	b.popSucceeded()
	assert.Len(t, logger.at("info"), 1, "recovered once every worker is back")

	// A success with no failure before it says nothing.
	a.popSucceeded()
	b.popSucceeded()
	assert.Len(t, logger.at("info"), 1)

	// The next outage is reported again.
	b.popFailed(errRedisOffline)
	assert.Len(t, logger.at("error"), 2)

	// A worker that stops while failing takes its share of the outage with
	// it, without claiming a recovery.
	b.popAbandoned()
	assert.Len(t, logger.at("info"), 1)
	a.popFailed(errRedisOffline)
	assert.Len(t, logger.at("error"), 3, "a later outage is a new one")
}

// TestWorker_QueueTimeoutIsNotAFailure: redis.Nil is the blocking pop's
// ordinary answer when the queue stayed empty. It is neither logged nor
// followed by a pause.
func TestWorker_QueueTimeoutIsNotAFailure(t *testing.T) {
	assert.False(t, isPopFailure(redis.Nil))
	assert.False(t, isPopFailure(nil))

	assert.True(t, isPopFailure(errRedisOffline))
	assert.True(t, isPopFailure(&net.OpError{Op: "dial", Err: errors.New("connection refused")}))
	assert.True(t, isPopFailure(context.DeadlineExceeded))
}
