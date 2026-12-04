//go:build integration

package migrate

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const testLockCollection = "_test_migrations_lock"

// cutDialer is the dialer of a client whose network the test can cut: while it
// is down every open connection is closed and no new one can be made, which is
// what a network partition or an unreachable primary looks like to the driver.
type cutDialer struct {
	mu    sync.Mutex
	down  bool
	conns []net.Conn
}

func (d *cutDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if d.isDown() {
		return nil, errors.New("cutDialer: network is down")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down {
		_ = conn.Close()
		return nil, errors.New("cutDialer: network is down")
	}
	d.conns = append(d.conns, conn)
	return conn, nil
}

func (d *cutDialer) isDown() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.down
}

func (d *cutDialer) cut() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = true
	for _, conn := range d.conns {
		_ = conn.Close()
	}
	d.conns = nil
}

func (d *cutDialer) restore() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = false
}

// cuttableDatabase returns the test database through a client of its own whose
// network the returned dialer cuts and restores. testDB stays reachable.
func cuttableDatabase(t *testing.T) (*mongo.Database, *cutDialer) {
	t.Helper()

	uri := os.Getenv("MONGO_URI")
	if uri == "" {
		uri = "mongodb://localhost:27017"
	}
	dialer := &cutDialer{}
	client, err := mongo.Connect(options.Client().
		ApplyURI(uri).
		SetDialer(dialer).
		SetServerSelectionTimeout(300 * time.Millisecond))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })

	return client.Database(testDB.Name()), dialer
}

// lockDocument reads the lock document through the healthy test client.
func lockDocument(t *testing.T) *MigrationLock {
	t.Helper()

	var doc MigrationLock
	err := testDB.Collection(testLockCollection).FindOne(context.Background(), bson.M{"_id": lockID}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil
	}
	require.NoError(t, err)
	return &doc
}

// cutNetworkForOneRefresh cuts the network long enough for at least one
// heartbeat refresh to fail, restores it and waits until the client works again.
func cutNetworkForOneRefresh(t *testing.T, db *mongo.Database, dialer *cutDialer) {
	t.Helper()

	dialer.cut()
	time.Sleep(time.Second)
	dialer.restore()
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		return db.Client().Ping(ctx, nil) == nil
	}, 15*time.Second, 100*time.Millisecond, "the client must reach MongoDB again")
}

// takeLockOver makes the lock document another holder's, as an instance does
// that found the lock expired and acquired it.
func takeLockOver(ctx context.Context, db *mongo.Database) error {
	now := time.Now()
	result, err := db.Collection(testLockCollection).UpdateOne(ctx,
		bson.M{"_id": lockID},
		bson.M{"$set": bson.M{
			"locked_by":  "another-instance",
			"locked_at":  now,
			"heartbeat":  now,
			"expires_at": now.Add(time.Minute),
		}},
	)
	if err != nil {
		return err
	}
	if result.MatchedCount != 1 {
		return errors.New("no lock document to take over")
	}
	return nil
}

// waitForCancel blocks until ctx is cancelled and reports whether that
// happened within the limit.
func waitForCancel(ctx context.Context, limit time.Duration) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(limit):
		return false
	}
}

func TestIntegration_LockSurvivesATransientRefreshFailure(t *testing.T) {
	setupMigrator(t)
	ctx := context.Background()
	db, dialer := cuttableDatabase(t)

	lock := NewMongoLock(db, testLockCollection, 30*time.Second, 100*time.Millisecond)
	require.NoError(t, lock.Acquire(ctx))
	t.Cleanup(func() { _ = lock.Release(context.Background()) })

	cutNetworkForOneRefresh(t, db, dialer)
	restored := time.Now()

	// The heartbeat must still be running: it refreshes the document again.
	require.Eventually(t, func() bool {
		doc := lockDocument(t)
		return doc != nil && doc.Heartbeat.After(restored)
	}, 10*time.Second, 50*time.Millisecond, "the heartbeat must keep refreshing the lock after a failed refresh")
	assert.True(t, lock.IsHeld(), "a failed refresh alone does not mean the lock is lost")
}

func TestIntegration_ReleaseDeletesTheLockAfterAFailedRefresh(t *testing.T) {
	setupMigrator(t)
	ctx := context.Background()
	db, dialer := cuttableDatabase(t)

	lock := NewMongoLock(db, testLockCollection, 30*time.Second, 100*time.Millisecond)
	require.NoError(t, lock.Acquire(ctx))

	cutNetworkForOneRefresh(t, db, dialer)

	require.NoError(t, lock.Release(ctx))
	assert.Nil(t, lockDocument(t), "Release must delete the lock document, or every instance waits for it to expire")
}

func TestIntegration_LockIsLostOnceItExpiredWithoutARefresh(t *testing.T) {
	setupMigrator(t)
	ctx := context.Background()
	db, dialer := cuttableDatabase(t)

	const timeout = 2 * time.Second
	lock := NewMongoLock(db, testLockCollection, timeout, 100*time.Millisecond)
	before := time.Now()
	require.NoError(t, lock.Acquire(ctx))

	dialer.cut()
	t.Cleanup(func() {
		dialer.restore()
		_ = lock.Release(context.Background())
	})

	select {
	case <-lock.lostSignal():
	case <-time.After(15 * time.Second):
		t.Fatal("a lock that expired without a refresh must be reported lost")
	}
	assert.False(t, lock.IsHeld())
	assert.GreaterOrEqual(t, time.Since(before), timeout, "failed refreshes before the expiry are retried, not taken for a loss")
}

func TestIntegration_ReleaseLeavesALaterHoldersLock(t *testing.T) {
	setupMigrator(t)
	ctx := context.Background()

	// No heartbeat within the test: the first holder's lock simply expires.
	first := NewMongoLock(testDB, testLockCollection, 200*time.Millisecond, time.Hour)
	require.NoError(t, first.Acquire(ctx))
	time.Sleep(300 * time.Millisecond)

	// A second holder on the same host takes the expired lock.
	second := NewMongoLock(testDB, testLockCollection, 30*time.Second, time.Hour)
	require.NoError(t, second.Acquire(ctx))
	t.Cleanup(func() { _ = second.Release(context.Background()) })

	err := first.Release(ctx)
	require.ErrorIs(t, err, ErrLockLost)
	require.NotNil(t, lockDocument(t), "releasing a lost lock must not delete the lock of the instance that holds it now")
	require.NoError(t, second.Release(ctx))
}

func TestIntegration_UpStopsWhenTheLockIsLost(t *testing.T) {
	Clear()
	migratorCleanDatabase(t)
	ctx := context.Background()

	cfg := DefaultConfig()
	cfg.Collection = "_test_migrations"
	cfg.LockHeartbeat = 50 * time.Millisecond
	migrator := NewMigrator(testDB, WithConfig(cfg))

	var cancelled, secondRan bool
	require.NoError(t, Register(
		New(1, "first").Up(func(ctx context.Context, db *mongo.Database) error {
			if err := takeLockOver(ctx, db); err != nil {
				return err
			}
			cancelled = waitForCancel(ctx, 3*time.Second)
			return nil
		}),
		New(2, "second").Up(func(context.Context, *mongo.Database) error {
			secondRan = true
			return nil
		}),
	))
	require.NoError(t, migrator.Init(ctx))

	_, err := migrator.Up(ctx)

	require.ErrorIs(t, err, ErrLockLost)
	assert.True(t, cancelled, "the running migration's context must be cancelled when the lock is lost")
	assert.False(t, secondRan, "no further migration may start without the lock")
}

func TestIntegration_DownStopsWhenTheLockIsLost(t *testing.T) {
	for name, rollBack := range map[string]func(*Migrator, context.Context) (*MigrationResult, error){
		"Down":   func(m *Migrator, ctx context.Context) (*MigrationResult, error) { return m.Down(ctx, 2) },
		"DownTo": func(m *Migrator, ctx context.Context) (*MigrationResult, error) { return m.DownTo(ctx, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			Clear()
			migratorCleanDatabase(t)
			ctx := context.Background()

			cfg := DefaultConfig()
			cfg.Collection = "_test_migrations"
			cfg.LockHeartbeat = 50 * time.Millisecond
			migrator := NewMigrator(testDB, WithConfig(cfg))

			var cancelled, firstDownRan bool
			require.NoError(t, Register(
				New(1, "first").Up(NoOp()).Down(func(context.Context, *mongo.Database) error {
					firstDownRan = true
					return nil
				}),
				New(2, "second").Up(NoOp()).Down(func(ctx context.Context, db *mongo.Database) error {
					if err := takeLockOver(ctx, db); err != nil {
						return err
					}
					cancelled = waitForCancel(ctx, 3*time.Second)
					return nil
				}),
			))
			require.NoError(t, migrator.Init(ctx))
			_, err := migrator.Up(ctx)
			require.NoError(t, err)

			_, err = rollBack(migrator, ctx)

			require.ErrorIs(t, err, ErrLockLost)
			assert.True(t, cancelled, "the running rollback's context must be cancelled when the lock is lost")
			assert.False(t, firstDownRan, "no further rollback may start without the lock")
		})
	}
}

// migratorCleanDatabase drops every collection of the test database.
func migratorCleanDatabase(t *testing.T) {
	t.Helper()

	ctx := context.Background()
	collections, err := testDB.ListCollectionNames(ctx, bson.M{})
	require.NoError(t, err)
	for _, coll := range collections {
		require.NoError(t, testDB.Collection(coll).Drop(ctx))
	}
}
