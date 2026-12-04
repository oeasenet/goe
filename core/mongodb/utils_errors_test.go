package mongodb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestIsDuplicateKeyError_CommonShapes(t *testing.T) {
	writeErr := func(code int) mongo.WriteError {
		return mongo.WriteError{Code: code, Message: "E11000 duplicate key error"}
	}

	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{
			name:     "InsertOne: write exception",
			err:      mongo.WriteException{WriteErrors: mongo.WriteErrors{writeErr(11000)}},
			expected: true,
		},
		{
			name: "InsertMany and BulkWrite: bulk write exception",
			err: mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{
				{WriteError: writeErr(11000)},
			}},
			expected: true,
		},
		{
			name:     "FindOneAndUpdate with upsert: command error",
			err:      mongo.CommandError{Code: 11000, Message: "E11000 duplicate key error"},
			expected: true,
		},
		{
			name:     "wrapped by the caller's repository",
			err:      fmt.Errorf("create user: %w", mongo.WriteException{WriteErrors: mongo.WriteErrors{writeErr(11000)}}),
			expected: true,
		},
		{
			name:     "duplicate key on update",
			err:      mongo.WriteException{WriteErrors: mongo.WriteErrors{writeErr(11001)}},
			expected: true,
		},
		{
			name:     "another write error",
			err:      mongo.WriteException{WriteErrors: mongo.WriteErrors{{Code: 121, Message: "Document failed validation"}}},
			expected: false,
		},
		{
			name:     "another bulk write error",
			err:      mongo.BulkWriteException{WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Code: 121}}}},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, IsDuplicateKeyError(tt.err))
		})
	}
}

func TestIsTimeout_CommonShapes(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		expected bool
	}{
		{"wrapped deadline", fmt.Errorf("find users: %w", context.DeadlineExceeded), true},
		{"network timeout", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, true},
		{"maxTimeMS expired on the server", mongo.CommandError{Code: 50, Name: "MaxTimeMSExpired"}, true},
		{"cancellation is not a timeout", context.Canceled, false},
		{"another command error", mongo.CommandError{Code: 13, Name: "Unauthorized"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, IsTimeout(tt.err))
		})
	}
}

func TestIsNoDocumentsError_Wrapped(t *testing.T) {
	assert.True(t, IsNoDocumentsError(fmt.Errorf("load user: %w", mongo.ErrNoDocuments)))
	assert.False(t, IsNoDocumentsError(errors.New("load user: something else")))
}

// The key order defines a compound index, and a map has none: the same call
// must build the same index every time.
func TestBuildCompoundIndex_KeyOrderIsDeterministic(t *testing.T) {
	fields := map[string]int{
		"tenant_id":  1,
		"created_at": -1,
		"status":     1,
		"user_id":    1,
		"archived":   1,
		"kind":       -1,
	}
	want := bson.D{
		{Key: "archived", Value: 1},
		{Key: "created_at", Value: -1},
		{Key: "kind", Value: -1},
		{Key: "status", Value: 1},
		{Key: "tenant_id", Value: 1},
		{Key: "user_id", Value: 1},
	}

	for range 50 {
		assert.Equal(t, want, BuildCompoundIndex(fields, "compound").Keys)
	}
}
