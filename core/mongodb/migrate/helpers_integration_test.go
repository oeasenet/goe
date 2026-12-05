//go:build integration

package migrate

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func collectionNames(t *testing.T) []string {
	t.Helper()

	names, err := testDB.ListCollectionNames(context.Background(), bson.M{})
	require.NoError(t, err)
	return names
}

func indexNames(t *testing.T, collection string) []string {
	t.Helper()

	ctx := context.Background()
	cursor, err := testDB.Collection(collection).Indexes().List(ctx)
	require.NoError(t, err)

	var specs []bson.M
	require.NoError(t, cursor.All(ctx, &specs))

	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		names = append(names, spec["name"].(string))
	}
	return names
}

func TestIntegration_HelperRenameCollection(t *testing.T) {
	migratorCleanDatabase(t)
	ctx := context.Background()

	_, err := testDB.Collection("rename_old").InsertOne(ctx, bson.M{"_id": 1, "name": "kept"})
	require.NoError(t, err)

	require.NoError(t, RenameCollection("rename_old", "rename_new")(ctx, testDB))

	names := collectionNames(t)
	assert.Contains(t, names, "rename_new")
	assert.NotContains(t, names, "rename_old")

	var doc bson.M
	require.NoError(t, testDB.Collection("rename_new").FindOne(ctx, bson.M{"_id": 1}).Decode(&doc))
	assert.Equal(t, "kept", doc["name"])
}

func TestIntegration_HelperDropIndex(t *testing.T) {
	migratorCleanDatabase(t)
	ctx := context.Background()

	_, err := testDB.Collection("drop_index").Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{{Key: "email", Value: 1}},
	})
	require.NoError(t, err)

	t.Run("drops the index", func(t *testing.T) {
		require.NoError(t, DropIndex("drop_index", "email_1")(ctx, testDB))
		assert.NotContains(t, indexNames(t, "drop_index"), "email_1")
	})

	t.Run("an index that does not exist is not an error", func(t *testing.T) {
		require.NoError(t, DropIndex("drop_index", "email_1")(ctx, testDB))
	})

	t.Run("a collection that does not exist is not an error", func(t *testing.T) {
		require.NoError(t, DropIndex("drop_index_no_such_collection", "email_1")(ctx, testDB))
	})

	t.Run("any other failure is returned", func(t *testing.T) {
		// The server refuses to drop the _id index.
		err := DropIndex("drop_index", "_id_")(ctx, testDB)
		require.Error(t, err)
		assert.Contains(t, indexNames(t, "drop_index"), "_id_")
	})
}

// MONGODB_MIGRATE_SCHEMA_VERSION_FIELD names the field the schema-version
// helpers write and read, for documents that already keep their version under
// a name of their own.
func TestIntegration_HelpersUseTheConfiguredSchemaVersionField(t *testing.T) {
	migrator := newTestMigrator(t, func(cfg *Config) { cfg.SchemaVersionField = "sv" })
	ctx := context.Background()

	_, err := testDB.Collection("people").InsertMany(ctx, []any{
		bson.M{"_id": 1, "name": "ada"},
		bson.M{"_id": 2, "name": "alan"},
	})
	require.NoError(t, err)

	MustRegister(
		New(1, "version_everything").Up(SetSchemaVersion("people", 1, nil)),
		New(2, "add_active").Up(AddField("people", "active", true, WithSchemaVersion(2))),
		New(3, "rename").Up(BumpSchemaVersion("people", 2, 3, func(doc bson.M) bson.M {
			doc["display"] = doc["name"]
			return doc
		})),
	)
	_, err = migrator.Up(ctx)
	require.NoError(t, err)

	cursor, err := testDB.Collection("people").Find(ctx, bson.M{})
	require.NoError(t, err)
	var docs []bson.M
	require.NoError(t, cursor.All(ctx, &docs))
	require.Len(t, docs, 2)
	for _, doc := range docs {
		assert.EqualValues(t, 3, doc["sv"], "document %v", doc["_id"])
		assert.NotContains(t, doc, "_goe_sv", "document %v", doc["_id"])
		assert.Equal(t, doc["name"], doc["display"])
	}

	// A helper run outside a migrator writes the default field.
	require.NoError(t, SetSchemaVersion("people", 9, nil)(ctx, testDB))
	var doc bson.M
	require.NoError(t, testDB.Collection("people").FindOne(ctx, bson.M{"_id": 1}).Decode(&doc))
	assert.EqualValues(t, 9, doc["_goe_sv"])
}
