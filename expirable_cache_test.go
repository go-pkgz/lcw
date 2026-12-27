package lcw

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/lcw/internal/cache"
)

func TestExpirableCache(t *testing.T) {
	lc, err := NewExpirableCache(MaxKeys(5), TTL(time.Millisecond*100))
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		i := i
		_, e := lc.Get(fmt.Sprintf("key-%d", i), func() (any, error) {
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		time.Sleep(10 * time.Millisecond)
	}

	assert.Equal(t, 5, lc.Stat().Keys)
	assert.Equal(t, int64(5), lc.Stat().Misses)

	keys := lc.Keys()
	slices.Sort(keys)
	assert.EqualValues(t, []string{"key-0", "key-1", "key-2", "key-3", "key-4"}, keys)

	_, e := lc.Get("key-xx", func() (any, error) {
		return "result-xx", nil
	})
	assert.NoError(t, e)
	assert.Equal(t, 5, lc.Stat().Keys)
	assert.Equal(t, int64(6), lc.Stat().Misses)

	// let key-0 expire, GitHub Actions friendly way
	require.Eventually(t, func() bool {
		lc.backend.DeleteExpired() // enforce DeleteExpired for GitHub earlier than TTL/2
		return lc.Stat().Keys <= 4 // keys expire in sequence, an exact count races with the next one going
	}, 5*time.Second, 10*time.Millisecond, "key-0 should expire")

	require.Eventually(t, func() bool {
		lc.backend.DeleteExpired()
		return lc.keys() == 0
	}, 5*time.Second, 10*time.Millisecond, "all keys should expire")
	assert.Equal(t, []string{}, lc.Keys())

	assert.NoError(t, lc.Close())
}

func TestExpirableCache_MaxKeys(t *testing.T) {
	var coldCalls atomic.Int32
	lc, err := NewExpirableCache(MaxKeys(5), MaxValSize(10))
	require.NoError(t, err)

	// put 5 keys to cache
	for i := 0; i < 5; i++ {
		i := i
		res, e := lc.Get(fmt.Sprintf("key-%d", i), func() (any, error) {
			coldCalls.Add(1)
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		assert.Equal(t, fmt.Sprintf("result-%d", i), res.(string))
		assert.Equal(t, int32(i+1), coldCalls.Load())
	}

	// check if really cached
	res, err := lc.Get("key-3", func() (any, error) {
		return "result-blah", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-3", res.(string), "should be cached")

	// try to cache after maxKeys reached
	res, err = lc.Get("key-X", func() (any, error) {
		return "result-X", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-X", res.(string))
	assert.Equal(t, 5, lc.keys())

	// the cache is full, make sure the value is not cached
	res, err = lc.Get("key-Z", func() (any, error) {
		return "result-Z", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Z", res.(string))

	res, err = lc.Get("key-Z", func() (any, error) {
		return "result-Zzzz", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Zzzz", res.(string), "got non-cached value")
	assert.Equal(t, 5, lc.keys())

	assert.NoError(t, lc.Close())
}

func TestExpirableCacheWithBus(t *testing.T) {
	ps := &mockPubSub{}
	lc1, err := NewExpirableCache(MaxKeys(5), TTL(time.Millisecond*100), EventBus(ps))
	require.NoError(t, err)
	defer lc1.Close()

	// cache2 keeps its keys for the whole test, so only an event from cache1 can remove key-1
	lc2, err := NewExpirableCache(MaxKeys(50), TTL(time.Hour), EventBus(ps))
	require.NoError(t, err)
	defer lc2.Close()

	// add 5 keys to the first node cache
	for i := 0; i < 5; i++ {
		i := i
		_, e := lc1.Get(fmt.Sprintf("key-%d", i), func() (any, error) {
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		time.Sleep(10 * time.Millisecond)
	}

	assert.Equal(t, 0, len(ps.CalledKeys()), "no events")
	assert.Equal(t, 5, lc1.Stat().Keys)
	assert.Equal(t, int64(5), lc1.Stat().Misses)

	// add key-1 key to the second node
	_, e := lc2.Get("key-1", func() (any, error) {
		return "result-111", nil
	})
	assert.NoError(t, e)
	assert.Equal(t, 1, lc2.Stat().Keys)
	assert.Equal(t, int64(1), lc2.Stat().Misses, lc2.Stat())

	// let key-0 expire, GitHub Actions friendly way. keys expire 10ms apart, so by the time this
	// sees it more of them may be gone, and only the first expiry is certain. the expiry is
	// published after the backend unlocks, so the event can trail the key count
	require.Eventually(t, func() bool {
		lc1.backend.DeleteExpired() // enforce DeleteExpired for GitHub earlier than TTL/2
		ps.Wait()                   // wait for onBusEvent goroutines to finish
		return lc1.Stat().Keys <= 4 && slices.Contains(ps.CalledKeys(), "key-0")
	}, 5*time.Second, 10*time.Millisecond, "key-0 should expire and be published")

	require.Eventually(t, func() bool {
		lc1.backend.DeleteExpired()
		ps.Wait() // wait for onBusEvent goroutines to finish
		return lc1.Stat().Keys == 0 && lc2.Stat().Keys == 0 && len(ps.CalledKeys()) >= 5
	}, 5*time.Second, 10*time.Millisecond, "all keys should expire, key-1 removed from cache2")
	assert.Equal(t, 5, len(ps.CalledKeys()), "5 expiries in cache1, cache2 doesn't publish key-1 again %+v", ps.CalledKeys())
}

func TestExpirableCache_ConcurrentAdmission(t *testing.T) {
	loadAll := func(t *testing.T, c *ExpirableCache, n int, val func(i int) sizedString) {
		t.Helper()
		var arrived, done sync.WaitGroup
		start := make(chan struct{})
		arrived.Add(n)
		done.Add(n)
		res := make([]any, n)
		for i := 0; i < n; i++ {
			go func(i int) {
				defer done.Done()
				res[i], _ = c.Get(fmt.Sprintf("key-%d", i), func() (any, error) {
					arrived.Done()
					<-start
					return val(i), nil
				})
			}(i)
		}
		arrived.Wait()
		close(start)
		done.Wait()
		for i := 0; i < n; i++ {
			assert.Equal(t, val(i), res[i])
		}
	}

	t.Run("max cache size", func(t *testing.T) {
		for round := 0; round < 200; round++ {
			c, err := NewExpirableCache(MaxCacheSize(100), MaxKeys(1000))
			require.NoError(t, err)
			loadAll(t, c, 100, func(i int) sizedString { return sizedString(fmt.Sprintf("%060d", i)) })
			require.Equal(t, int64(60), c.size(), "round %d", round)
			require.Equal(t, 1, c.keys(), "round %d", round)
			require.NoError(t, c.Close())
		}
	})

	t.Run("max keys", func(t *testing.T) {
		for round := 0; round < 200; round++ {
			var evicted atomic.Int32
			c, err := NewExpirableCache(MaxKeys(5), TTL(time.Hour),
				OnEvicted(func(string, any) { evicted.Add(1) }))
			require.NoError(t, err)
			loadAll(t, c, 50, func(i int) sizedString { return sizedString(fmt.Sprintf("value-%d", i)) })
			require.Equal(t, 5, c.keys(), "round %d", round)
			require.Equal(t, int32(0), evicted.Load(), "round %d", round)
			require.NoError(t, c.Close())
		}
	})
}

// a reload over an expired entry never subtracted its size and kept it counting against MaxKeys
func TestExpirableCache_ReloadExpiredKey(t *testing.T) {
	t.Run("size of the expired value is subtracted", func(t *testing.T) {
		var evicted []any
		c, err := NewExpirableCache(OnEvicted(func(_ string, v any) { evicted = append(evicted, v) }))
		require.NoError(t, err)
		clock := useTestClock(t, c)

		_, err = c.Get("a", func() (any, error) { return "0123456789", nil })
		require.NoError(t, err)
		expire(t, clock, c, "a")
		v, err := c.Get("a", func() (any, error) { return "abcdefghij", nil })
		require.NoError(t, err)
		assert.Equal(t, "abcdefghij", v)
		assert.Equal(t, int64(10), c.Stat().Size)
		assert.Equal(t, 1, c.Stat().Keys)
		assert.Equal(t, []any{"0123456789"}, evicted, "expired value reported as evicted")

		c.Delete("a")
		assert.Equal(t, int64(0), c.Stat().Size)
	})

	for name, opt := range map[string]Option{"max keys": MaxKeys(1), "max cache size": MaxCacheSize(15)} {
		t.Run("full cache takes the reloaded value, "+name, func(t *testing.T) {
			c, err := NewExpirableCache(opt)
			require.NoError(t, err)
			clock := useTestClock(t, c)

			_, err = c.Get("a", func() (any, error) { return "0123456789", nil })
			require.NoError(t, err)
			expire(t, clock, c, "a")
			_, err = c.Get("a", func() (any, error) { return "abcdefghij", nil })
			require.NoError(t, err)
			v, ok := c.Peek("a")
			require.True(t, ok)
			assert.Equal(t, "abcdefghij", v)
			assert.Equal(t, 1, c.Stat().Keys)
			assert.Equal(t, int64(10), c.Stat().Size)
		})
	}

	t.Run("OnEvicted may get the same key", func(t *testing.T) {
		var c *ExpirableCache
		var err error
		var inner []any
		c, err = NewExpirableCache(OnEvicted(func(key string, _ any) {
			v, e := c.Get(key, func() (any, error) { return "from OnEvicted", nil })
			assert.NoError(t, e)
			inner = append(inner, v)
		}))
		require.NoError(t, err)
		clock := useTestClock(t, c)

		_, err = c.Get("a", func() (any, error) { return "old", nil })
		require.NoError(t, err)
		expire(t, clock, c, "a")
		done := make(chan any)
		go func() {
			v, e := c.Get("a", func() (any, error) { return "new", nil })
			assert.NoError(t, e)
			done <- v
		}()
		select {
		case v := <-done:
			assert.Equal(t, "new", v)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "Get of a key whose OnEvicted gets the same key did not return")
		}
		assert.Equal(t, []any{"new"}, inner, "OnEvicted runs after the new value is stored")
	})

	t.Run("OnEvicted may load the same key", func(t *testing.T) {
		var c *ExpirableCache
		var err error
		c, err = NewExpirableCache(MaxValSize(5), OnEvicted(func(key string, _ any) {
			_, e := c.Get(key, func() (any, error) { return "abc", nil })
			assert.NoError(t, e)
		}))
		require.NoError(t, err)
		clock := useTestClock(t, c)

		_, err = c.Get("a", func() (any, error) { return "old", nil })
		require.NoError(t, err)
		expire(t, clock, c, "a")
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, e := c.Get("a", func() (any, error) { return "too long", nil })
			assert.NoError(t, e)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "Get of a key whose OnEvicted loads the same key did not return")
		}
		v, ok := c.Peek("a")
		assert.True(t, ok)
		assert.Equal(t, "abc", v, "the value OnEvicted loaded is cached")
	})

	t.Run("OnEvicted of an entry removed for room may get the key being loaded", func(t *testing.T) {
		var c *ExpirableCache
		var err error
		c, err = NewExpirableCache(MaxKeys(2), MaxCacheSize(2), OnEvicted(func(key string, _ any) {
			if key == "item" {
				_, e := c.Get("index", func() (any, error) { return "x", nil })
				assert.NoError(t, e)
			}
		}))
		require.NoError(t, err)
		clock := useTestClock(t, c)

		for _, k := range []string{"index", "item"} {
			_, err = c.Get(k, func() (any, error) { return "1", nil })
			require.NoError(t, err)
		}
		expire(t, clock, c, "index")
		expire(t, clock, c, "item")
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, e := c.Get("index", func() (any, error) { return "22", nil })
			assert.NoError(t, e)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "Get that makes room for its value did not return")
		}
		v, ok := c.Peek("index")
		assert.True(t, ok)
		assert.Equal(t, "x", v, "the value OnEvicted loaded is cached")
		assert.Equal(t, int64(1), c.Stat().Size)
	})

	t.Run("other instances keep the key", func(t *testing.T) {
		ps := &mockPubSub{}
		a, err := NewExpirableCache(EventBus(ps))
		require.NoError(t, err)
		clock := useTestClock(t, a)
		b, err := NewExpirableCache(EventBus(ps))
		require.NoError(t, err)
		defer b.Close()

		for _, c := range []*ExpirableCache{a, b} {
			_, err = c.Get("k", func() (any, error) { return "v", nil })
			require.NoError(t, err)
		}
		expire(t, clock, a, "k")
		_, err = a.Get("k", func() (any, error) { return "v2", nil })
		require.NoError(t, err)
		ps.Wait()

		assert.Empty(t, ps.CalledKeys(), "reloading an expired key publishes nothing")
		v, ok := a.Peek("k")
		assert.True(t, ok)
		assert.Equal(t, "v2", v)
		v, ok = b.Peek("k")
		assert.True(t, ok)
		assert.Equal(t, "v", v)
	})
}

// a reload the limits refused dropped the key without publishing it
func TestExpirableCache_RefusedReloadIsPublished(t *testing.T) {
	for name, opt := range map[string]Option{"max value size": MaxValSize(10), "max cache size": MaxCacheSize(10)} {
		t.Run(name, func(t *testing.T) {
			ps := &mockPubSub{}
			a, err := NewExpirableCache(EventBus(ps), opt)
			require.NoError(t, err)
			clock := useTestClock(t, a)
			b, err := NewExpirableCache(EventBus(ps), opt)
			require.NoError(t, err)
			defer b.Close()

			for _, c := range []*ExpirableCache{a, b} {
				_, err = c.Get("k", func() (any, error) { return "v", nil })
				require.NoError(t, err)
			}
			expire(t, clock, a, "k")
			v, err := a.Get("k", func() (any, error) { return "0123456789a", nil })
			require.NoError(t, err)
			assert.Equal(t, "0123456789a", v)
			_, ok := a.Peek("k")
			require.False(t, ok, "the reloaded value is refused")
			assert.Equal(t, int64(0), a.Stat().Size)
			a.Delete("k")
			ps.Wait()

			assert.Contains(t, ps.CalledKeys(), "k")
			_, ok = b.Peek("k")
			assert.False(t, ok, "the other instance drops the key")
		})
	}
}

// a Delete, Invalidate or Purge between store's removal of an expired entry and its add published nothing
func TestExpirableCache_RemovalDuringStore(t *testing.T) {
	removals := map[string]func(c *ExpirableCache){
		"Delete":     func(c *ExpirableCache) { c.Delete("k") },
		"Invalidate": func(c *ExpirableCache) { c.Invalidate(func(key string) bool { return key == "k" }) },
		"Purge":      func(c *ExpirableCache) { c.Purge() },
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			ps := &mockPubSub{}
			a, err := NewExpirableCache(EventBus(ps))
			require.NoError(t, err)
			clock := useTestClock(t, a)
			b, err := NewExpirableCache(EventBus(ps))
			require.NoError(t, err)
			defer b.Close()
			for _, c := range []*ExpirableCache{a, b} {
				_, err = c.Get("k", func() (any, error) { return "v", nil })
				require.NoError(t, err)
			}
			expire(t, clock, a, "k")

			inStore, release := make(chan struct{}), make(chan struct{})
			var hold, releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			reloaded := &heldValue{v: "v2", hold: func() { hold.Do(func() { close(inStore); <-release }) }}
			stored, removed := make(chan struct{}), make(chan struct{})
			go func() { defer close(stored); _, _ = a.Get("k", func() (any, error) { return reloaded, nil }) }()
			waitClosed(t, inStore, "store did not reach the limit checks")
			go func() { defer close(removed); remove(a) }()
			require.Eventually(t, func() bool { return isClosed(removed) || parkedOnMutex(name) }, 5*time.Second, time.Millisecond,
				"%s neither returned nor waited for store", name)
			unblock()
			waitClosed(t, stored, "store did not return")
			waitClosed(t, removed, name+" did not return")
			ps.Wait()

			assert.Contains(t, ps.CalledKeys(), "k")
			_, ok := a.Peek("k")
			assert.False(t, ok, "the key is removed")
			_, ok = b.Peek("k")
			assert.False(t, ok, "the other instance drops the key")
		})
	}
}

type heldValue struct {
	v    string
	hold func()
}

func (h *heldValue) Size() int {
	if h.hold != nil {
		h.hold()
	}
	return len(h.v)
}

func parkedOnMutex(fn string) bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	for _, g := range strings.Split(string(buf), "\n\n") {
		header, _, _ := strings.Cut(g, "\n")
		parked := strings.Contains(header, "[sync.Mutex.Lock") || strings.Contains(header, "[semacquire")
		if parked && strings.Contains(g, "ExpirableCache") && strings.Contains(g, ")."+fn+"(") {
			return true
		}
	}
	return false
}

func waitClosed(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		require.FailNow(t, msg)
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type testClock struct{ now atomic.Int64 }

func (tc *testClock) Now() time.Time { return time.Unix(0, tc.now.Load()) }

func useTestClock(t *testing.T, c *ExpirableCache) *testClock {
	t.Helper()
	require.NoError(t, c.Close())
	clock := &testClock{}
	clock.now.Store(time.Now().UnixNano())
	c.backend = cache.NewLoadingCache(cache.TTL(time.Hour), cache.Clock(clock.Now), cache.OnEvicted(c.onBackendEvicted))
	return clock
}

func expire(t *testing.T, clock *testClock, c *ExpirableCache, key string) {
	t.Helper()
	clock.now.Add(int64(2 * time.Hour))
	_, ok := c.Peek(key)
	require.False(t, ok, "entry of %q did not expire", key)
	require.Contains(t, c.Keys(), key, "expired entry is still in the backend")
}

// an OnEvicted handler that called the cache deadlocked on the lock of the backend
func TestExpirableCache_OnEvictedMayCallCache(t *testing.T) {
	removals := map[string]func(c *ExpirableCache){
		"Delete":                    func(c *ExpirableCache) { c.Delete("k") },
		"event of another instance": func(c *ExpirableCache) { c.onBusEvent("other", "k") },
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			var c *ExpirableCache
			var evicted, left []string
			c, err := NewExpirableCache(OnEvicted(func(key string, _ any) {
				evicted = append(evicted, key)
				left = c.Keys()
				c.Delete(key)
			}))
			require.NoError(t, err)
			for _, k := range []string{"k", "other"} {
				_, err = c.Get(k, func() (any, error) { return "v", nil })
				require.NoError(t, err)
			}

			done := make(chan struct{})
			go func() { defer close(done); remove(c) }()
			waitClosed(t, done, "the removal did not return")
			defer c.Close() // here, as Close would wait for the same lock if the removal hangs
			assert.Equal(t, []string{"k"}, evicted)
			assert.Equal(t, []string{"other"}, left)
			assert.Equal(t, int64(1), c.Stat().Size)
		})
	}
}

// a callback of Invalidate saw the other matched keys still cached and read their stale values
func TestExpirableCache_InvalidateRemovesMatchesBeforeCallbacks(t *testing.T) {
	var c *ExpirableCache
	var reloadedKey string
	loads := 0
	c, err := NewExpirableCache(OnEvicted(func(key string, _ any) {
		if reloadedKey != "" {
			return
		}
		reloadedKey = map[string]string{"k1": "k2", "k2": "k1"}[key]
		_, err := c.Get(reloadedKey, func() (any, error) { loads++; return "fresh", nil })
		require.NoError(t, err)
	}))
	require.NoError(t, err)
	defer c.Close()
	for _, key := range []string{"k1", "k2"} {
		_, err = c.Get(key, func() (any, error) { return "old", nil })
		require.NoError(t, err)
	}

	c.Invalidate(func(key string) bool { return key == "k1" || key == "k2" })

	require.NotEmpty(t, reloadedKey)
	assert.Equal(t, 1, loads)
	v, ok := c.Peek(reloadedKey)
	assert.True(t, ok, "the value loaded by the callback stays cached")
	assert.Equal(t, "fresh", v)
}

// a value loaded while Purge ran its callbacks lost its size to a reset of the counter after them
func TestExpirableCache_PurgeKeepsSizeOfLoadDuringCallbacks(t *testing.T) {
	var c *ExpirableCache
	c, err := NewExpirableCache(OnEvicted(func(key string, _ any) {
		if key != "a" {
			return
		}
		_, err := c.Get("b", func() (any, error) { return "abcdefghij", nil })
		require.NoError(t, err)
	}))
	require.NoError(t, err)
	defer c.Close()
	_, err = c.Get("a", func() (any, error) { return "0123456789", nil })
	require.NoError(t, err)

	c.Purge()

	assert.Equal(t, []string{"b"}, c.Keys())
	assert.Equal(t, int64(10), c.Stat().Size)
}

// the handler saw the size of the removed value still counted, so the cache refused a value it loaded
func TestExpirableCache_LoadInOnEvicted(t *testing.T) {
	var c *ExpirableCache
	c, err := NewExpirableCache(MaxCacheSize(10), OnEvicted(func(string, any) {
		assert.Equal(t, int64(0), c.Stat().Size)
		_, err := c.Get("b", func() (any, error) { return "abcdefghij", nil })
		require.NoError(t, err)
	}))
	require.NoError(t, err)
	defer c.Close()
	_, err = c.Get("a", func() (any, error) { return "0123456789", nil })
	require.NoError(t, err)

	c.Delete("a")

	assert.Equal(t, []string{"b"}, c.Keys())
	assert.Equal(t, int64(10), c.Stat().Size)
}

// a removal another cache asked for was published again, so two handlers that reload the key never stopped
func TestExpirableCache_ReloadInOnEvictedWithBus(t *testing.T) {
	ps := &mockPubSub{}
	load := func() (any, error) { return "value", nil }
	var evicted atomic.Int32
	caches := make([]*ExpirableCache, 2)
	for i := range caches {
		i := i
		c, err := NewExpirableCache(EventBus(ps), OnEvicted(func(key string, _ any) {
			if evicted.Add(1) < 10 {
				_, err := caches[i].Get(key, load)
				assert.NoError(t, err)
			}
		}))
		require.NoError(t, err)
		t.Cleanup(func() { _ = c.Close() })
		caches[i] = c
		_, err = c.Get("key", load)
		require.NoError(t, err)
	}

	caches[0].Delete("key")
	ps.Wait()

	assert.Equal(t, []string{"key"}, ps.CalledKeys())
	assert.Equal(t, int32(2), evicted.Load())
	assert.Equal(t, []string{"key"}, caches[0].Keys())
	assert.Equal(t, []string{"key"}, caches[1].Keys())
}

// zero TTL expired every entry as it was stored
func TestExpirableCache_ZeroTTL(t *testing.T) {
	c, err := NewExpirableCache(TTL(0))
	require.NoError(t, err)
	defer c.Close()

	loads := 0
	for i := 0; i < 3; i++ {
		v, err := c.Get("k", func() (any, error) { loads++; return "v", nil })
		require.NoError(t, err)
		assert.Equal(t, "v", v)
	}
	assert.Equal(t, 1, loads, "TTL(0) keeps the entry, the loader runs once")
	v, ok := c.Peek("k")
	assert.True(t, ok)
	assert.Equal(t, "v", v)
	assert.Equal(t, int64(2), c.Stat().Hits)
}
