package db

import (
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBuildDSN_PostgresValuesReachTheDriverUnchanged parses the DSN with the
// pgx parser gorm's postgres driver uses: whatever characters a setting holds,
// the driver must see exactly the configured value.
func TestBuildDSN_PostgresValuesReachTheDriverUnchanged(t *testing.T) {
	tests := []struct {
		name, user, password string
	}{
		{"plain", "svc", "plain"},
		{"backslash", "svc", `back\slash`},
		{"single quote", "svc", `it's`},
		{"space", "svc", "with space"},
		{"trailing backslash", "svc", `trailing\`},
		{"equals sign", "svc", "key=value"},
		{"username with space", "svc user", "plain"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &MockConfig{}
			for key, value := range map[string]string{
				"DB_DSN":      "",
				"DB_HOST":     "db.internal",
				"DB_PORT":     "6432",
				"DB_DATABASE": "app",
				"DB_USERNAME": tt.user,
				"DB_PASSWORD": tt.password,
				"DB_CHARSET":  "",
				"DB_TIMEZONE": "America/New_York",
				"DB_SSLMODE":  "disable",
			} {
				cfg.On("GetString", key).Return(value)
			}
			dbm := &DatabaseModule{config: cfg}

			dsn, err := dbm.buildDSN("default", "postgres", "DB_")
			require.NoError(t, err)

			parsed, err := pgconn.ParseConfig(dsn)
			require.NoError(t, err)
			assert.Equal(t, tt.password, parsed.Password)
			assert.Equal(t, tt.user, parsed.User)
			assert.Equal(t, "app", parsed.Database)
			assert.Equal(t, "db.internal", parsed.Host)
			assert.Equal(t, uint16(6432), parsed.Port)
			assert.Equal(t, "America/New_York", parsed.RuntimeParams["TimeZone"])
		})
	}
}

// dsnConfig returns a config holding the given DB_* string settings.
func dsnConfig(settings map[string]string) *MockConfig {
	cfg := &MockConfig{}
	for key, value := range settings {
		cfg.On("GetString", key).Return(value)
	}
	return cfg
}

// TestBuildDSN_MySQLValuesReachTheDriverUnchanged parses the DSN with the
// parser of go-sql-driver/mysql, which gorm's mysql driver uses. That parser
// splits at the last slash of the whole DSN, so a time zone such as
// Asia/Shanghai has to arrive escaped.
func TestBuildDSN_MySQLValuesReachTheDriverUnchanged(t *testing.T) {
	tests := []struct {
		name, password, database, timezone, wantLoc string
	}{
		{"zone with a slash", "plain", "app", "Asia/Shanghai", "Asia/Shanghai"},
		{"zone with two slashes", "plain", "app", "America/Argentina/Buenos_Aires", "America/Argentina/Buenos_Aires"},
		{"zone with a plus", "plain", "app", "Etc/GMT+8", "Etc/GMT+8"},
		{"zone escaped by hand, the workaround so far", "plain", "app", "Asia%2FShanghai", "Asia/Shanghai"},
		{"UTC", "plain", "app", "UTC", "UTC"},
		{"Local", "plain", "app", "Local", "Local"},
		{"no zone configured", "plain", "app", "", "Local"},
		{"password with URL characters", `p@ss/w:rd?#%&= x`, "app", "Europe/Berlin", "Europe/Berlin"},
		{"database with URL characters", "plain", "app%20/1?x", "Europe/Berlin", "Europe/Berlin"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbm := &DatabaseModule{config: dsnConfig(map[string]string{
				"DB_DSN":      "",
				"DB_HOST":     "db.internal",
				"DB_PORT":     "3307",
				"DB_DATABASE": tt.database,
				"DB_USERNAME": "svc",
				"DB_PASSWORD": tt.password,
				"DB_CHARSET":  "",
				"DB_TIMEZONE": tt.timezone,
			})}

			dsn, err := dbm.buildDSN("default", "mysql", "DB_")
			require.NoError(t, err)

			parsed, err := mysql.ParseDSN(dsn)
			require.NoError(t, err)
			assert.Equal(t, "svc", parsed.User)
			assert.Equal(t, tt.password, parsed.Passwd)
			assert.Equal(t, "tcp", parsed.Net)
			assert.Equal(t, "db.internal:3307", parsed.Addr)
			assert.Equal(t, tt.database, parsed.DBName)
			assert.Equal(t, tt.wantLoc, parsed.Loc.String())
			assert.True(t, parsed.ParseTime)
			assert.Contains(t, parsed.FormatDSN(), "charset=utf8mb4")
		})
	}
}

// TestBuildDSN_SQLServerValuesReachTheDriverUnchanged parses the DSN with
// go-mssqldb's msdsn parser, which gorm's sqlserver driver uses. The DSN is a
// URL, so every character with a meaning in a URL has to arrive escaped.
func TestBuildDSN_SQLServerValuesReachTheDriverUnchanged(t *testing.T) {
	tests := []struct {
		name, user, password, database string
	}{
		{"plain", "svc", "plain", "app"},
		{"password with a slash", "svc", "pa/ss", "app"},
		{"password with a question mark", "svc", "pa?ss", "app"},
		{"password with a hash", "svc", "pa#ss", "app"},
		{"password with a percent sign", "svc", "pa%ss", "app"},
		{"password with a percent escape", "svc", "pa%41ss", "app"},
		{"password with an at sign", "svc", "pa@ss", "app"},
		{"password with a space", "svc", "pa ss", "app"},
		{"password with a colon", "svc", "pa:ss", "app"},
		{"password with a plus", "svc", "pa+ss", "app"},
		{"password with query characters", "svc", "pa&ss=1", "app"},
		{"user with a space and an at sign", "svc user@corp", "plain", "app"},
		{"database with query characters", "svc", "plain", "app&x=1 #2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbm := &DatabaseModule{config: dsnConfig(map[string]string{
				"DB_DSN":                      "",
				"DB_HOST":                     "db.internal",
				"DB_PORT":                     "1444",
				"DB_DATABASE":                 tt.database,
				"DB_USERNAME":                 tt.user,
				"DB_PASSWORD":                 tt.password,
				"DB_CHARSET":                  "",
				"DB_TIMEZONE":                 "",
				"DB_ENCRYPT":                  "",
				"DB_TRUST_SERVER_CERTIFICATE": "true",
			})}

			dsn, err := dbm.buildDSN("default", "sqlserver", "DB_")
			require.NoError(t, err)

			parsed, err := msdsn.Parse(dsn)
			require.NoError(t, err)
			assert.Equal(t, tt.user, parsed.User)
			assert.Equal(t, tt.password, parsed.Password)
			assert.Equal(t, tt.database, parsed.Database)
			assert.Equal(t, "db.internal", parsed.Host)
			assert.Equal(t, uint64(1444), parsed.Port)
			assert.Equal(t, msdsn.Encryption(msdsn.EncryptionDisabled), parsed.Encryption)
			assert.True(t, parsed.TrustServerCertificate)
		})
	}
}
