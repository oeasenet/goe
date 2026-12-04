//go:build integration

package migrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// rollbackSuite registers versions 1 to 3, applies them and returns which down
// functions ran. Versions listed in irreversible get no down function.
func rollbackSuite(t *testing.T, migrator *Migrator, irreversible ...int64) *[]int64 {
	t.Helper()

	var ran []int64
	for version := int64(1); version <= 3; version++ {
		mig := New(version, fmt.Sprintf("migration_%d", version)).Up(NoOp())
		if !slices.Contains(irreversible, version) {
			mig.Down(func(context.Context, *mongo.Database) error {
				ran = append(ran, version)
				return nil
			})
		}
		require.NoError(t, Register(mig))
	}

	_, err := migrator.Up(context.Background())
	require.NoError(t, err)
	return &ran
}

func currentVersion(t *testing.T, migrator *Migrator) int64 {
	t.Helper()

	version, err := migrator.Version(context.Background())
	require.NoError(t, err)
	return version
}

// rollbacks are the entry points that roll back all three versions of the suite.
var rollbacks = map[string]func(*Migrator, context.Context) (*MigrationResult, error){
	"Down":   func(m *Migrator, ctx context.Context) (*MigrationResult, error) { return m.Down(ctx, 3) },
	"DownTo": func(m *Migrator, ctx context.Context) (*MigrationResult, error) { return m.DownTo(ctx, 0) },
	"Reset":  func(m *Migrator, ctx context.Context) (*MigrationResult, error) { return m.Reset(ctx) },
}

// With 3 irreversible, rolling back one step has nothing it can do: that is an
// error, not a success that did nothing.
func TestIntegration_DownFailsAtAMigrationWithoutDown(t *testing.T) {
	migrator := newTestMigrator(t, nil)
	ran := rollbackSuite(t, migrator, 3)

	result, err := migrator.Down(context.Background(), 1)

	require.ErrorIs(t, err, ErrIrreversibleMigration)
	var migErr *MigrationError
	require.ErrorAs(t, err, &migErr)
	assert.Equal(t, int64(3), migErr.Version)
	assert.Equal(t, DirectionDown, migErr.Direction)
	require.NotNil(t, result)
	assert.Empty(t, result.RolledBack)
	assert.Empty(t, *ran)
	assert.Equal(t, int64(3), currentVersion(t, migrator))
}

// Nothing is rolled back underneath an irreversible 3.
func TestIntegration_RollbackStopsBeforeGoingUnderneathAnIrreversibleMigration(t *testing.T) {
	for name, rollBack := range rollbacks {
		t.Run(name, func(t *testing.T) {
			migrator := newTestMigrator(t, nil)
			ran := rollbackSuite(t, migrator, 3)

			result, err := rollBack(migrator, context.Background())

			require.ErrorIs(t, err, ErrIrreversibleMigration)
			require.NotNil(t, result)
			assert.Empty(t, result.RolledBack)
			assert.Empty(t, *ran, "nothing older may be rolled back")
			assert.Equal(t, int64(3), currentVersion(t, migrator))
		})
	}
}

// What can be rolled back above the irreversible migration is rolled back; the
// run stops there.
func TestIntegration_RollbackGoesAsFarAsTheIrreversibleMigration(t *testing.T) {
	for name, rollBack := range rollbacks {
		t.Run(name, func(t *testing.T) {
			migrator := newTestMigrator(t, nil)
			ran := rollbackSuite(t, migrator, 2)

			result, err := rollBack(migrator, context.Background())

			require.ErrorIs(t, err, ErrIrreversibleMigration)
			require.NotNil(t, result)
			assert.Equal(t, []int64{3}, result.RolledBack)
			assert.Equal(t, []int64{3}, *ran)
			assert.Equal(t, int64(2), currentVersion(t, migrator))
		})
	}
}

// An applied migration that this build no longer registers cannot be rolled
// back either.
func TestIntegration_RollbackFailsAtAnAppliedMigrationThatIsNotRegistered(t *testing.T) {
	for name, rollBack := range rollbacks {
		t.Run(name, func(t *testing.T) {
			migrator := newTestMigrator(t, nil)
			rollbackSuite(t, migrator)

			// The same database seen from a build that knows versions 1 and 2 only.
			Clear()
			var ran []int64
			for version := int64(1); version <= 2; version++ {
				require.NoError(t, Register(New(version, fmt.Sprintf("migration_%d", version)).
					Up(NoOp()).
					Down(func(context.Context, *mongo.Database) error {
						ran = append(ran, version)
						return nil
					})))
			}

			result, err := rollBack(migrator, context.Background())

			require.ErrorIs(t, err, ErrIrreversibleMigration)
			require.ErrorIs(t, err, ErrMigrationNotFound)
			require.NotNil(t, result)
			assert.Empty(t, result.RolledBack)
			assert.Empty(t, ran)
			assert.Equal(t, int64(3), currentVersion(t, migrator))
		})
	}
}

func TestIntegration_RollbackRefusesADirtyState(t *testing.T) {
	for name, rollBack := range rollbacks {
		t.Run(name, func(t *testing.T) {
			migrator := newTestMigrator(t, nil)
			ran := rollbackSuite(t, migrator)
			ctx := context.Background()
			require.NoError(t, migrator.state.MarkFailed(ctx, 4, "migration_4", errors.New("boom"), 0))

			_, err := rollBack(migrator, ctx)

			require.ErrorIs(t, err, ErrDirtyState)
			assert.Empty(t, *ran)
			assert.Equal(t, int64(3), currentVersion(t, migrator))
			assert.Nil(t, lockDocument(t), "the lock is released when the run is refused")
		})
	}
}

// A dry run reports the same stop a real run would make.
func TestIntegration_DryRunRollbackFailsAtAMigrationWithoutDown(t *testing.T) {
	migrator := newTestMigrator(t, nil)
	ran := rollbackSuite(t, migrator, 2)

	cfg := DefaultConfig()
	cfg.Collection = "_test_migrations"
	dry := NewMigrator(testDB, WithConfig(cfg), WithDryRun(true))

	result, err := dry.Down(context.Background(), 3)

	require.ErrorIs(t, err, ErrIrreversibleMigration)
	require.NotNil(t, result)
	assert.Equal(t, []int64{3}, result.RolledBack)
	assert.Empty(t, *ran)
	assert.Equal(t, int64(3), currentVersion(t, migrator))
}
