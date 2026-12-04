package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// field returns the value logged under key, or nil.
func (e logEntry) field(key string) any {
	for i := 0; i+1 < len(e.args); i += 2 {
		if e.args[i] == key {
			return e.args[i+1]
		}
	}
	return nil
}

// statements returns what GORM logged at level about SQL statements whose
// text contains sqlPart.
func (l *recordingLogger) statements(level, sqlPart string) []logEntry {
	l.mu.Lock()
	defer l.mu.Unlock()

	var entries []logEntry
	for _, entry := range l.entries {
		sql, _ := entry.field("sql").(string)
		if entry.level == level && strings.Contains(sql, sqlPart) {
			entries = append(entries, entry)
		}
	}
	return entries
}

// connectSQLiteWithItems opens an in-memory database with the items table and
// one row in it.
func connectSQLiteWithItems(t *testing.T, settings mapConfig) (*gorm.DB, *recordingLogger) {
	t.Helper()

	db, logger := connectSQLite(t, settings)
	createItems(t, db)
	return db, logger
}

func TestGormLogging_LogModeOnLogsQueriesAtDebug(t *testing.T) {
	db, logger := connectSQLiteWithItems(t, mapConfig{"DB_LOG_MODE": true})

	_, err := countItems(db)
	require.NoError(t, err)

	queries := logger.statements("debug", "SELECT count(*) FROM items")
	require.Len(t, queries, 1, "with DB_LOG_MODE a query is logged at Debug")
	assert.Equal(t, "GORM SQL query", queries[0].msg)
	assert.EqualValues(t, 1, queries[0].field("rows"))
	assert.NotNil(t, queries[0].field("elapsed_ms"))
}

func TestGormLogging_PerConnectionLogModeLogsQueriesAtDebug(t *testing.T) {
	logger := &recordingLogger{}
	dbm := NewDBModule(mapConfig{"DB_REPORTS_DRIVER": "sqlite", "DB_REPORTS_LOG_MODE": true}, logger)
	db, err := dbm.connect("reports")
	require.NoError(t, err)
	createItems(t, db)

	_, err = countItems(db)
	require.NoError(t, err)

	assert.Len(t, logger.statements("debug", "SELECT count(*) FROM items"), 1)
}

func TestGormLogging_FailedStatementIsLoggedAtErrorWithLogMode(t *testing.T) {
	db, logger := connectSQLiteWithItems(t, mapConfig{"DB_LOG_MODE": true})

	err := db.Exec("INSERT INTO no_such_table (name) VALUES ('x')").Error
	require.Error(t, err)

	failures := logger.statements("error", "INSERT INTO no_such_table")
	require.Len(t, failures, 1, "with DB_LOG_MODE a failed statement is logged at Error")
	assert.Equal(t, "GORM SQL error", failures[0].msg)
	assert.Contains(t, failures[0].field("error"), "no such table")
	assert.Empty(t, logger.statements("debug", "INSERT INTO no_such_table"))
}

// Without DB_LOG_MODE the SQL module logs nothing about statements, failed
// ones included: the error is returned to the caller, who knows whether a
// unique-constraint violation, say, is a fault or the expected answer.
func TestGormLogging_LogModeOffLogsNoFailures(t *testing.T) {
	db, logger := connectSQLiteWithItems(t, nil)

	err := db.Exec("INSERT INTO no_such_table (name) VALUES ('x')").Error
	require.Error(t, err)

	for _, level := range []string{"debug", "info", "warn", "error"} {
		assert.Empty(t, logger.statements(level, "no_such_table"), "without DB_LOG_MODE a failed statement is not logged (%s)", level)
	}
}

func TestGormLogging_LogModeOffLogsNoQueries(t *testing.T) {
	db, logger := connectSQLiteWithItems(t, nil)

	_, err := countItems(db)
	require.NoError(t, err)

	for _, level := range []string{"debug", "info", "warn", "error"} {
		assert.Empty(t, logger.statements(level, "items"), "without DB_LOG_MODE a successful statement is not logged (%s)", level)
	}
}

// A lookup that finds nothing is an answer, not a failure.
func TestGormLogging_RecordNotFoundIsNotAnError(t *testing.T) {
	type item struct {
		ID   int
		Name string
	}

	tests := []struct {
		name      string
		settings  mapConfig
		wantDebug int
	}{
		{"log mode off", mapConfig{}, 0},
		{"log mode on: logged as the query it is", mapConfig{"DB_LOG_MODE": true}, 1},
		{"log mode on, DB_IGNORE_RECORD_NOT_FOUND_ERROR: not logged", mapConfig{"DB_LOG_MODE": true, "DB_IGNORE_RECORD_NOT_FOUND_ERROR": true}, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, logger := connectSQLiteWithItems(t, tt.settings)

			var found item
			err := db.Table("items").Where("id = ?", 99).Take(&found).Error
			require.ErrorIs(t, err, gorm.ErrRecordNotFound)

			assert.Empty(t, logger.statements("error", "FROM `items` WHERE id = 99"))
			assert.Len(t, logger.statements("debug", "FROM `items` WHERE id = 99"), tt.wantDebug)
		})
	}
}

// db.Debug() asks for the statements of one chain, also with log mode off.
func TestGormLogging_DebugSessionLogsItsQuery(t *testing.T) {
	db, logger := connectSQLiteWithItems(t, nil)

	var count int64
	require.NoError(t, db.Debug().Raw("SELECT count(*) FROM items").Scan(&count).Error)

	assert.Len(t, logger.statements("debug", "SELECT count(*) FROM items"), 1)
}

func TestGoeGormLogger_TraceLevels(t *testing.T) {
	query := func() (string, int64) { return "SELECT 1", 1 }
	slow := func() time.Time { return time.Now().Add(-time.Second) }
	failure := errors.New("syntax error")

	tests := []struct {
		name      string
		level     gormlogger.LogLevel
		begin     func() time.Time
		err       error
		wantLevel string // "" for nothing logged
		wantMsg   string
	}{
		{"info: query at Debug", gormlogger.Info, time.Now, nil, "debug", "GORM SQL query"},
		{"info: slow query at Warn", gormlogger.Info, slow, nil, "warn", "GORM slow query"},
		{"info: failure at Error", gormlogger.Info, time.Now, failure, "error", "GORM SQL error"},
		{"info: slow failure at Error", gormlogger.Info, slow, failure, "error", "GORM SQL error"},
		{"info: wrapped record not found at Debug", gormlogger.Info, time.Now, fmt.Errorf("load: %w", gorm.ErrRecordNotFound), "debug", "GORM SQL query"},
		{"warn: query not logged", gormlogger.Warn, time.Now, nil, "", ""},
		{"warn: slow query at Warn", gormlogger.Warn, slow, nil, "warn", "GORM slow query"},
		{"error: query not logged", gormlogger.Error, time.Now, nil, "", ""},
		{"error: slow query not logged", gormlogger.Error, slow, nil, "", ""},
		{"error: failure at Error", gormlogger.Error, time.Now, failure, "error", "GORM SQL error"},
		{"error: record not found not logged", gormlogger.Error, time.Now, gorm.ErrRecordNotFound, "", ""},
		{"silent: failure not logged", gormlogger.Silent, time.Now, failure, "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &recordingLogger{}
			logger := NewGoeGormLogger(recorder).LogMode(tt.level)

			logger.Trace(context.Background(), tt.begin(), query, tt.err)

			if tt.wantLevel == "" {
				assert.Empty(t, recorder.entries)
				return
			}
			require.Len(t, recorder.entries, 1)
			assert.Equal(t, tt.wantLevel, recorder.entries[0].level)
			assert.Equal(t, tt.wantMsg, recorder.entries[0].msg)
			assert.Equal(t, "SELECT 1", recorder.entries[0].field("sql"))
		})
	}
}

// GORM passes its own messages as a format and its arguments.
func TestGoeGormLogger_MessagesAreFormatted(t *testing.T) {
	recorder := &recordingLogger{}
	logger := NewGoeGormLogger(recorder)
	ctx := context.Background()

	logger.Info(ctx, "replacing callback `%s` from %s\n", "gorm:create", "plugin.go:12")
	logger.Warn(ctx, "duplicated callback `%s`", "gorm:create")
	logger.Error(ctx, "failed to initialize database, got error %v", errors.New("refused"))

	require.Len(t, recorder.entries, 3)
	assert.Equal(t, logEntry{level: "debug", msg: "replacing callback `gorm:create` from plugin.go:12"}, recorder.entries[0])
	assert.Equal(t, logEntry{level: "warn", msg: "duplicated callback `gorm:create`"}, recorder.entries[1])
	assert.Equal(t, logEntry{level: "error", msg: "failed to initialize database, got error refused"}, recorder.entries[2])
}
