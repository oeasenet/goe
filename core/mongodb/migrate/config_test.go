package migrate

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

func TestConfigValidate_HeartbeatMustBeShorterThanLockTimeout(t *testing.T) {
	tests := []struct {
		name               string
		timeout, heartbeat time.Duration
		wantErr            bool
	}{
		{"heartbeat shorter than the timeout", time.Minute, 59 * time.Second, false},
		{"heartbeat equal to the timeout", time.Minute, time.Minute, true},
		{"heartbeat longer than the timeout", time.Minute, 5 * time.Minute, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.LockTimeout = tt.timeout
			cfg.LockHeartbeat = tt.heartbeat

			err := cfg.Validate()
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "MONGODB_MIGRATE_LOCK_HEARTBEAT")
			assert.Contains(t, err.Error(), "MONGODB_MIGRATE_LOCK_TIMEOUT")
		})
	}
}

// A deployment that sets nothing must keep starting.
func TestConfigValidate_DefaultsPass(t *testing.T) {
	require.NoError(t, DefaultConfig().Validate())
	require.NoError(t, LoadConfig(newMockConfig()).Validate())
	require.NoError(t, (&Config{}).Validate(), "zero values are filled with the defaults before the check")

	_, err := NewModule(newMockConfig(), &nopLogger{}, &nilMongoDB{})
	require.NoError(t, err)
}

// Lowering only the lock timeout below the default heartbeat is refused at
// startup: with it the lock expired before its first refresh.
func TestNewModule_RejectsLockTimeoutNotAboveTheHeartbeat(t *testing.T) {
	cfg := newMockConfig()
	cfg.Set("MONGODB_MIGRATE_LOCK_TIMEOUT", 20*time.Second)

	_, err := NewModule(cfg, &nopLogger{}, &nilMongoDB{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid migration configuration")
}

// warnRecorder is a logger that keeps what is logged at Warn.
type warnRecorder struct {
	nopLogger
	warns []string
}

func (l *warnRecorder) Warn(msg string, args ...any) {
	l.warns = append(l.warns, strings.TrimSpace(msg+" "+fmt.Sprint(args...)))
}

func (l *warnRecorder) With(...any) contract.Logger { return l }

// MONGODB_MIGRATE_VERSION_SCHEME never had an effect and is retired: setting it
// logs a warning naming it.
func TestNewModule_WarnsAboutTheRetiredVersionScheme(t *testing.T) {
	cfg := newMockConfig()
	cfg.values["MONGODB_MIGRATE_VERSION_SCHEME"] = "timestamp"
	logger := &warnRecorder{}

	_, err := NewModule(cfg, logger, &nilMongoDB{})
	require.NoError(t, err)
	require.Len(t, logger.warns, 1)
	assert.Contains(t, logger.warns[0], "Configuration key has no effect and is ignored")
	assert.Contains(t, logger.warns[0], "MONGODB_MIGRATE_VERSION_SCHEME")

	logger = &warnRecorder{}
	_, err = NewModule(newMockConfig(), logger, &nilMongoDB{})
	require.NoError(t, err)
	assert.Empty(t, logger.warns)
}
