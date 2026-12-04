package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sync"
	"time"

	"go.oease.dev/goe/v2/contract"
	"golang.org/x/sync/singleflight"
)

// cache implements the Cache interface
type cache struct {
	store      contract.CacheStore
	atomic     contract.AtomicCacheStore // non-nil when store supports native atomic ops
	prefix     string
	defaultTTL time.Duration
	mu         sync.RWMutex
	sfg        singleflight.Group
}

// New creates a new cache instance with a given store.
//
// defaultTTL is applied whenever a caller passes ttl == 0 to Set, Add or
// Remember; a zero defaultTTL disables the default, keeping ttl == 0 as
// "no expiration". Forever and RememberForever always store without
// expiration regardless of the default.
func New(store contract.CacheStore, prefix string, defaultTTL time.Duration) contract.Cache {
	c := &cache{
		store:      store,
		prefix:     prefix,
		defaultTTL: defaultTTL,
	}
	// Stores that carry the optional capability get the compound operations
	// (Increment/Decrement, Add, Pull) executed natively by the backend,
	// making them atomic across processes instead of per-process.
	c.atomic, _ = store.(contract.AtomicCacheStore)
	return c
}

// resolveTTL maps the caller's ttl to the effective expiration: 0 means the
// configured default when there is one, otherwise no expiration.
func (c *cache) resolveTTL(ttl time.Duration) time.Duration {
	if ttl == 0 {
		return c.defaultTTL
	}
	return ttl
}

// Get retrieves a value from cache and binds it to the provided pointer
func (c *cache) Get(key string, value any) error {
	// Validate that value is a pointer
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("value must be a non-nil pointer")
	}

	c.mu.RLock()
	defer c.mu.RUnlock()

	data, err := c.store.Get(c.prefixKey(key))
	if err != nil {
		return err
	}
	if data == nil {
		// Cache miss is not an error, just return nil
		return nil
	}

	return json.Unmarshal(data, value)
}

// GetWithDefault retrieves a value from cache or sets a default if not found.
//
// The default does not have to be of the destination's exact type: a value
// that Go would convert without changing its meaning is converted, so an
// untyped constant works for any numeric destination (GetWithDefault(key,
// &i64, 0)). A default that cannot become the destination's type, or that
// would lose information on the way — a number that overflows it, a fraction
// into an integer, an integer into a string — is reported as an error and the
// destination is left untouched. A nil default stands for the destination's
// zero value.
func (c *cache) GetWithDefault(key string, value any, defaultValue any) error {
	// Validate that value is a pointer
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("value must be a non-nil pointer")
	}

	c.mu.RLock()
	data, err := c.store.Get(c.prefixKey(key))
	c.mu.RUnlock()

	if err != nil {
		return err
	}
	if data == nil {
		// Cache miss - use the default value
		return assignDefault(rv.Elem(), defaultValue)
	}

	return json.Unmarshal(data, value)
}

// assignDefault stores defaultValue in dst, converting it when its type is
// not the destination's. reflect.Value.Set panics on a type mismatch and on
// the zero Value a nil interface produces, so both are handled here.
func assignDefault(dst reflect.Value, defaultValue any) error {
	if defaultValue == nil {
		dst.SetZero()
		return nil
	}

	src := reflect.ValueOf(defaultValue)
	if src.Type().AssignableTo(dst.Type()) {
		dst.Set(src)
		return nil
	}

	if !src.CanConvert(dst.Type()) || !convertsFaithfully(src, dst.Type()) {
		return fmt.Errorf("default value %v of type %s cannot be used for a destination of type %s",
			defaultValue, src.Type(), dst.Type())
	}

	dst.Set(src.Convert(dst.Type()))
	return nil
}

// convertsFaithfully reports whether converting src to dst keeps the value's
// meaning. Go's conversion rules allow three that do not: an integer becomes
// the string holding that code point, an out-of-range number wraps around,
// and a float loses its fraction on the way to an integer.
func convertsFaithfully(src reflect.Value, dst reflect.Type) bool {
	const (
		signed = iota + 1
		unsigned
		float
	)
	class := func(k reflect.Kind) int {
		switch k {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return signed
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			return unsigned
		case reflect.Float32, reflect.Float64:
			return float
		}
		return 0
	}

	from, to := class(src.Kind()), class(dst.Kind())
	if from == 0 {
		return true
	}
	if dst.Kind() == reflect.String {
		return false
	}

	switch to {
	case signed:
		switch from {
		case signed:
			return !dst.OverflowInt(src.Int())
		case unsigned:
			return src.Uint() <= math.MaxInt64 && !dst.OverflowInt(int64(src.Uint()))
		default:
			f := src.Float()
			// The bounds are exact in float64: -2^63 and 2^63.
			return f == math.Trunc(f) && f >= math.MinInt64 && f < math.MaxInt64 &&
				!dst.OverflowInt(int64(f))
		}
	case unsigned:
		switch from {
		case signed:
			return src.Int() >= 0 && !dst.OverflowUint(uint64(src.Int()))
		case unsigned:
			return !dst.OverflowUint(src.Uint())
		default:
			f := src.Float()
			return f == math.Trunc(f) && f >= 0 && f < math.MaxUint64 &&
				!dst.OverflowUint(uint64(f))
		}
	case float:
		if from == float {
			return !dst.OverflowFloat(src.Float())
		}
	}
	return true
}

// Set stores a value in cache with TTL. A ttl of 0 uses the configured
// default TTL when there is one, otherwise the value never expires.
func (c *cache) Set(key string, value any, ttl time.Duration) error {
	return c.set(key, value, c.resolveTTL(ttl))
}

// set stores a value with the expiration exactly as given, bypassing the
// default-TTL resolution so Forever can always store without expiration.
func (c *cache) set(key string, value any, exp time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	data, err := json.Marshal(value)
	if err != nil {
		return err
	}

	return c.store.Set(c.prefixKey(key), data, exp)
}

// Forever stores a value in cache forever
func (c *cache) Forever(key string, value any) error {
	return c.set(key, value, 0)
}

// Forget removes a value from cache
func (c *cache) Forget(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.store.Delete(c.prefixKey(key))
}

// prefixResetter is an optional capability of a store whose backend is shared
// with other data: it deletes the keys that start with prefix and nothing
// else. The builtin redis store implements it.
type prefixResetter interface {
	resetPrefix(prefix string) error
}

// Flush removes all values from cache.
//
// A cache with a key prefix owns only the keys under that prefix. On a store
// that can delete by prefix — the redis driver — Flush deletes exactly those
// and leaves the rest of the backend alone. Without a prefix, and on every
// other store, the cache is taken to own the whole store and Flush resets it:
// on redis that is FLUSHDB, which empties the selected database, whatever
// else it holds.
func (c *cache) Flush() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.prefix != "" {
		if scoped, ok := c.store.(prefixResetter); ok {
			// prefixKey("") is the prefix as every key carries it,
			// separator included.
			return scoped.resetPrefix(c.prefixKey(""))
		}
	}

	return c.store.Reset()
}

// Has checks if a key exists in cache
func (c *cache) Has(key string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, err := c.store.Get(c.prefixKey(key))
	return err == nil && data != nil
}

// Remember gets a value from cache or computes it.
// Concurrent calls for the same key are deduplicated via singleflight
// so the callback executes at most once per cache miss, preventing stampedes.
// A ttl of 0 uses the configured default TTL when there is one, otherwise
// the computed value never expires.
func (c *cache) Remember(key string, value any, ttl time.Duration, callback func() (any, error)) error {
	return c.remember(key, value, c.resolveTTL(ttl), callback)
}

// remember implements Remember with the expiration exactly as given,
// bypassing the default-TTL resolution so RememberForever can always store
// without expiration.
func (c *cache) remember(key string, value any, exp time.Duration, callback func() (any, error)) error {
	// Validate that value is a pointer
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("value must be a non-nil pointer")
	}

	c.mu.RLock()
	data, err := c.store.Get(c.prefixKey(key))
	c.mu.RUnlock()

	if err != nil {
		return err
	}
	if data != nil {
		// Cache hit - unmarshal and return
		return json.Unmarshal(data, value)
	}

	// Cache miss - use singleflight to deduplicate concurrent callbacks
	result, err, _ := c.sfg.Do(c.prefixKey(key), func() (any, error) {
		// Double-check cache inside singleflight (another goroutine may have populated it)
		c.mu.RLock()
		data, err := c.store.Get(c.prefixKey(key))
		c.mu.RUnlock()
		if err != nil {
			return nil, err
		}
		if data != nil {
			return data, nil
		}

		// Compute the value
		computedValue, err := callback()
		if err != nil {
			return nil, err
		}

		// Marshal to store in cache
		computedData, err := json.Marshal(computedValue)
		if err != nil {
			return nil, err
		}

		// Store in cache
		c.mu.Lock()
		storeErr := c.store.Set(c.prefixKey(key), computedData, exp)
		c.mu.Unlock()
		if storeErr != nil {
			return nil, storeErr
		}

		return computedData, nil
	})
	if err != nil {
		return err
	}

	// Unmarshal the result (either from cache or freshly computed)
	return json.Unmarshal(result.([]byte), value)
}

// RememberForever gets a value from cache or computes it forever
func (c *cache) RememberForever(key string, value any, callback func() (any, error)) error {
	return c.remember(key, value, 0, callback)
}

// Pull retrieves and removes a value from cache. On a native atomic store
// the get-and-delete is one server-side step shared across processes; on
// other stores it is TOCTOU-safe within this process only.
func (c *cache) Pull(key string, value any) error {
	// Validate that value is a pointer
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return errors.New("value must be a non-nil pointer")
	}

	// A store with native atomic support retrieves and deletes in one
	// server-side step (atomic across processes). Note the key is consumed
	// even when unmarshaling the returned bytes fails.
	if c.atomic != nil {
		data, err := c.atomic.GetDelete(c.prefixKey(key))
		if err != nil {
			return err
		}
		if data == nil {
			// Cache miss is not an error, just return nil
			return nil
		}
		return json.Unmarshal(data, value)
	}

	// Emulated path: exclusive lock for the entire get-then-delete operation
	// to prevent TOCTOU race conditions within this process.
	c.mu.Lock()
	defer c.mu.Unlock()

	data, err := c.store.Get(c.prefixKey(key))
	if err != nil {
		return err
	}
	if data == nil {
		// Cache miss is not an error, just return nil
		return nil
	}

	// Unmarshal the value
	err = json.Unmarshal(data, value)
	if err != nil {
		return err
	}

	// Remove the key after successful retrieval (under same lock)
	_ = c.store.Delete(c.prefixKey(key))

	return nil
}

// ErrKeyExists is returned by Add when the key is already present. Its text is
// the one Add has always returned, so code matching on it keeps working; use
// errors.Is instead.
var ErrKeyExists = errors.New("key already exists")

// Add stores a value only if key doesn't exist. On a native atomic store the
// check-and-set is one server-side step shared across processes; on other
// stores it is atomic within this process only.
// A ttl of 0 uses the configured default TTL when there is one, otherwise
// the value never expires.
func (c *cache) Add(key string, value any, ttl time.Duration) error {
	// A store with native atomic support performs the check-and-set
	// server-side (atomic across processes); no local locking needed.
	if c.atomic != nil {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		stored, err := c.atomic.SetIfNotExists(c.prefixKey(key), data, c.resolveTTL(ttl))
		if err != nil {
			return err
		}
		if !stored {
			return ErrKeyExists
		}
		return nil
	}

	// Emulated path: atomic within this process only.
	c.mu.Lock()
	defer c.mu.Unlock()

	// Check if key exists under the lock
	data, err := c.store.Get(c.prefixKey(key))
	if err != nil {
		return err
	}
	if data != nil {
		return ErrKeyExists
	}

	// Key doesn't exist, set it atomically
	marshaledData, err := json.Marshal(value)
	if err != nil {
		return err
	}

	return c.store.Set(c.prefixKey(key), marshaledData, c.resolveTTL(ttl))
}

// Increment increments an integer value. On a native atomic store the
// operation is one server-side command shared across processes, leaving an
// existing key's expiration untouched; on other stores it is a
// read-modify-write under a process-local lock and the counter never expires.
func (c *cache) Increment(key string, value ...int64) (int64, error) {
	increment := int64(1)
	if len(value) > 0 {
		increment = value[0]
	}

	// A store with native atomic support executes the whole operation
	// server-side (atomic across processes) and keeps an existing key's
	// expiration untouched; no local locking needed.
	if c.atomic != nil {
		return c.atomic.Increment(c.prefixKey(key), increment)
	}

	// Emulated path: exclusive lock for the entire read-modify-write
	// operation, atomic within this process only.
	c.mu.Lock()
	defer c.mu.Unlock()

	data, err := c.store.Get(c.prefixKey(key))
	if err != nil {
		return 0, err
	}

	var current int64
	if data == nil {
		// Key doesn't exist, start from 0
		current = 0
	} else {
		// Try to unmarshal as different numeric types
		if err := json.Unmarshal(data, &current); err != nil {
			// Try as float64
			var floatVal float64
			if err2 := json.Unmarshal(data, &floatVal); err2 == nil {
				current = int64(floatVal)
			} else {
				// Try as int
				var intVal int
				if err3 := json.Unmarshal(data, &intVal); err3 == nil {
					current = int64(intVal)
				} else {
					return 0, fmt.Errorf("value is not a number")
				}
			}
		}
	}

	// Increment
	newValue := current + increment

	// Store back (directly to avoid re-acquiring lock).
	// Note: TTL is set to 0 (no expiration) because CacheStore does not expose
	// a method to query the current key's TTL. Stores with native atomic
	// support (contract.AtomicCacheStore) preserve the key's expiration
	// instead of taking this path.
	marshaledData, err := json.Marshal(newValue)
	if err != nil {
		return 0, err
	}

	if err := c.store.Set(c.prefixKey(key), marshaledData, 0); err != nil {
		return 0, err
	}

	return newValue, nil
}

// Decrement decrements an integer value
func (c *cache) Decrement(key string, value ...int64) (int64, error) {
	decrement := int64(1)
	if len(value) > 0 {
		decrement = value[0]
	}

	return c.Increment(key, -decrement)
}

// Store returns the underlying cache store
func (c *cache) Store() contract.CacheStore {
	return c.store
}

// GetPrefix returns the cache key prefix
func (c *cache) GetPrefix() string {
	return c.prefix
}

// prefixKey adds prefix to the key
func (c *cache) prefixKey(key string) string {
	if c.prefix == "" {
		return key
	}
	return fmt.Sprintf("%s:%s", c.prefix, key)
}
