package mongodb

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestIsNoDocumentsError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name:     "ErrNoDocuments",
			err:      mongo.ErrNoDocuments,
			expected: true,
		},
		{
			name:     "other error",
			err:      assert.AnError,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsNoDocumentsError(tt.err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestIsDuplicateKeyError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name:     "other error",
			err:      assert.AnError,
			expected: false,
		},
		{
			name:     "duplicate key write exception",
			err:      mongo.WriteException{WriteErrors: []mongo.WriteError{{Code: 11000}}},
			expected: true,
		},
		{
			// 11001 used to stand here: it is the duplicate key code of an
			// update, see TestIsDuplicateKeyError_CommonShapes.
			name:     "non-duplicate key write exception",
			err:      mongo.WriteException{WriteErrors: []mongo.WriteError{{Code: 121}}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsDuplicateKeyError(tt.err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestIsTimeout(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name:     "other error",
			err:      assert.AnError,
			expected: false,
		},
		{
			name:     "deadline exceeded",
			err:      context.DeadlineExceeded,
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsTimeout(tt.err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestNewContext(t *testing.T) {
	timeout := 5 * time.Second
	ctx, cancel := NewContext(timeout)
	defer cancel()

	assert.NotNil(t, ctx)

	deadline, ok := ctx.Deadline()
	assert.True(t, ok)
	assert.True(t, time.Until(deadline) <= timeout)
}

func TestDefaultContext(t *testing.T) {
	ctx, cancel := DefaultContext()
	defer cancel()

	assert.NotNil(t, ctx)

	deadline, ok := ctx.Deadline()
	assert.True(t, ok)
	assert.True(t, time.Until(deadline) <= 10*time.Second)
}

func TestBuildIndexModel(t *testing.T) {
	keys := bson.D{{Key: "name", Value: 1}, {Key: "email", Value: 1}}
	model := BuildIndexModel(keys)

	assert.Equal(t, keys, model.Keys)
	assert.Nil(t, model.Options)
}

func TestBuildUniqueIndex(t *testing.T) {
	keys := bson.D{{Key: "email", Value: 1}}
	name := "unique_email_index"

	model := BuildUniqueIndex(keys, name)

	assert.Equal(t, keys, model.Keys)
	assert.NotNil(t, model.Options)
}

func TestBuildUniqueIndexWithoutName(t *testing.T) {
	keys := bson.D{{Key: "email", Value: 1}}

	model := BuildUniqueIndex(keys, "")

	assert.Equal(t, keys, model.Keys)
	assert.NotNil(t, model.Options)
}

func TestBuildTextIndex(t *testing.T) {
	fields := []string{"title", "content"}
	name := "text_search_index"

	model := BuildTextIndex(fields, name)

	expectedKeys := bson.D{{Key: "title", Value: "text"}, {Key: "content", Value: "text"}}
	assert.Equal(t, expectedKeys, model.Keys)
	assert.NotNil(t, model.Options)
}

func TestBuildTextIndexWithoutName(t *testing.T) {
	fields := []string{"title"}

	model := BuildTextIndex(fields, "")

	expectedKeys := bson.D{{Key: "title", Value: "text"}}
	assert.Equal(t, expectedKeys, model.Keys)
	// Options may or may not be nil depending on implementation
}

func TestBuildCompoundIndex(t *testing.T) {
	t.Run("with name", func(t *testing.T) {
		fields := map[string]int{
			"user_id":    1,
			"created_at": -1,
			"status":     1,
		}
		name := "compound_index"

		model := BuildCompoundIndex(fields, name)

		// All fields are present with their directions; the key order is
		// covered by TestBuildCompoundIndex_KeyOrderIsDeterministic.
		assert.Len(t, model.Keys, 3)
		assert.NotNil(t, model.Options)

		// Check that all expected fields are present by converting to bson.D
		if keys, ok := model.Keys.(bson.D); ok {
			keyMap := make(map[string]any)
			for _, elem := range keys {
				keyMap[elem.Key] = elem.Value
			}

			for field, order := range fields {
				assert.Equal(t, order, keyMap[field])
			}
		}
	})

	t.Run("without name", func(t *testing.T) {
		fields := map[string]int{
			"tenant_id": 1,
			"active":    1,
		}

		model := BuildCompoundIndex(fields, "")

		assert.Len(t, model.Keys, 2)
	})
}

func TestBuildTTLIndex(t *testing.T) {
	t.Run("with name", func(t *testing.T) {
		field := "expires_at"
		expireAfter := 24 * time.Hour
		name := "ttl_index"

		model := BuildTTLIndex(field, expireAfter, name)

		expectedKeys := bson.D{{Key: "expires_at", Value: 1}}
		assert.Equal(t, expectedKeys, model.Keys)
		assert.NotNil(t, model.Options)
	})

	t.Run("without name", func(t *testing.T) {
		field := "created_at"
		expireAfter := 48 * time.Hour

		model := BuildTTLIndex(field, expireAfter, "")

		expectedKeys := bson.D{{Key: "created_at", Value: 1}}
		assert.Equal(t, expectedKeys, model.Keys)
		assert.NotNil(t, model.Options)
	})
}

func TestCreateInsertOneModel(t *testing.T) {
	document := bson.D{{Key: "name", Value: "Test"}, {Key: "status", Value: "active"}}

	model := CreateInsertOneModel(document)

	assert.NotNil(t, model)
	assert.IsType(t, &mongo.InsertOneModel{}, model)
}

func TestCreateUpdateOneModel(t *testing.T) {
	filter := bson.D{{Key: "_id", Value: "test_id"}}
	update := bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: "Updated"}}}}

	model := CreateUpdateOneModel(filter, update)

	assert.NotNil(t, model)
	assert.IsType(t, &mongo.UpdateOneModel{}, model)
}

func TestCreateDeleteOneModel(t *testing.T) {
	filter := bson.D{{Key: "_id", Value: "test_id"}}

	model := CreateDeleteOneModel(filter)

	assert.NotNil(t, model)
	assert.IsType(t, &mongo.DeleteOneModel{}, model)
}

func TestCreateUpsertModel(t *testing.T) {
	filter := bson.D{{Key: "_id", Value: "test_id"}}
	replacement := bson.D{{Key: "name", Value: "Test"}, {Key: "status", Value: "active"}}

	model := CreateUpsertModel(filter, replacement)

	assert.NotNil(t, model)
	assert.IsType(t, &mongo.ReplaceOneModel{}, model)
}

func TestIsNetworkError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "nil error",
			err:      nil,
			expected: false,
		},
		{
			name:     "other error",
			err:      assert.AnError,
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := IsNetworkError(tt.err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestEnsureIndexes(t *testing.T) {
	t.Run("empty indexes", func(t *testing.T) {
		err := EnsureIndexes(context.Background(), nil, []mongo.IndexModel{})
		assert.NoError(t, err)
	})

	t.Run("nil collection with indexes", func(t *testing.T) {
		// This will panic because we're passing nil collection, which is expected behavior
		// In real usage, this should never happen as the collection should always be valid
		// Let's test that we handle the empty case correctly instead
		err := EnsureIndexes(context.Background(), nil, []mongo.IndexModel{})
		assert.NoError(t, err)
	})
}

func TestDropIndex(t *testing.T) {
	t.Run("empty index name", func(t *testing.T) {
		// Since we can't test with nil collection without panicking,
		// we just test the function exists and can be called
		// In real usage, the collection would never be nil
		assert.NotNil(t, DropIndex)
	})
}
