package cache

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// MockCacheStore implements contract.CacheStore for testing
type MockCacheStore struct {
	mock.Mock
}

func (m *MockCacheStore) Get(key string) ([]byte, error) {
	args := m.Called(key)
	return args.Get(0).([]byte), args.Error(1)
}

func (m *MockCacheStore) Set(key string, val []byte, exp time.Duration) error {
	args := m.Called(key, val, exp)
	return args.Error(0)
}

func (m *MockCacheStore) Delete(key string) error {
	args := m.Called(key)
	return args.Error(0)
}

func (m *MockCacheStore) Reset() error {
	args := m.Called()
	return args.Error(0)
}

func (m *MockCacheStore) Close() error {
	args := m.Called()
	return args.Error(0)
}

// MockConfig implements contract.Config for testing
type MockConfig struct {
	mock.Mock
}

func (m *MockConfig) Get(key string) any {
	args := m.Called(key)
	return args.Get(0)
}

func (m *MockConfig) GetString(key string) string {
	args := m.Called(key)
	return args.String(0)
}

func (m *MockConfig) GetInt(key string) int {
	args := m.Called(key)
	return args.Int(0)
}

func (m *MockConfig) GetBool(key string) bool {
	args := m.Called(key)
	return args.Bool(0)
}

func (m *MockConfig) GetFloat64(key string) float64 {
	args := m.Called(key)
	return args.Get(0).(float64)
}

func (m *MockConfig) GetDuration(key string) time.Duration {
	args := m.Called(key)
	return args.Get(0).(time.Duration)
}

func (m *MockConfig) GetStringSlice(key string) []string {
	args := m.Called(key)
	return args.Get(0).([]string)
}

func (m *MockConfig) GetStringMap(key string) map[string]any {
	args := m.Called(key)
	return args.Get(0).(map[string]any)
}

func (m *MockConfig) GetStringMapString(key string) map[string]string {
	args := m.Called(key)
	return args.Get(0).(map[string]string)
}

func (m *MockConfig) GetTime(key string) time.Time {
	args := m.Called(key)
	return args.Get(0).(time.Time)
}

func (m *MockConfig) Set(key string, value any) {
	m.Called(key, value)
}

func (m *MockConfig) IsSet(key string) bool {
	args := m.Called(key)
	return args.Bool(0)
}

func (m *MockConfig) All() map[string]any {
	args := m.Called()
	return args.Get(0).(map[string]any)
}

func (m *MockConfig) Has(key string) bool {
	args := m.Called(key)
	return args.Bool(0)
}

// Tests
func TestNew(t *testing.T) {
	store := &MockCacheStore{}
	prefix := "test"
	cache := New(store, prefix, 0)

	assert.NotNil(t, cache)
	assert.Equal(t, store, cache.Store())
	assert.Equal(t, prefix, cache.GetPrefix())
}

func TestCache_Get(t *testing.T) {
	t.Run("successful get string", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		jsonValue := []byte(`"hello"`)
		store.On("Get", "test:key").Return(jsonValue, nil)

		var value string
		err := cache.Get("key", &value)
		assert.NoError(t, err)
		assert.Equal(t, "hello", value)

		store.AssertExpectations(t)
	})

	t.Run("successful get struct", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		type testStruct struct {
			Name string `json:"name"`
			Age  int    `json:"age"`
		}
		jsonValue := []byte(`{"name":"John","age":30}`)
		store.On("Get", "test:key").Return(jsonValue, nil)

		var value testStruct
		err := cache.Get("key", &value)
		assert.NoError(t, err)
		assert.Equal(t, "John", value.Name)
		assert.Equal(t, 30, value.Age)

		store.AssertExpectations(t)
	})

	t.Run("key not found", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), nil)

		var value string
		err := cache.Get("key", &value)
		assert.NoError(t, err)     // Cache miss is not an error
		assert.Equal(t, "", value) // Should remain zero value

		store.AssertExpectations(t)
	})

	t.Run("store error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), errors.New("store error"))

		var value string
		err := cache.Get("key", &value)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "store error")

		store.AssertExpectations(t)
	})

	t.Run("unmarshal error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte("invalid json"), nil)

		var value string
		err := cache.Get("key", &value)
		assert.Error(t, err)

		store.AssertExpectations(t)
	})

	t.Run("non-pointer value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)

		var value string
		err := cache.Get("key", value) // Not a pointer
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "value must be a non-nil pointer")

		store.AssertExpectations(t)
	})

	t.Run("nil pointer value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)

		var value *string
		err := cache.Get("key", value) // Nil pointer
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "value must be a non-nil pointer")

		store.AssertExpectations(t)
	})
}

func TestCache_GetWithDefault(t *testing.T) {
	t.Run("key exists", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		jsonValue := []byte(`"cached"`)
		store.On("Get", "test:key").Return(jsonValue, nil)

		var value string
		err := cache.GetWithDefault("key", &value, "default")
		assert.NoError(t, err)
		assert.Equal(t, "cached", value)

		store.AssertExpectations(t)
	})

	t.Run("key not found - use default", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), nil)

		var value string
		err := cache.GetWithDefault("key", &value, "default")
		assert.NoError(t, err)
		assert.Equal(t, "default", value)

		store.AssertExpectations(t)
	})

	t.Run("store error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), errors.New("store error"))

		var value string
		err := cache.GetWithDefault("key", &value, "default")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "store error")

		store.AssertExpectations(t)
	})

	t.Run("non-pointer value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)

		var value string
		err := cache.GetWithDefault("key", value, "default") // Not a pointer
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "value must be a non-nil pointer")

		store.AssertExpectations(t)
	})
}

// TestCache_GetWithDefault_DefaultOfAnotherType guards a panic: the default was
// assigned with reflection and no type check, so the everyday call
// GetWithDefault(key, &i64, 0) — an untyped 0 is an int — took the process
// down with "value of type int is not assignable to type int64".
func TestCache_GetWithDefault_DefaultOfAnotherType(t *testing.T) {
	// A store that never holds anything: every call takes the default branch.
	c := New(&inMemoryStore{data: map[string][]byte{}}, "test", 0)

	t.Run("untyped integer into int64", func(t *testing.T) {
		var n int64
		require.NotPanics(t, func() {
			require.NoError(t, c.GetWithDefault("n", &n, 7))
		})
		assert.Equal(t, int64(7), n)
	})

	t.Run("untyped float into float32", func(t *testing.T) {
		var f float32
		require.NotPanics(t, func() {
			require.NoError(t, c.GetWithDefault("f", &f, 1.5))
		})
		assert.Equal(t, float32(1.5), f)
	})

	t.Run("integer into a named duration", func(t *testing.T) {
		var d time.Duration
		require.NotPanics(t, func() {
			require.NoError(t, c.GetWithDefault("d", &d, 5))
		})
		assert.Equal(t, time.Duration(5), d)
	})

	t.Run("string into a byte slice", func(t *testing.T) {
		var b []byte
		require.NotPanics(t, func() {
			require.NoError(t, c.GetWithDefault("b", &b, "abc"))
		})
		assert.Equal(t, []byte("abc"), b)
	})

	t.Run("any destination takes the default as it is", func(t *testing.T) {
		var v any
		require.NoError(t, c.GetWithDefault("v", &v, 7))
		assert.Equal(t, 7, v)
	})
}

// TestCache_GetWithDefault_UnusableDefaultIsAnError covers the defaults that
// cannot become the destination's type without changing their meaning. Each
// used to panic; none may be converted silently either.
func TestCache_GetWithDefault_UnusableDefaultIsAnError(t *testing.T) {
	c := New(&inMemoryStore{data: map[string][]byte{}}, "test", 0)

	t.Run("string into an int", func(t *testing.T) {
		n := 42
		var err error
		require.NotPanics(t, func() { err = c.GetWithDefault("n", &n, "seven") })
		require.Error(t, err)
		assert.Contains(t, err.Error(), "string")
		assert.Contains(t, err.Error(), "int")
		assert.Equal(t, 42, n, "a rejected default must leave the destination alone")
	})

	t.Run("integer into a string is not a rune conversion", func(t *testing.T) {
		var s string
		var err error
		require.NotPanics(t, func() { err = c.GetWithDefault("s", &s, 65) })
		require.Error(t, err)
		assert.Empty(t, s)
	})

	t.Run("integer that overflows the destination", func(t *testing.T) {
		var n int8
		var err error
		require.NotPanics(t, func() { err = c.GetWithDefault("n8", &n, 300) })
		require.Error(t, err)
		assert.Zero(t, n)
	})

	t.Run("negative integer into an unsigned destination", func(t *testing.T) {
		var n uint
		var err error
		require.NotPanics(t, func() { err = c.GetWithDefault("u", &n, -1) })
		require.Error(t, err)
		assert.Zero(t, n)
	})

	t.Run("fractional float into an integer", func(t *testing.T) {
		var n int
		var err error
		require.NotPanics(t, func() { err = c.GetWithDefault("fr", &n, 1.5) })
		require.Error(t, err)
		assert.Zero(t, n)
	})
}

// TestCache_GetWithDefault_NilDefault: a nil default used to panic inside
// reflect.Value.Set. It now stands for the destination's zero value.
func TestCache_GetWithDefault_NilDefault(t *testing.T) {
	c := New(&inMemoryStore{data: map[string][]byte{}}, "test", 0)

	t.Run("value destination", func(t *testing.T) {
		n := 42
		require.NotPanics(t, func() {
			require.NoError(t, c.GetWithDefault("n", &n, nil))
		})
		assert.Zero(t, n)
	})

	t.Run("pointer destination", func(t *testing.T) {
		v := 1
		p := &v
		require.NotPanics(t, func() {
			require.NoError(t, c.GetWithDefault("p", &p, nil))
		})
		assert.Nil(t, p)
	})
}

func TestCache_Set(t *testing.T) {
	t.Run("successful set", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Set", "test:key", []byte(`"value"`), time.Minute).Return(nil)

		err := cache.Set("key", "value", time.Minute)
		assert.NoError(t, err)

		store.AssertExpectations(t)
	})

	t.Run("marshal error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)

		// Create an unmarshalable value
		unmarshalable := make(chan int)
		err := cache.Set("key", unmarshalable, time.Minute)
		assert.Error(t, err)

		store.AssertExpectations(t)
	})

	t.Run("store error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Set", "test:key", []byte(`"value"`), time.Minute).Return(errors.New("store error"))

		err := cache.Set("key", "value", time.Minute)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "store error")

		store.AssertExpectations(t)
	})
}

func TestCache_Forever(t *testing.T) {
	store := &MockCacheStore{}
	cache := New(store, "test", 0)
	store.On("Set", "test:key", []byte(`"value"`), time.Duration(0)).Return(nil)

	err := cache.Forever("key", "value")
	assert.NoError(t, err)

	store.AssertExpectations(t)
}

func TestCache_Forget(t *testing.T) {
	t.Run("successful forget", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Delete", "test:key").Return(nil)

		err := cache.Forget("key")
		assert.NoError(t, err)

		store.AssertExpectations(t)
	})

	t.Run("store error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Delete", "test:key").Return(errors.New("store error"))

		err := cache.Forget("key")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "store error")

		store.AssertExpectations(t)
	})
}

func TestCache_Flush(t *testing.T) {
	t.Run("successful flush", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Reset").Return(nil)

		err := cache.Flush()
		assert.NoError(t, err)

		store.AssertExpectations(t)
	})

	t.Run("store error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Reset").Return(errors.New("store error"))

		err := cache.Flush()
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "store error")

		store.AssertExpectations(t)
	})
}

// prefixResettingStore is a store that can delete by prefix, as the redis
// store does. It records what Flush asked of it.
type prefixResettingStore struct {
	inMemoryStore
	resets        int
	prefixResets  int
	prefixFlushed string
}

func (s *prefixResettingStore) Reset() error {
	s.resets++
	return nil
}

func (s *prefixResettingStore) resetPrefix(prefix string) error {
	s.prefixResets++
	s.prefixFlushed = prefix
	return nil
}

// TestCache_Flush_ScopedToThePrefix: a cache with a prefix owns only the keys
// under it, so on a store that can delete by prefix Flush must do exactly
// that and never reach for Reset, which empties the whole backend.
func TestCache_Flush_ScopedToThePrefix(t *testing.T) {
	t.Run("prefix set and the store can delete by prefix", func(t *testing.T) {
		store := &prefixResettingStore{}
		c := New(store, "myapp", 0)

		require.NoError(t, c.Flush())
		assert.Zero(t, store.resets, "Reset would delete keys the cache does not own")
		assert.Equal(t, 1, store.prefixResets)
		assert.Equal(t, "myapp:", store.prefixFlushed,
			"the prefix every key of this cache starts with, separator included")
	})

	t.Run("no prefix: the cache owns the whole store", func(t *testing.T) {
		store := &prefixResettingStore{}
		c := New(store, "", 0)

		require.NoError(t, c.Flush())
		assert.Equal(t, 1, store.resets)
		assert.Zero(t, store.prefixResets)
	})
}

func TestCache_Has(t *testing.T) {
	t.Run("key exists", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(`"value"`), nil)

		exists := cache.Has("key")
		assert.True(t, exists)

		store.AssertExpectations(t)
	})

	t.Run("key not exists", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), nil)

		exists := cache.Has("key")
		assert.False(t, exists)

		store.AssertExpectations(t)
	})

	t.Run("store error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), errors.New("store error"))

		exists := cache.Has("key")
		assert.False(t, exists)

		store.AssertExpectations(t)
	})
}

func TestCache_Remember(t *testing.T) {
	t.Run("value in cache", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		jsonValue := []byte(`"cached"`)
		store.On("Get", "test:key").Return(jsonValue, nil)

		called := false
		callback := func() (any, error) {
			called = true
			return "computed", nil
		}

		var value string
		err := cache.Remember("key", &value, time.Minute, callback)
		assert.NoError(t, err)
		assert.Equal(t, "cached", value)
		assert.False(t, called)

		store.AssertExpectations(t)
	})

	t.Run("value not in cache, compute and store", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		// singleflight double-checks cache, so Get is called twice on miss
		store.On("Get", "test:key").Return([]byte(nil), nil)
		store.On("Set", "test:key", []byte(`"computed"`), time.Minute).Return(nil)

		called := false
		callback := func() (any, error) {
			called = true
			return "computed", nil
		}

		var value string
		err := cache.Remember("key", &value, time.Minute, callback)
		assert.NoError(t, err)
		assert.Equal(t, "computed", value)
		assert.True(t, called)

		store.AssertExpectations(t)
	})

	t.Run("callback error", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		// singleflight double-checks cache, so Get is called twice on miss
		store.On("Get", "test:key").Return([]byte(nil), nil)

		callback := func() (any, error) {
			return nil, errors.New("callback error")
		}

		var value string
		err := cache.Remember("key", &value, time.Minute, callback)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "callback error")

		store.AssertExpectations(t)
	})
}

func TestCache_RememberForever(t *testing.T) {
	store := &MockCacheStore{}
	cache := New(store, "test", 0)
	// singleflight double-checks cache, so Get is called twice on miss
	store.On("Get", "test:key").Return([]byte(nil), nil)
	store.On("Set", "test:key", []byte(`"computed"`), time.Duration(0)).Return(nil)

	callback := func() (any, error) {
		return "computed", nil
	}

	var value string
	err := cache.RememberForever("key", &value, callback)
	assert.NoError(t, err)
	assert.Equal(t, "computed", value)

	store.AssertExpectations(t)
}

func TestCache_Pull(t *testing.T) {
	t.Run("successful pull", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		jsonValue := []byte(`"value"`)
		store.On("Get", "test:key").Return(jsonValue, nil)
		store.On("Delete", "test:key").Return(nil)

		var value string
		err := cache.Pull("key", &value)
		assert.NoError(t, err)
		assert.Equal(t, "value", value)

		store.AssertExpectations(t)
	})

	t.Run("key not found", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), nil)

		var value string
		err := cache.Pull("key", &value)
		assert.NoError(t, err)     // Cache miss is not an error
		assert.Equal(t, "", value) // Should remain zero value

		store.AssertExpectations(t)
	})
}

func TestCache_Add(t *testing.T) {
	t.Run("key doesn't exist", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(nil), nil)
		store.On("Set", "test:key", []byte(`"value"`), time.Minute).Return(nil)

		err := cache.Add("key", "value", time.Minute)
		assert.NoError(t, err)

		store.AssertExpectations(t)
	})

	t.Run("key already exists", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:key").Return([]byte(`"existing"`), nil)

		err := cache.Add("key", "value", time.Minute)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "key already exists")

		store.AssertExpectations(t)
	})
}

func TestCache_Increment(t *testing.T) {
	t.Run("increment existing value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:counter").Return([]byte(`10`), nil)
		store.On("Set", "test:counter", []byte(`11`), time.Duration(0)).Return(nil)

		newValue, err := cache.Increment("counter")
		assert.NoError(t, err)
		assert.Equal(t, int64(11), newValue)

		store.AssertExpectations(t)
	})

	t.Run("increment non-existing value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:counter").Return([]byte(nil), nil)
		store.On("Set", "test:counter", []byte(`1`), time.Duration(0)).Return(nil)

		newValue, err := cache.Increment("counter")
		assert.NoError(t, err)
		assert.Equal(t, int64(1), newValue)

		store.AssertExpectations(t)
	})

	t.Run("increment with custom value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:counter").Return([]byte(`10`), nil)
		store.On("Set", "test:counter", []byte(`15`), time.Duration(0)).Return(nil)

		newValue, err := cache.Increment("counter", 5)
		assert.NoError(t, err)
		assert.Equal(t, int64(15), newValue)

		store.AssertExpectations(t)
	})
}

func TestCache_Decrement(t *testing.T) {
	t.Run("decrement existing value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:counter").Return([]byte(`10`), nil)
		store.On("Set", "test:counter", []byte(`9`), time.Duration(0)).Return(nil)

		newValue, err := cache.Decrement("counter")
		assert.NoError(t, err)
		assert.Equal(t, int64(9), newValue)

		store.AssertExpectations(t)
	})

	t.Run("decrement with custom value", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "test", 0)
		store.On("Get", "test:counter").Return([]byte(`10`), nil)
		store.On("Set", "test:counter", []byte(`5`), time.Duration(0)).Return(nil)

		newValue, err := cache.Decrement("counter", 5)
		assert.NoError(t, err)
		assert.Equal(t, int64(5), newValue)

		store.AssertExpectations(t)
	})
}

func TestCache_prefixKey(t *testing.T) {
	t.Run("with prefix", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "app", 0)
		store.On("Get", "app:key").Return([]byte(nil), nil)

		var value string
		_ = cache.Get("key", &value)

		store.AssertExpectations(t)
	})

	t.Run("without prefix", func(t *testing.T) {
		store := &MockCacheStore{}
		cache := New(store, "", 0)
		store.On("Get", "key").Return([]byte(nil), nil)

		var value string
		_ = cache.Get("key", &value)

		store.AssertExpectations(t)
	})
}

// TestCache_Remember_Singleflight verifies that concurrent Remember calls
// for the same key only execute the callback once (stampede prevention).
func TestCache_Remember_Singleflight(t *testing.T) {
	// Use a simple in-memory store to avoid mock complexity with concurrent access
	memStore := &inMemoryStore{data: make(map[string][]byte)}
	c := New(memStore, "sf", 0)

	var callCount atomic.Int32
	const goroutines = 20

	var wg sync.WaitGroup

	for range goroutines {
		wg.Go(func() {
			var val string
			err := c.Remember("key", &val, time.Minute, func() (any, error) {
				callCount.Add(1)
				time.Sleep(10 * time.Millisecond) // simulate slow computation
				return "result", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, "result", val)
		})
	}

	wg.Wait()

	// Callback should have been called exactly once thanks to singleflight
	assert.Equal(t, int32(1), callCount.Load(), "callback should execute exactly once for concurrent calls")
}

// inMemoryStore is a simple thread-safe cache store for concurrency tests.
type inMemoryStore struct {
	mu   sync.RWMutex
	data map[string][]byte
}

func (s *inMemoryStore) Get(key string) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.data[key], nil
}

func (s *inMemoryStore) Set(key string, val []byte, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = val
	return nil
}

func (s *inMemoryStore) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
	return nil
}

func (s *inMemoryStore) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = make(map[string][]byte)
	return nil
}

func (s *inMemoryStore) Close() error { return nil }

// ttlRecordingStore records the expiration passed to Set so tests can assert
// how the cache resolves caller TTLs against the configured default.
type ttlRecordingStore struct {
	data    map[string][]byte
	lastExp time.Duration
}

func newTTLRecordingStore() *ttlRecordingStore {
	return &ttlRecordingStore{data: map[string][]byte{}}
}

func (s *ttlRecordingStore) Get(key string) ([]byte, error) { return s.data[key], nil }

func (s *ttlRecordingStore) Set(key string, val []byte, exp time.Duration) error {
	s.data[key] = val
	s.lastExp = exp
	return nil
}

func (s *ttlRecordingStore) Delete(key string) error { delete(s.data, key); return nil }
func (s *ttlRecordingStore) Reset() error            { s.data = map[string][]byte{}; return nil }
func (s *ttlRecordingStore) Close() error            { return nil }

func TestDefaultTTL(t *testing.T) {
	t.Run("Set with ttl 0 uses configured default", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 2*time.Hour)
		require.NoError(t, c.Set("k", "v", 0))
		assert.Equal(t, 2*time.Hour, store.lastExp)
	})

	t.Run("Set with explicit ttl wins over default", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 2*time.Hour)
		require.NoError(t, c.Set("k", "v", 5*time.Minute))
		assert.Equal(t, 5*time.Minute, store.lastExp)
	})

	t.Run("Set with ttl 0 and no default means no expiration", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 0)
		require.NoError(t, c.Set("k", "v", 0))
		assert.Equal(t, time.Duration(0), store.lastExp)
	})

	t.Run("Forever ignores the default", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 2*time.Hour)
		require.NoError(t, c.Forever("k", "v"))
		assert.Equal(t, time.Duration(0), store.lastExp)
	})

	t.Run("Add with ttl 0 uses configured default", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 2*time.Hour)
		require.NoError(t, c.Add("k", "v", 0))
		assert.Equal(t, 2*time.Hour, store.lastExp)
	})

	t.Run("Remember with ttl 0 uses configured default", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 2*time.Hour)
		var out string
		require.NoError(t, c.Remember("k", &out, 0, func() (any, error) { return "v", nil }))
		assert.Equal(t, 2*time.Hour, store.lastExp)
	})

	t.Run("RememberForever ignores the default", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 2*time.Hour)
		var out string
		require.NoError(t, c.RememberForever("k", &out, func() (any, error) { return "v", nil }))
		assert.Equal(t, time.Duration(0), store.lastExp)
	})

	t.Run("Increment never expires regardless of default", func(t *testing.T) {
		store := newTTLRecordingStore()
		c := New(store, "", 2*time.Hour)
		_, err := c.Increment("n")
		require.NoError(t, err)
		assert.Equal(t, time.Duration(0), store.lastExp)
	})
}
