package config

import (
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.oease.dev/goe/v2/contract"
)

// mockConfig is a simple mock implementation of the Config interface for testing
type mockConfig struct {
	data map[string]any
}

func newMockConfig() *mockConfig {
	return &mockConfig{
		data: make(map[string]any),
	}
}

func (m *mockConfig) Get(key string) any {
	return m.data[key]
}

func (m *mockConfig) GetString(key string) string {
	val, ok := m.data[key]
	if !ok {
		return ""
	}
	if s, ok := val.(string); ok {
		return s
	}
	return ""
}

func (m *mockConfig) GetInt(key string) int {
	val, ok := m.data[key]
	if !ok {
		return 0
	}
	if i, ok := val.(int); ok {
		return i
	}
	return 0
}

func (m *mockConfig) GetInt64(key string) int64 {
	val, ok := m.data[key]
	if !ok {
		return 0
	}
	if i, ok := val.(int64); ok {
		return i
	}
	return 0
}

func (m *mockConfig) GetFloat64(key string) float64 {
	val, ok := m.data[key]
	if !ok {
		return 0
	}
	if f, ok := val.(float64); ok {
		return f
	}
	return 0
}

func (m *mockConfig) GetBool(key string) bool {
	val, ok := m.data[key]
	if !ok {
		return false
	}
	if b, ok := val.(bool); ok {
		return b
	}
	return false
}

func (m *mockConfig) GetDuration(key string) time.Duration {
	val, ok := m.data[key]
	if !ok {
		return 0
	}
	if d, ok := val.(time.Duration); ok {
		return d
	}
	return 0
}

func (m *mockConfig) GetStringSlice(key string) []string {
	val, ok := m.data[key]
	if !ok {
		return []string{}
	}
	if s, ok := val.([]string); ok {
		return s
	}
	return []string{}
}

func (m *mockConfig) GetStringMap(key string) map[string]any {
	val, ok := m.data[key]
	if !ok {
		return make(map[string]any)
	}
	if m, ok := val.(map[string]any); ok {
		return m
	}
	return make(map[string]any)
}

func (m *mockConfig) Set(key string, value any) {
	m.data[key] = value
}

func (m *mockConfig) Has(key string) bool {
	_, ok := m.data[key]
	return ok
}

func (m *mockConfig) All() map[string]any {
	result := make(map[string]any)
	maps.Copy(result, m.data)
	return result
}

func (m *mockConfig) Reload() error {
	return nil
}

func TestConfigWrapper_Get(t *testing.T) {
	base := newMockConfig()
	base.Set("base_key", "base_value")

	overrides := map[string]any{
		"override_key": "override_value",
		"base_key":     "overridden_value",
	}

	wrapper := NewConfigWrapper(base, overrides)

	// Test override takes precedence
	if val := wrapper.Get("base_key"); val != "overridden_value" {
		t.Errorf("Expected override value, got %v", val)
	}

	// Test override key
	if val := wrapper.Get("override_key"); val != "override_value" {
		t.Errorf("Expected override_value, got %v", val)
	}

	// Test fallback to base
	base.Set("base_only", "base_only_value")
	if val := wrapper.Get("base_only"); val != "base_only_value" {
		t.Errorf("Expected base_only_value, got %v", val)
	}
}

func TestConfigWrapper_GetInt(t *testing.T) {
	base := newMockConfig()
	base.Set("base_port", 8080)

	overrides := map[string]any{
		"override_port": 3000,
		"base_port":     9000,
	}

	wrapper := NewConfigWrapper(base, overrides)

	// Test override takes precedence
	if val := wrapper.GetInt("base_port"); val != 9000 {
		t.Errorf("Expected 9000, got %d", val)
	}

	// Test override key
	if val := wrapper.GetInt("override_port"); val != 3000 {
		t.Errorf("Expected 3000, got %d", val)
	}

	// Test fallback to base
	base.Set("base_only_port", 8888)
	if val := wrapper.GetInt("base_only_port"); val != 8888 {
		t.Errorf("Expected 8888, got %d", val)
	}
}

func TestConfigWrapper_Has(t *testing.T) {
	base := newMockConfig()
	base.Set("base_key", "base_value")

	overrides := map[string]any{
		"override_key": "override_value",
	}

	wrapper := NewConfigWrapper(base, overrides)

	// Test override key exists
	if !wrapper.Has("override_key") {
		t.Error("Expected override_key to exist")
	}

	// Test base key exists
	if !wrapper.Has("base_key") {
		t.Error("Expected base_key to exist")
	}

	// Test non-existent key
	if wrapper.Has("non_existent") {
		t.Error("Expected non_existent to not exist")
	}
}

func TestConfigWrapper_All(t *testing.T) {
	base := newMockConfig()
	base.Set("base_key", "base_value")
	base.Set("common_key", "base_common")

	overrides := map[string]any{
		"override_key": "override_value",
		"common_key":   "override_common",
	}

	wrapper := NewConfigWrapper(base, overrides)
	all := wrapper.All()

	// Test override takes precedence
	if val := all["common_key"]; val != "override_common" {
		t.Errorf("Expected override_common, got %v", val)
	}

	// Test override key exists
	if val := all["override_key"]; val != "override_value" {
		t.Errorf("Expected override_value, got %v", val)
	}

	// Test base key exists
	if val := all["base_key"]; val != "base_value" {
		t.Errorf("Expected base_value, got %v", val)
	}

	// Test expected number of keys
	if len(all) != 3 {
		t.Errorf("Expected 3 keys, got %d", len(all))
	}
}

func TestConfigWrapper_SetOverride(t *testing.T) {
	base := newMockConfig()
	base.Set("base_key", "base_value")

	wrapper := NewConfigWrapper(base, nil).(*ConfigWrapper)

	// Test setting override
	wrapper.SetOverride("new_key", "new_value")

	if val := wrapper.Get("new_key"); val != "new_value" {
		t.Errorf("Expected new_value, got %v", val)
	}

	// Test override takes precedence over base
	wrapper.SetOverride("base_key", "overridden_value")

	if val := wrapper.Get("base_key"); val != "overridden_value" {
		t.Errorf("Expected overridden_value, got %v", val)
	}
}

// A string override reads exactly as the same text does in the environment,
// whatever the base holds for that key.
func TestConfigWrapper_StringOverrideParsesLikeTheEnvironment(t *testing.T) {
	texts := map[string]any{
		"SHUTDOWN_TIMEOUT": "10s",
		"HTTP_PORT":        "8080",
		"LOG_CALLER":       "true",
		"RATIO":            "0.25",
		"ORIGINS":          "a.example, b.example,,c.example",
		"EMPTY":            "",
	}
	env := configWith(maps.Clone(texts))
	wrapped := NewConfigWrapper(configWith(map[string]any{
		"SHUTDOWN_TIMEOUT": "30s",
		"HTTP_PORT":        "3000",
		"LOG_CALLER":       "false",
		"RATIO":            "1",
		"ORIGINS":          "base.example",
		"EMPTY":            "7",
	}), maps.Clone(texts))

	assert.Equal(t, 10*time.Second, wrapped.GetDuration("SHUTDOWN_TIMEOUT"))
	assert.Equal(t, 8080, wrapped.GetInt("HTTP_PORT"))
	assert.Equal(t, int64(8080), wrapped.GetInt64("HTTP_PORT"))
	assert.True(t, wrapped.GetBool("LOG_CALLER"))
	assert.Equal(t, 0.25, wrapped.GetFloat64("RATIO"))
	assert.Equal(t, []string{"a.example", "b.example", "c.example"}, wrapped.GetStringSlice("ORIGINS"))

	for key := range texts {
		assert.Equal(t, env.GetString(key), wrapped.GetString(key), key)
		assert.Equal(t, env.GetInt(key), wrapped.GetInt(key), key)
		assert.Equal(t, env.GetInt64(key), wrapped.GetInt64(key), key)
		assert.Equal(t, env.GetFloat64(key), wrapped.GetFloat64(key), key)
		assert.Equal(t, env.GetBool(key), wrapped.GetBool(key), key)
		assert.Equal(t, env.GetDuration(key), wrapped.GetDuration(key), key)
		assert.Equal(t, env.GetStringSlice(key), wrapped.GetStringSlice(key), key)
	}
}

// An override that does not parse gives the default and the same warning the
// environment value would, not the base's value.
func TestConfigWrapper_UnparsableStringOverrideWarnsLikeTheEnvironment(t *testing.T) {
	texts := map[string]any{"D": "30", "I": "ten", "I64": "99999999999999999999", "F": "1,5", "B": "yes"}

	read := func(cfg contract.Config) (values []any, warns []map[string]any) {
		rec := &warnRecorder{}
		AttachLogger(cfg, rec)
		values = []any{
			cfg.GetDuration("D"), cfg.GetInt("I"), cfg.GetInt64("I64"), cfg.GetFloat64("F"), cfg.GetBool("B"),
		}
		cfg.GetDuration("D") // warned once per key and value
		return values, rec.warns
	}

	envValues, envWarns := read(configWith(maps.Clone(texts)))
	require.Len(t, envWarns, 5)

	values, warns := read(NewConfigWrapper(configWith(map[string]any{
		"D": "5s", "I": "1", "I64": "2", "F": "3.5", "B": "true",
	}), maps.Clone(texts)))
	assert.Equal(t, envValues, values)
	assert.Equal(t, envWarns, warns)
}

// An override of another type is converted itself; the base is not consulted.
func TestConfigWrapper_OverrideOfAnotherTypeIsConverted(t *testing.T) {
	base := configWith(map[string]any{
		"TIMEOUT": "1m", "PORT": "3000", "ON": "false", "LIST": "base", "RATIO": "9",
	})
	rec := &warnRecorder{}
	AttachLogger(base, rec)

	wrapped := NewConfigWrapper(base, map[string]any{"TIMEOUT": 10 * time.Second})
	assert.Equal(t, "10s", wrapped.GetString("TIMEOUT"))
	assert.Equal(t, 10*time.Second, wrapped.GetDuration("TIMEOUT"))

	wrapped = NewConfigWrapper(base, map[string]any{"PORT": int32(8080), "ON": 1, "RATIO": float32(0.5)})
	assert.Equal(t, "8080", wrapped.GetString("PORT"))
	assert.Equal(t, 8080, wrapped.GetInt("PORT"))
	assert.Equal(t, int64(8080), wrapped.GetInt64("PORT"))
	assert.Equal(t, 8080.0, wrapped.GetFloat64("PORT"))
	assert.True(t, wrapped.GetBool("ON"))
	assert.Equal(t, 0.5, wrapped.GetFloat64("RATIO"))

	wrapped = NewConfigWrapper(base, map[string]any{"LIST": []any{"a", 2}})
	assert.Equal(t, []string{"a", "2"}, wrapped.GetStringSlice("LIST"))
	assert.Empty(t, rec.warns)

	// A number without a unit is no duration, as in the environment.
	wrapped = NewConfigWrapper(base, map[string]any{"TIMEOUT": 30})
	assert.Zero(t, wrapped.GetDuration("TIMEOUT"))
	require.Len(t, rec.warns, 1)
	assert.Equal(t, "TIMEOUT", rec.warns[0]["key"])
	assert.Equal(t, "30", rec.warns[0]["value"])
	assert.Equal(t, "duration", rec.warns[0]["type"])
}

// A base that is not this package's config has nowhere to log; the override
// still reads.
func TestConfigWrapper_StringOverrideOnAForeignBase(t *testing.T) {
	base := newMockConfig()
	base.Set("PORT", 3000)
	wrapped := NewConfigWrapper(base, map[string]any{"PORT": "8080", "BAD": "x"})
	assert.Equal(t, 8080, wrapped.GetInt("PORT"))
	assert.Zero(t, wrapped.GetInt("BAD"))
}

// A slice override reads as the text the environment would hold for it: the
// items separated by commas, which GetStringSlice splits back into the slice.
func TestConfigWrapper_SliceOverrideReadsAsCommaSeparatedText(t *testing.T) {
	w := NewConfigWrapper(New(), map[string]any{
		"HOSTS": []string{"a:6379", "b:6379"},
	})

	assert.Equal(t, "a:6379,b:6379", w.GetString("HOSTS"))
	assert.Equal(t, []string{"a:6379", "b:6379"}, w.GetStringSlice("HOSTS"))
}
