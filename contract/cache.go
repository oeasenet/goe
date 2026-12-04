package contract

import "time"

// Cache defines the caching interface
type Cache interface {
	// Get retrieves a value from cache and binds it to the provided pointer
	// The value parameter must be a pointer to the type you want to retrieve
	// Returns nil if the key doesn't exist (no error)
	// Returns an error only if value is not a pointer or if unmarshaling fails
	Get(key string, value any) error

	// GetWithDefault retrieves a value from cache or sets a default if not found
	// The value parameter must be a pointer to the type you want to retrieve
	// If the key doesn't exist, the default value is assigned to the pointer,
	// converted to its type where that keeps the value (an untyped 0 for an
	// int64); a nil default leaves the zero value
	// Returns an error if value is not a pointer, if unmarshaling fails, or if
	// the default cannot be used for the pointer's type
	GetWithDefault(key string, value any, defaultValue any) error

	// Set stores a value in cache with TTL
	// A ttl of 0 uses the module's configured default TTL when one is set
	// (CACHE_TTL / cache.WithTTL), otherwise the value never expires
	Set(key string, value any, ttl time.Duration) error

	// Forever stores a value in cache forever
	Forever(key string, value any) error

	// Forget removes a value from cache
	Forget(key string) error

	// Flush removes all values from cache. On the redis driver with a key
	// prefix it removes this cache's keys only; without a prefix it empties
	// the Redis database, whatever else that holds
	Flush() error

	// Has checks if a key exists in cache
	Has(key string) bool

	// Remember gets a value from cache or computes it
	// The value parameter must be a pointer to the type you want to retrieve
	// A ttl of 0 uses the module's configured default TTL when one is set
	// Returns an error only if value is not a pointer, callback fails, or unmarshaling fails
	Remember(key string, value any, ttl time.Duration, callback func() (any, error)) error

	// RememberForever gets a value from cache or computes it forever
	// The value parameter must be a pointer to the type you want to retrieve
	// Returns an error only if value is not a pointer, callback fails, or unmarshaling fails
	RememberForever(key string, value any, callback func() (any, error)) error

	// Pull retrieves and removes a value from cache
	// The value parameter must be a pointer to the type you want to retrieve
	// Returns nil if the key doesn't exist (no error)
	// With a store implementing AtomicCacheStore the get-and-delete is one
	// server-side step, atomic across processes (the key is consumed even if
	// unmarshaling fails); otherwise it is atomic within this process only
	Pull(key string, value any) error

	// Add stores a value only if key doesn't exist
	// A ttl of 0 uses the module's configured default TTL when one is set
	// With a store implementing AtomicCacheStore the check-and-set is one
	// server-side step, atomic across processes; otherwise it is atomic
	// within this process only
	Add(key string, value any, ttl time.Duration) error

	// Increment atomically adds the delta (default 1) to the integer at key
	// and returns the new value; a missing key counts as 0. With a store
	// implementing AtomicCacheStore the operation is one server-side command,
	// atomic across processes, and an existing key's expiration is left
	// untouched — a counter seeded with Add(key, 0, window) expires with its
	// window. Otherwise it is emulated under a process-local lock and the
	// stored counter never expires
	Increment(key string, value ...int64) (int64, error)

	// Decrement decrements an integer value; it is Increment with a negated
	// delta and shares its atomicity and expiration semantics
	Decrement(key string, value ...int64) (int64, error)

	// Store returns the underlying cache store
	Store() CacheStore

	// GetPrefix returns the cache key prefix
	GetPrefix() string
}

// CacheStore represents a cache storage backend (compatible with Fiber's Storage interface)
type CacheStore interface {
	// Get gets the value for the given key.
	// `nil, nil` is returned when the key does not exist
	Get(key string) ([]byte, error)

	// Set stores the given value for the given key along
	// with an expiration value, 0 means no expiration.
	// Empty key or value will be ignored without an error.
	Set(key string, val []byte, exp time.Duration) error

	// Delete deletes the value for the given key.
	// It returns no error if the storage does not contain the key,
	Delete(key string) error

	// Reset resets the storage and delete all keys.
	Reset() error

	// Close closes the storage and will stop any running garbage
	// collectors and open connections.
	Close() error
}

// AtomicCacheStore is an optional capability interface for CacheStore
// implementations whose backend can execute the cache's compound operations
// server-side, in a single step that stays atomic across processes.
//
// When the configured store implements it, the Cache built on top routes
// Increment/Decrement, Add and Pull through these methods instead of the
// default lock-emulated read-modify-write, which is atomic only within one
// process. The builtin Redis driver implements it (INCRBY, SET NX, GETDEL);
// custom drivers registered through cache.WithCustomDriver opt in by simply
// implementing the methods on their store.
type AtomicCacheStore interface {
	// Increment atomically adds delta (which may be negative) to the integer
	// stored at key and returns the new value. A missing key counts as 0 and
	// the key it creates never expires; an existing key's expiration is left
	// untouched. It fails when the current value is not an integer.
	Increment(key string, delta int64) (int64, error)

	// SetIfNotExists stores val for key only when the key does not already
	// exist, reporting whether it stored. An exp of 0 means no expiration.
	SetIfNotExists(key string, val []byte, exp time.Duration) (bool, error)

	// GetDelete retrieves the value for key and deletes it in the same
	// atomic step. `nil, nil` is returned when the key does not exist.
	GetDelete(key string) ([]byte, error)
}

// CacheStoreFactory creates cache store instances. Custom backends register
// a factory through cache.WithCustomDriver and are selected with
// CACHE_DRIVER / cache.WithDriver like any builtin.
type CacheStoreFactory func(config Config) (CacheStore, error)
