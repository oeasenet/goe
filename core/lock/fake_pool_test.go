package lock

import (
	"context"
	"errors"
	"sync"
	"time"
)

// fakePool is an in-memory Pool for the tests that need a Redis instance to
// be down, slow or holding somebody else's lock — states a real server cannot
// be put in on demand. It implements SET NX and the two Lua scripts the mutex
// runs, with their exact return values, and like go-redis it refuses to run
// anything on a context that is already done.
//
// Keys do not expire on their own: a test that needs an expiry calls drop.
type fakePool struct {
	name string

	mu   sync.Mutex
	data map[string]string
	// down, when set, is returned by every operation: the instance is
	// unreachable.
	down error
	// evalErr, when set, fails the scripts only: the lock can be taken but
	// not released or extended.
	evalErr error
	// onSetNX runs after a successful SET NX, before it returns.
	onSetNX func()
}

func newFakePool(name string) *fakePool {
	return &fakePool{name: name, data: make(map[string]string)}
}

func newDownPool(name string) *fakePool {
	p := newFakePool(name)
	p.down = errors.New("dial tcp " + name + ": connect: connection refused")
	return p
}

// get reports the value stored for key.
func (p *fakePool) get(key string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.data[key]
	return v, ok
}

// put stores value for key unconditionally, as another lock holder would.
func (p *fakePool) put(key, value string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.data[key] = value
}

// drop removes key, as its expiry would.
func (p *fakePool) drop(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.data, key)
}

// setDown makes the pool unreachable (err != nil) or reachable again (nil).
func (p *fakePool) setDown(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = err
}

func (p *fakePool) SetNX(ctx context.Context, key, value string, _ time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	p.mu.Lock()
	if p.down != nil {
		defer p.mu.Unlock()
		return false, p.down
	}
	if _, held := p.data[key]; held {
		p.mu.Unlock()
		return false, nil
	}
	p.data[key] = value
	hook := p.onSetNX
	p.mu.Unlock()

	if hook != nil {
		hook()
	}
	// A reply that arrives after the caller's context ended is lost to the
	// caller, exactly as with a real connection: the key is set regardless.
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return true, nil
}

func (p *fakePool) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.down != nil {
		return nil, p.down
	}
	if p.evalErr != nil {
		return nil, p.evalErr
	}

	held := p.data[keys[0]] == args[0].(string)
	switch script {
	case deleteScript:
		if !held {
			return int64(0), nil
		}
		delete(p.data, keys[0])
		return int64(1), nil
	case extendScript:
		if !held {
			return int64(0), nil
		}
		return int64(1), nil
	}
	return nil, errors.New("fakePool: unknown script")
}

func (p *fakePool) EvalSha(context.Context, string, []string, ...any) (any, error) {
	return nil, errors.New("fakePool: EvalSha is not used by the mutex")
}

func (p *fakePool) ScriptLoad(context.Context, string) (string, error) {
	return "", errors.New("fakePool: ScriptLoad is not used by the mutex")
}

func (p *fakePool) Ping(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.down
}

func (p *fakePool) Close() error { return nil }

func (p *fakePool) Name() string { return p.name }
