package migrate

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	// lockID is the fixed document ID for the migration lock
	lockID = "_lock"

	// refreshTimeout bounds one heartbeat refresh.
	refreshTimeout = 5 * time.Second

	// refreshRetryInterval is the longest wait before a failed refresh is
	// tried again.
	refreshRetryInterval = 5 * time.Second
)

// MigrationLock represents the lock document in MongoDB
type MigrationLock struct {
	ID        string    `bson:"_id"`
	LockedBy  string    `bson:"locked_by"`
	LockedAt  time.Time `bson:"locked_at"`
	ExpiresAt time.Time `bson:"expires_at"`
	Heartbeat time.Time `bson:"heartbeat"`
}

// Lock defines the interface for distributed locking
type Lock interface {
	// Acquire attempts to acquire the migration lock
	Acquire(ctx context.Context) error

	// Release releases the migration lock
	Release(ctx context.Context) error

	// Refresh refreshes the lock's heartbeat
	Refresh(ctx context.Context) error

	// IsHeld returns true if the lock is currently held by this instance
	IsHeld() bool
}

// MongoLock implements distributed locking using MongoDB
type MongoLock struct {
	db         *mongo.Database
	collection string
	lockID     string
	hostname   string
	timeout    time.Duration
	heartbeat  time.Duration

	mu   sync.Mutex
	held bool           // acquired and not known to be lost
	cur  *tenure        // set by a successful Acquire until Release deleted the document
	wg   sync.WaitGroup // Track heartbeat goroutine
}

// tenure is one acquisition of the lock by this instance. MongoLock.mu guards
// its fields; the channels are only ever closed under it.
type tenure struct {
	// lockedAt is the locked_at value of the document this instance inserted.
	// The hostname alone does not identify a holder: together they tell this
	// tenure's document from the one a later holder on the same host inserted.
	lockedAt time.Time

	// expiresAt is the expiry written by the last successful acquire or refresh.
	expiresAt time.Time

	stop    chan struct{} // closed by Release: the heartbeat stops
	stopped bool
	lost    chan struct{} // closed when the lock is found to be lost
	isLost  bool
}

// NewMongoLock creates a new MongoDB-backed distributed lock
func NewMongoLock(db *mongo.Database, collection string, timeout, heartbeat time.Duration) *MongoLock {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = fmt.Sprintf("unknown-%d", os.Getpid())
	}

	return &MongoLock{
		db:         db,
		collection: collection,
		lockID:     lockID,
		hostname:   hostname,
		timeout:    timeout,
		heartbeat:  heartbeat,
	}
}

// coll returns the collection for lock documents
func (l *MongoLock) coll() *mongo.Collection {
	return l.db.Collection(l.collection)
}

// ownerFilter matches the lock document of the given tenure and no other.
func (l *MongoLock) ownerFilter(t *tenure) bson.M {
	return bson.M{
		"_id":       l.lockID,
		"locked_by": l.hostname,
		"locked_at": t.lockedAt,
	}
}

// Acquire attempts to acquire the migration lock
func (l *MongoLock) Acquire(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.held {
		return nil // Already held
	}

	// MongoDB stores dates in milliseconds, and locked_at is matched exactly
	// when the document is refreshed and deleted.
	now := time.Now().UTC().Truncate(time.Millisecond)
	expiresAt := now.Add(l.timeout)

	// First, try to clean up any expired locks
	_, _ = l.coll().DeleteOne(ctx, bson.M{
		"_id":        l.lockID,
		"expires_at": bson.M{"$lt": now},
	})

	// Now try to insert new lock
	lock := MigrationLock{
		ID:        l.lockID,
		LockedBy:  l.hostname,
		LockedAt:  now,
		ExpiresAt: expiresAt,
		Heartbeat: now,
	}

	_, err := l.coll().InsertOne(ctx, lock)
	if err != nil {
		// Check if lock is held by someone else
		if mongo.IsDuplicateKeyError(err) {
			// Lock exists, check who holds it
			var existingLock MigrationLock
			findErr := l.coll().FindOne(ctx, bson.M{"_id": l.lockID}).Decode(&existingLock)
			if findErr == nil {
				return NewLockError("acquire", existingLock.LockedBy, ErrLockAcquisitionFailed)
			}
			return NewLockError("acquire", "", ErrLockAcquisitionFailed)
		}
		return NewLockError("acquire", "", err)
	}

	t := &tenure{
		lockedAt:  now,
		expiresAt: expiresAt,
		stop:      make(chan struct{}),
		lost:      make(chan struct{}),
	}
	l.held = true
	l.cur = t

	// Start heartbeat goroutine with WaitGroup tracking
	l.wg.Go(func() { l.runHeartbeat(t) }) //nolint:contextcheck // the heartbeat is stopped through the tenure, independent of caller context

	return nil
}

// Release releases the migration lock.
//
// It deletes this holder's lock document whenever the lock was acquired and
// not released yet, also when the lock has been marked lost in the meantime:
// a document left behind blocks every instance until it expires. A document
// that belongs to another holder by now is left alone and ErrLockLost is
// returned. After a delete that failed, Release can be called again.
func (l *MongoLock) Release(ctx context.Context) error {
	l.mu.Lock()

	t := l.cur
	if t == nil {
		l.mu.Unlock()
		return nil
	}

	// Stop heartbeat
	if !t.stopped {
		t.stopped = true
		close(t.stop)
	}

	// Mark as not held before unlocking
	l.held = false
	l.mu.Unlock()

	// Wait for heartbeat goroutine to finish (with timeout)
	done := make(chan struct{})
	go func() {
		l.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		// Goroutine finished
	case <-time.After(2 * time.Second):
		// Timeout waiting for goroutine
	}

	// Only delete if we own the lock
	result, err := l.coll().DeleteOne(ctx, l.ownerFilter(t))
	if err != nil {
		return NewLockError("release", "", err)
	}

	l.mu.Lock()
	if l.cur == t {
		l.cur = nil
	}
	l.mu.Unlock()

	if result.DeletedCount == 0 {
		// Lock was stolen or already released
		return NewLockError("release", "", ErrLockLost)
	}

	return nil
}

// Refresh refreshes the lock's heartbeat and expiration
func (l *MongoLock) Refresh(ctx context.Context) error {
	l.mu.Lock()
	held := l.held
	t := l.cur
	l.mu.Unlock()

	if !held || t == nil {
		return ErrLockLost
	}

	matched, err := l.refresh(ctx, t)
	if err != nil {
		return NewLockError("refresh", "", err)
	}

	if !matched {
		l.markLost(t)
		return NewLockError("refresh", "", ErrLockLost)
	}

	return nil
}

// refresh extends the expiry of the tenure's lock document. matched is false
// when the document is gone or belongs to another holder, which means the lock
// is lost. An error says nothing about the lock, only that this refresh did
// not happen.
func (l *MongoLock) refresh(ctx context.Context, t *tenure) (matched bool, err error) {
	now := time.Now()
	expiresAt := now.Add(l.timeout)

	result, err := l.coll().UpdateOne(ctx,
		l.ownerFilter(t),
		bson.M{
			"$set": bson.M{
				"heartbeat":  now,
				"expires_at": expiresAt,
			},
		},
	)
	if err != nil {
		return false, err
	}

	if result.MatchedCount == 0 {
		return false, nil
	}

	l.mu.Lock()
	t.expiresAt = expiresAt
	l.mu.Unlock()

	return true, nil
}

// markLost records that the tenure's lock is lost and signals it.
func (l *MongoLock) markLost(t *tenure) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.cur == t {
		l.held = false
	}
	if !t.isLost {
		t.isLost = true
		close(t.lost)
	}
}

// lostSignal returns a channel that is closed when the lock acquired last is
// found to be lost: its document is gone or another holder's, or it could not
// be refreshed before it expired. Without an acquired lock it returns nil,
// which never signals.
func (l *MongoLock) lostSignal() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.cur == nil {
		return nil
	}
	return l.cur.lost
}

// IsHeld returns true if the lock is currently held by this instance
func (l *MongoLock) IsHeld() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held
}

// runHeartbeat refreshes the tenure's lock document until Release stops it or
// the lock is lost.
//
// Only a refresh that matched no document means the lock is lost. A refresh
// that failed (a timeout, a network error, an election) is tried again, no
// later than the next regular beat, for as long as the document has not
// expired. Once the expiry has passed without a successful refresh another
// instance may hold the lock, and it counts as lost.
//
// This does NOT take a context - the tenure's stop channel ends it.
func (l *MongoLock) runHeartbeat(t *tenure) {
	timer := time.NewTimer(l.heartbeat)
	defer timer.Stop()

	for {
		select {
		case <-t.stop:
			return
		case <-timer.C:
		}

		// Use a background context with timeout for heartbeat
		// This ensures heartbeat doesn't depend on caller's context
		refreshCtx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
		matched, err := l.refresh(refreshCtx, t)
		cancel()

		select {
		case <-t.stop:
			// Released meanwhile: a refresh that found nothing is no loss.
			return
		default:
		}

		next := l.heartbeat
		switch {
		case err != nil:
			l.mu.Lock()
			remaining := time.Until(t.expiresAt)
			l.mu.Unlock()

			if remaining <= 0 {
				l.markLost(t)
				return
			}
			next = min(l.heartbeat, refreshRetryInterval, remaining)
		case !matched:
			l.markLost(t)
			return
		}

		timer.Reset(next)
	}
}

// GetLockInfo returns information about the current lock holder
func (l *MongoLock) GetLockInfo(ctx context.Context) (*MigrationLock, error) {
	var lock MigrationLock
	err := l.coll().FindOne(ctx, bson.M{"_id": l.lockID}).Decode(&lock)
	if err != nil {
		if err == mongo.ErrNoDocuments {
			return nil, nil
		}
		return nil, err
	}
	return &lock, nil
}

// ForceClear forcefully clears the lock (for emergency situations)
// This should only be used for manual intervention
func (l *MongoLock) ForceClear(ctx context.Context) error {
	l.mu.Lock()
	t := l.cur
	l.held = false
	l.mu.Unlock()

	if t != nil {
		l.markLost(t)
	}

	_, err := l.coll().DeleteOne(ctx, bson.M{"_id": l.lockID})
	return err
}

// Init ensures the lock collection has the necessary indexes
func (l *MongoLock) Init(ctx context.Context) error {
	// Create TTL index on expires_at for automatic cleanup of very old locks
	indexModel := mongo.IndexModel{
		Keys:    bson.D{{Key: "expires_at", Value: 1}},
		Options: options.Index().SetExpireAfterSeconds(0),
	}

	_, err := l.coll().Indexes().CreateOne(ctx, indexModel)
	if err != nil {
		// Index might already exist, that's fine
		return nil
	}

	return nil
}

// String returns a string representation of the lock
func (l *MongoLock) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprintf("MongoLock{collection=%s, hostname=%s, held=%v}", l.collection, l.hostname, l.held)
}
