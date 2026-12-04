package db

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
	"gorm.io/gorm"
)

// mapConfig is a map-backed contract.Config: a key that is not set reads as
// the zero value, as it does from the environment.
type mapConfig map[string]any

func (c mapConfig) Get(key string) any { return c[key] }

func (c mapConfig) GetString(key string) string {
	v, _ := c[key].(string)
	return v
}

func (c mapConfig) GetInt(key string) int {
	v, _ := c[key].(int)
	return v
}

func (c mapConfig) GetInt64(key string) int64 {
	v, _ := c[key].(int64)
	return v
}

func (c mapConfig) GetFloat64(key string) float64 {
	v, _ := c[key].(float64)
	return v
}

func (c mapConfig) GetBool(key string) bool {
	v, _ := c[key].(bool)
	return v
}

func (c mapConfig) GetDuration(key string) time.Duration {
	v, _ := c[key].(time.Duration)
	return v
}

func (c mapConfig) GetStringSlice(string) []string     { return nil }
func (c mapConfig) GetStringMap(string) map[string]any { return nil }
func (c mapConfig) Set(key string, value any)          { c[key] = value }
func (c mapConfig) Has(key string) bool                { _, ok := c[key]; return ok }
func (c mapConfig) All() map[string]any                { return c }
func (c mapConfig) Reload() error                      { return nil }

// logEntry is one structured log line.
type logEntry struct {
	level, msg string
	args       []any
}

// recordingLogger keeps what is logged through the four levels the SQL module
// uses. The other methods of contract.Logger are not expected to be called.
type recordingLogger struct {
	contract.Logger

	mu      sync.Mutex
	entries []logEntry
}

func (l *recordingLogger) record(level, msg string, args []any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, logEntry{level: level, msg: msg, args: args})
}

func (l *recordingLogger) With(...any) contract.Logger   { return l }
func (l *recordingLogger) Debug(msg string, args ...any) { l.record("debug", msg, args) }
func (l *recordingLogger) Info(msg string, args ...any)  { l.record("info", msg, args) }
func (l *recordingLogger) Warn(msg string, args ...any)  { l.record("warn", msg, args) }
func (l *recordingLogger) Error(msg string, args ...any) { l.record("error", msg, args) }

// connectSQLite opens the default connection of a module configured with
// settings on top of DB_DRIVER=sqlite, the way OnStart does.
func connectSQLite(t *testing.T, settings mapConfig) (*gorm.DB, *recordingLogger) {
	t.Helper()

	cfg := mapConfig{"DB_DRIVER": "sqlite"}
	maps.Copy(cfg, settings)

	logger := &recordingLogger{}
	db, err := NewDBModule(cfg, logger).connect("default")
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db, logger
}

func createItems(t *testing.T, db *gorm.DB) {
	t.Helper()

	require.NoError(t, db.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT)").Error)
	require.NoError(t, db.Exec("INSERT INTO items (name) VALUES ('first')").Error)
}

func countItems(db *gorm.DB) (int64, error) {
	var count int64
	err := db.Raw("SELECT count(*) FROM items").Scan(&count).Error
	return count, err
}

func maxOpenConnections(t *testing.T, db *gorm.DB) int {
	t.Helper()

	sqlDB, err := db.DB()
	require.NoError(t, err)
	return sqlDB.Stats().MaxOpenConnections
}

// An in-memory SQLite database belongs to the connection that opened it. With
// a pool, a table created on one connection is missing on the next one.
func TestSQLiteInMemory_ConcurrentReadersSeeTheTable(t *testing.T) {
	db, _ := connectSQLite(t, nil) // no DB_DATABASE: the default, :memory:
	createItems(t, db)

	const readers = 32
	start := make(chan struct{})
	errs := make(chan error, readers)

	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			<-start
			for range 25 {
				count, err := countItems(db)
				if err == nil && count != 1 {
					err = fmt.Errorf("read %d rows, want 1", count)
				}
				if err != nil {
					errs <- err
					return
				}
			}
		})
	}
	close(start)
	wg.Wait()
	close(errs)

	failed := slices.Collect(func(yield func(error) bool) {
		for err := range errs {
			if !yield(err) {
				return
			}
		}
	})
	assert.Empty(t, failed, "every reader must see the table and its row")
}

// A connection that is recycled takes an in-memory database with it.
func TestSQLiteInMemory_OutlivesConnectionLifetimeLimits(t *testing.T) {
	db, _ := connectSQLite(t, mapConfig{
		"DB_CONN_MAX_LIFETIME":  time.Millisecond,
		"DB_CONN_MAX_IDLE_TIME": time.Millisecond,
	})
	createItems(t, db)

	time.Sleep(100 * time.Millisecond)

	count, err := countItems(db)
	require.NoError(t, err)
	assert.Equal(t, int64(1), count)
}

func TestSQLitePool_OneConnectionForAPrivateInMemoryDatabase(t *testing.T) {
	file := filepath.Join(t.TempDir(), "app.db")

	tests := []struct {
		name     string
		settings mapConfig
		want     int
	}{
		{"default database", nil, 1},
		{":memory:", mapConfig{"DB_DATABASE": ":memory:"}, 1},
		{"file::memory:", mapConfig{"DB_DATABASE": "file::memory:"}, 1},
		{"named, mode=memory", mapConfig{"DB_DATABASE": "file:scratch?mode=memory"}, 1},
		{"given as DB_DSN", mapConfig{"DB_DSN": ":memory:"}, 1},
		{"a configured pool size does not apply", mapConfig{"DB_MAX_OPEN_CONNS": 50, "DB_MAX_IDLE_CONNS": 20}, 1},
		{"shared cache: one database for all connections", mapConfig{"DB_DATABASE": "file::memory:?cache=shared"}, 100},
		{"file database", mapConfig{"DB_DATABASE": file}, 100},
		{"file database with a configured pool", mapConfig{"DB_DATABASE": file, "DB_MAX_OPEN_CONNS": 7}, 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, _ := connectSQLite(t, tt.settings)
			assert.Equal(t, tt.want, maxOpenConnections(t, db))
		})
	}
}
