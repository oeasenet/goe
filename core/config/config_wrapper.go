package config

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.oease.dev/goe/v2/contract"
)

// ConfigWrapper wraps a base configuration and allows overriding specific values
type ConfigWrapper struct {
	base      contract.Config
	overrides map[string]any
	mu        sync.RWMutex
}

// NewConfigWrapper creates a new configuration wrapper with overrides
func NewConfigWrapper(base contract.Config, overrides map[string]any) contract.Config {
	if overrides == nil {
		overrides = make(map[string]any)
	}

	return &ConfigWrapper{
		base:      base,
		overrides: overrides,
	}
}

// Get retrieves a configuration value by key, checking overrides first
func (w *ConfigWrapper) Get(key string) any {
	w.mu.RLock()
	defer w.mu.RUnlock()

	// Check overrides first
	if value, exists := w.overrides[key]; exists {
		return value
	}

	// Fall back to base config
	return w.base.Get(key)
}

// lookup returns the value for key and whether it comes from an override.
func (w *ConfigWrapper) lookup(key string) (val any, overridden bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	if value, exists := w.overrides[key]; exists {
		return value, true
	}
	return w.base.Get(key), false
}

// overrideText renders an override as the text the environment would hold for
// it, which the typed getters then parse as they parse the environment.
func overrideText(val any) string {
	switch v := val.(type) {
	case string:
		return v
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case []string:
		return strings.Join(v, ",")
	default:
		return fmt.Sprintf("%v", v)
	}
}

// parseFailed reports an override that does not parse where the base config
// reports its own values. A base that is not this package's config has no
// logger to report to.
func (w *ConfigWrapper) parseFailed(key, value, kind string) {
	switch base := w.base.(type) {
	case *config:
		base.parseFailed(key, value, kind)
	case *ConfigWrapper:
		base.parseFailed(key, value, kind)
	}
}

// GetString retrieves a string configuration value. An override of any type
// reads as its text.
func (w *ConfigWrapper) GetString(key string) string {
	val, overridden := w.lookup(key)
	if val == nil {
		return ""
	}

	switch val.(type) {
	case string, int, int64, float64, bool:
		return overrideText(val)
	}
	if overridden {
		return overrideText(val)
	}
	return w.base.GetString(key)
}

// GetInt retrieves an integer configuration value. An override that is not a
// number is parsed from its text, as the environment value would be.
func (w *ConfigWrapper) GetInt(key string) int {
	val, overridden := w.lookup(key)
	if val == nil {
		return w.base.GetInt(key)
	}

	switch v := val.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	if overridden {
		return parseInt(key, overrideText(val), w.parseFailed)
	}
	return w.base.GetInt(key)
}

// GetInt64 retrieves an int64 configuration value. An override that is not a
// number is parsed from its text, as the environment value would be.
func (w *ConfigWrapper) GetInt64(key string) int64 {
	val, overridden := w.lookup(key)
	if val == nil {
		return w.base.GetInt64(key)
	}

	switch v := val.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	}
	if overridden {
		return parseInt64(key, overrideText(val), w.parseFailed)
	}
	return w.base.GetInt64(key)
}

// GetFloat64 retrieves a float64 configuration value. An override that is not
// a number is parsed from its text, as the environment value would be.
func (w *ConfigWrapper) GetFloat64(key string) float64 {
	val, overridden := w.lookup(key)
	if val == nil {
		return w.base.GetFloat64(key)
	}

	switch v := val.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	if overridden {
		return parseFloat64(key, overrideText(val), w.parseFailed)
	}
	return w.base.GetFloat64(key)
}

// GetBool retrieves a boolean configuration value. An override that is not a
// bool is parsed from its text, as the environment value would be.
func (w *ConfigWrapper) GetBool(key string) bool {
	val, overridden := w.lookup(key)
	if val == nil {
		return w.base.GetBool(key)
	}

	if v, ok := val.(bool); ok {
		return v
	}
	if overridden {
		return parseBool(key, overrideText(val), w.parseFailed)
	}
	return w.base.GetBool(key)
}

// GetDuration retrieves a time.Duration configuration value. An override that
// is not a time.Duration is parsed from its text, as the environment value
// would be: "10s" is ten seconds, and a bare number is not a duration.
func (w *ConfigWrapper) GetDuration(key string) time.Duration {
	val, overridden := w.lookup(key)
	if val == nil {
		return w.base.GetDuration(key)
	}

	if v, ok := val.(time.Duration); ok {
		return v
	}
	if overridden {
		return parseDuration(key, overrideText(val), w.parseFailed)
	}
	return w.base.GetDuration(key)
}

// GetStringSlice retrieves a string slice configuration value. An override
// that is not a slice is split at commas, as the environment value would be.
func (w *ConfigWrapper) GetStringSlice(key string) []string {
	val, overridden := w.lookup(key)
	if val == nil {
		return w.base.GetStringSlice(key)
	}

	if v, ok := val.([]string); ok {
		return v
	}
	if !overridden {
		return w.base.GetStringSlice(key)
	}
	if items, ok := val.([]any); ok {
		result := make([]string, 0, len(items))
		for _, item := range items {
			result = append(result, overrideText(item))
		}
		return result
	}
	return parseStringSlice(overrideText(val))
}

// GetStringMap retrieves a string map configuration value
func (w *ConfigWrapper) GetStringMap(key string) map[string]any {
	val := w.Get(key)
	if val == nil {
		return w.base.GetStringMap(key)
	}

	switch v := val.(type) {
	case map[string]any:
		return v
	default:
		return w.base.GetStringMap(key)
	}
}

// Set sets a configuration value in the overrides
func (w *ConfigWrapper) Set(key string, value any) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.overrides[key] = value
}

// Has checks if a configuration key exists in overrides or base config
func (w *ConfigWrapper) Has(key string) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()

	// Check overrides first
	if _, exists := w.overrides[key]; exists {
		return true
	}

	// Fall back to base config
	return w.base.Has(key)
}

// All returns all configuration values merged from base and overrides
func (w *ConfigWrapper) All() map[string]any {
	w.mu.RLock()
	defer w.mu.RUnlock()

	// Start with base config
	result := w.base.All()

	// Apply overrides
	maps.Copy(result, w.overrides)

	return result
}

// Reload reloads the base configuration
func (w *ConfigWrapper) Reload() error {
	return w.base.Reload()
}

// SetOverride sets a specific override value
func (w *ConfigWrapper) SetOverride(key string, value any) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.overrides[key] = value
}

// GetOverrides returns a copy of the current overrides
func (w *ConfigWrapper) GetOverrides() map[string]any {
	w.mu.RLock()
	defer w.mu.RUnlock()

	result := make(map[string]any)
	maps.Copy(result, w.overrides)
	return result
}
