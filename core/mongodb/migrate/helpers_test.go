package migrate

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// DropIndex is idempotent about an index that is not there, and about nothing
// else: a drop that never reached the server has not dropped the index, and
// the migration must not be recorded as applied.
func TestDropIndex_ReturnsAnErrorWhenTheServerCannotBeReached(t *testing.T) {
	// Nothing listens on port 1; mongo.Connect does not dial.
	db := testDatabase(t)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	err := DropIndex("users", "email_1")(ctx, db)
	require.Error(t, err)
}
