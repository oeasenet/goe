//go:build integration

package migrate

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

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
