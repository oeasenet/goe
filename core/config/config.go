package config

import (
	"context"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"go.oease.dev/goe/v2/contract"
)

// config implements the Config interface
type config struct {
	mu sync.RWMutex
	// data holds what the env files, the environment and the sources supply;
	// Reload rebuilds it.
	data map[string]any
	// written holds the values written with Set. They read before data and
	// Reload leaves them alone.
	written map[string]any
	sources []contract.ConfigSource
	cache   map[string]any

	// Values that failed to parse, reported once each through logger (kept
	// pending until one is attached).
	warnMu  sync.Mutex
	warned  map[parseWarning]bool
	pending []parseWarning
	logger  contract.Logger
}

// New creates a new config instance
func New() contract.Config {
	c := &config{
		data:    make(map[string]any),
		sources: make([]contract.ConfigSource, 0),
		cache:   make(map[string]any),
	}

	// Load default env files
	c.loadEnvFiles(c.data)

	// Load system environment variables
	c.loadSystemEnv(c.data)

	return c
}

// loadEnvFiles loads environment files into data in order
func (c *config) loadEnvFiles(data map[string]any) {
	// Always load .env first if it exists
	c.loadEnvFile(data, ".env")

	// Then load .local.env which can override .env values
	c.loadEnvFile(data, ".local.env")

	// Load environment-specific file based on GOE_ENV
	env := os.Getenv("GOE_ENV")
	if env == "" {
		env = "dev"
	}

	envFile := fmt.Sprintf(".%s.env", env)
	c.loadEnvFile(data, envFile)
}

// loadEnvFile loads a single env file into data (see parseEnvFile for the
// format)
func (c *config) loadEnvFile(data map[string]any, filename string) {
	content, err := os.ReadFile(filename)
	if err != nil {
		return // File doesn't exist, skip
	}
	values, unbalanced := parseEnvFile(string(content))
	for _, kv := range values {
		data[kv[0]] = kv[1]
	}
	for _, key := range unbalanced {
		c.unbalancedQuotes(filename, key)
	}
}

// loadSystemEnv loads system environment variables into data
func (c *config) loadSystemEnv(data map[string]any) {
	for _, env := range os.Environ() {
		parts := strings.SplitN(env, "=", 2)
		if len(parts) == 2 {
			data[parts[0]] = parts[1]
		}
	}
}

// Get retrieves a configuration value by key
func (c *config) Get(key string) any {
	c.mu.RLock()
	// Check cache first
	if val, ok := c.cache[key]; ok {
		c.mu.RUnlock()
		return val
	}
	c.mu.RUnlock()

	// Acquire write lock to populate cache
	c.mu.Lock()
	defer c.mu.Unlock()

	// Double-check cache in case another goroutine populated it
	if cachedVal, exists := c.cache[key]; exists {
		return cachedVal
	}

	// Read under the write lock to avoid stale reads; a value written with
	// Set comes before the loaded one
	if val, ok := c.written[key]; ok {
		c.cache[key] = val
		return val
	}
	if val, ok := c.data[key]; ok {
		c.cache[key] = val
		return val
	}

	return nil
}

// GetString retrieves a string configuration value
func (c *config) GetString(key string) string {
	val := c.Get(key)
	if val == nil {
		return ""
	}

	switch v := val.(type) {
	case string:
		return v
	default:
		return fmt.Sprintf("%v", v)
	}
}

// GetInt retrieves an integer configuration value
func (c *config) GetInt(key string) int {
	return parseInt(key, c.GetString(key), c.parseFailed)
}

// GetInt64 retrieves an int64 configuration value
func (c *config) GetInt64(key string) int64 {
	return parseInt64(key, c.GetString(key), c.parseFailed)
}

// GetFloat64 retrieves a float64 configuration value
func (c *config) GetFloat64(key string) float64 {
	return parseFloat64(key, c.GetString(key), c.parseFailed)
}

// GetBool retrieves a boolean configuration value
func (c *config) GetBool(key string) bool {
	return parseBool(key, c.GetString(key), c.parseFailed)
}

// GetDuration retrieves a time.Duration configuration value
func (c *config) GetDuration(key string) time.Duration {
	return parseDuration(key, c.GetString(key), c.parseFailed)
}

// GetStringSlice retrieves a string slice configuration value
func (c *config) GetStringSlice(key string) []string {
	return parseStringSlice(c.GetString(key))
}

// GetStringMap retrieves a string map configuration value
func (c *config) GetStringMap(key string) map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()

	result := make(map[string]any)
	prefix := key + "."

	// Loaded values first, then the written ones over them
	for _, values := range []map[string]any{c.data, c.written} {
		for k, v := range values {
			if after, ok := strings.CutPrefix(k, prefix); ok {
				mapKey := after
				result[mapKey] = v
			}
		}
	}

	return result
}

// Set sets a configuration value. It takes precedence over the env files, the
// environment and the sources, and stays in place when they are reloaded.
func (c *config) Set(key string, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.written == nil {
		c.written = make(map[string]any)
	}
	c.written[key] = value
	delete(c.cache, key) // Invalidate cache
}

// Has checks if a configuration key exists
func (c *config) Has(key string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if _, ok := c.written[key]; ok {
		return true
	}
	_, ok := c.data[key]
	return ok
}

// All returns all configuration values
func (c *config) All() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()

	result := make(map[string]any)
	maps.Copy(result, c.data)
	maps.Copy(result, c.written)

	return result
}

// Reload reads the env files, the environment and the sources again. Values
// written with Set are kept. When a source fails, the error is returned and
// the configuration stays as it was before the call.
func (c *config) Reload() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Build the new data to the side; it replaces the current data only once
	// every source has loaded
	data := make(map[string]any)

	// Env files first (.env, then .local.env, then .{GOE_ENV}.env)
	c.loadEnvFiles(data)

	// The environment over the env files
	c.loadSystemEnv(data)

	// Custom sources last, over both
	for _, source := range c.sources {
		loaded, err := source.Load()
		if err != nil {
			return err
		}

		maps.Copy(data, loaded)
	}

	c.data = data
	c.cache = make(map[string]any)

	return nil
}

// AddSource adds a configuration source
func (c *config) AddSource(source contract.ConfigSource) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.sources = append(c.sources, source)
}

// Module represents the config module for Fx
type Module struct {
	config   contract.Config
	stopChan chan struct{} // Used to signal goroutine shutdown
}

// NewModule creates a new config module
func NewModule() *Module {
	return &Module{
		config: New(),
	}
}

// Name returns the module name
func (m *Module) Name() string {
	return "config"
}

// OnStart is called when the module starts
func (m *Module) OnStart(ctx context.Context) error {
	// Initialize stop channel
	m.stopChan = make(chan struct{})
	// Watch for env file changes
	go m.watchEnvFiles()
	return nil
}

// OnStop is called when the module stops
func (m *Module) OnStop(ctx context.Context) error {
	// Signal the watcher goroutine to stop
	if m.stopChan != nil {
		close(m.stopChan)
	}
	return nil
}

// watchEnvFiles watches for changes in env files
func (m *Module) watchEnvFiles() {
	// Simple file watching implementation
	// In production, use fsnotify or similar
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopChan:
			return
		case <-ticker.C:
			_ = m.config.Reload()
		}
	}
}

// Provide returns the config instance for Fx
func (m *Module) Provide() contract.Config {
	return m.config
}

// ValidateConfig validates the config module configuration
func (m *Module) ValidateConfig() error {
	// Config module has no required configuration
	// It loads from environment files and variables
	return nil
}
