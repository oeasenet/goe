//go:build integration

package migrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.oease.dev/goe/v2/contract"
)

// newTestMigrator is setupMigrator with a say in the configuration and the
// migrator options: it clears the registry and the test database and returns
// an initialized migrator.
func newTestMigrator(t *testing.T, configure func(*Config), opts ...MigratorOption) *Migrator {
	t.Helper()

	Clear()
	migratorCleanDatabase(t)

	cfg := DefaultConfig()
	cfg.Collection = "_test_migrations"
	if configure != nil {
		configure(cfg)
	}

	migrator := NewMigrator(testDB, append([]MigratorOption{WithConfig(cfg)}, opts...)...)
	require.NoError(t, migrator.Init(context.Background()))
	return migrator
}

// errorRecorder is a logger that keeps what is logged at Error.
type errorRecorder struct {
	nopLogger

	mu      sync.Mutex
	entries []string
}

func (l *errorRecorder) Error(msg string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, fmt.Sprint(append([]any{msg}, args...)...))
}

func (l *errorRecorder) With(...any) contract.Logger { return l }

func (l *errorRecorder) logged() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.entries)
}

// A context cancelled in the middle of a migration (a shutdown, a deadline) is
// exactly when the failure has to be recorded and the lock given back.
func TestIntegration_CancelledRunRecordsTheFailureAndReleasesTheLock(t *testing.T) {
	migrator := newTestMigrator(t, nil)
	background := context.Background()

	ctx, cancel := context.WithCancel(background)
	defer cancel()

	require.NoError(t, Register(
		New(1, "interrupted").Up(func(ctx context.Context, _ *mongo.Database) error {
			cancel()
			<-ctx.Done()
			return ctx.Err()
		}),
	))

	_, err := migrator.Up(ctx)
	require.ErrorIs(t, err, context.Canceled)

	dirty, err := migrator.state.GetDirty(background)
	require.NoError(t, err)
	require.NotNil(t, dirty, "the interrupted migration must be recorded as failed")
	assert.Equal(t, int64(1), dirty.Version)

	assert.Nil(t, lockDocument(t), "the lock must be released although the caller's context is cancelled")
}

// A migration that uses up its whole timeout and succeeds has succeeded:
// recording that must not run on the spent timeout.
func TestIntegration_MigrationFinishingAtItsTimeoutIsRecordedApplied(t *testing.T) {
	migrator := newTestMigrator(t, func(cfg *Config) { cfg.Timeout = 200 * time.Millisecond })
	ctx := context.Background()

	require.NoError(t, Register(
		New(1, "slow").Up(func(ctx context.Context, _ *mongo.Database) error {
			<-ctx.Done()
			return nil
		}),
	))

	result, err := migrator.Up(ctx)
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, result.Applied)

	version, err := migrator.Version(ctx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), version)

	dirty, err := migrator.state.GetDirty(ctx)
	require.NoError(t, err)
	assert.Nil(t, dirty)
}

func TestIntegration_FailedLockReleaseIsLogged(t *testing.T) {
	logger := &errorRecorder{}
	migrator := newTestMigrator(t, nil, WithLogger(logger))
	ctx := context.Background()

	require.NoError(t, Register(
		// The lock document becomes another holder's while the heartbeat (30s)
		// has not noticed: the release at the end finds nothing to delete.
		New(1, "first").Up(func(ctx context.Context, db *mongo.Database) error {
			return takeLockOver(ctx, db)
		}),
	))

	_, err := migrator.Up(ctx)
	require.NoError(t, err)

	logged := logger.logged()
	require.Len(t, logged, 1, "the failed release must be logged, not discarded")
	assert.Contains(t, logged[0], "release")
	assert.Contains(t, logged[0], ErrLockLost.Error())
}

// TestIntegration_RedoReportsAnUpHalfThatCannotStart covers the Up half of
// Redo failing before it runs anything (here: a dirty state that appeared
// during the rollback). Up returns no result in that case, and Redo must hand
// back the error together with what it rolled back.
func TestIntegration_RedoReportsAnUpHalfThatCannotStart(t *testing.T) {
	migrator := setupMigrator(t)
	ctx := context.Background()

	require.NoError(t, Register(
		New(1, "first").
			Up(NoOp()).
			Down(func(ctx context.Context, _ *mongo.Database) error {
				// A failed record of another migration: the next Up refuses to start.
				return migrator.state.MarkFailed(ctx, 99, "other", errors.New("boom"), 0)
			}),
	))
	require.NoError(t, migrator.Init(ctx))
	_, err := migrator.Up(ctx)
	require.NoError(t, err)

	var result *MigrationResult
	require.NotPanics(t, func() { result, err = migrator.Redo(ctx, 1) })

	require.ErrorIs(t, err, ErrDirtyState)
	require.NotNil(t, result, "the rollback result must survive the failed Up half")
	assert.Equal(t, []int64{1}, result.RolledBack)
	assert.Empty(t, result.Applied)
}
