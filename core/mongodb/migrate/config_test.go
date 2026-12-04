package migrate

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
