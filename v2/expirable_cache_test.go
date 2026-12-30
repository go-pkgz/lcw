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
)

func TestExpirableCache(t *testing.T) {
	o := NewOpts[string]()
	lc, err := NewExpirableCache(o.MaxKeys(5), o.TTL(time.Millisecond*100))
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		i := i
		_, e := lc.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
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

	_, e := lc.Get("key-xx", func() (string, error) {
		return "result-xx", nil
	})
	assert.NoError(t, e)
	assert.Equal(t, 5, lc.Stat().Keys)
	assert.Equal(t, int64(6), lc.Stat().Misses)

	// let key-0 expire, GitHub Actions friendly way
	require.Eventually(t, func() bool { return lc.Stat().Keys <= 4 }, 5*time.Second, 10*time.Millisecond, // exact count races with the next expiry
		"key-0 should expire")

	require.Eventually(t, func() bool { return lc.keys() == 0 }, 5*time.Second, 10*time.Millisecond,
		"all keys should expire")
	assert.Equal(t, []string{}, lc.Keys())

	assert.NoError(t, lc.Close())
}

func TestExpirableCache_MaxKeys(t *testing.T) {
	var coldCalls atomic.Int32
	o := NewOpts[string]()
	lc, err := NewExpirableCache(o.MaxKeys(5), o.MaxValSize(10))
	require.NoError(t, err)

	// put 5 keys to cache
	for i := 0; i < 5; i++ {
		i := i
		res, e := lc.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
			coldCalls.Add(1)
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		assert.Equal(t, fmt.Sprintf("result-%d", i), res)
		assert.Equal(t, int32(i+1), coldCalls.Load())
	}

	// check if really cached
	res, err := lc.Get("key-3", func() (string, error) {
		return "result-blah", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-3", res, "should be cached")

	// try to cache after maxKeys reached
	res, err = lc.Get("key-X", func() (string, error) {
		return "result-X", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-X", res)
	assert.Equal(t, 5, lc.keys())

	// the cache is full, make sure the value is not cached
	res, err = lc.Get("key-Z", func() (string, error) {
		return "result-Z", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Z", res)

	res, err = lc.Get("key-Z", func() (string, error) {
		return "result-Zzzz", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Zzzz", res, "got non-cached value")
	assert.Equal(t, 5, lc.keys())

	assert.NoError(t, lc.Close())
}

func TestExpirableCacheWithBus(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()
	lc1, err := NewExpirableCache(o.MaxKeys(5), o.TTL(time.Millisecond*100), o.EventBus(ps))
	require.NoError(t, err)
	defer lc1.Close()

	// cache2 keeps its keys for the whole test, so only an event from cache1 can remove key-1
	lc2, err := NewExpirableCache(o.MaxKeys(50), o.TTL(time.Hour), o.EventBus(ps))
	require.NoError(t, err)
	defer lc2.Close()

	// add 5 keys to the first node cache
	for i := 0; i < 5; i++ {
		i := i
		_, e := lc1.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		time.Sleep(10 * time.Millisecond)
	}

	assert.Equal(t, 0, len(ps.CalledKeys()), "no events")
	assert.Equal(t, 5, lc1.Stat().Keys)
	assert.Equal(t, int64(5), lc1.Stat().Misses)

	// add key-1 key to the second node
	_, e := lc2.Get("key-1", func() (string, error) {
		return "result-111", nil
	})
	assert.NoError(t, e)
	assert.Equal(t, 1, lc2.Stat().Keys)
	assert.Equal(t, int64(1), lc2.Stat().Misses, lc2.Stat())

	// let key-0 expire. keys expire 10ms apart, so by the time this sees it more of them may be
	// gone, and only the first expiry is certain
	require.Eventually(t, func() bool {
		ps.Wait() // wait for onBusEvent goroutines to finish
		return lc1.Stat().Keys <= 4 && slices.Contains(ps.CalledKeys(), "key-0")
	}, 5*time.Second, 5*time.Millisecond, "key-0 should expire and be published")

	require.Eventually(t, func() bool {
		ps.Wait() // wait for onBusEvent goroutines to finish
		return lc1.Stat().Keys == 0 && lc2.Stat().Keys == 0 && len(ps.CalledKeys()) >= 6
	}, 5*time.Second, 5*time.Millisecond, "all keys should expire, key-1 removed from cache2")
	// five expiries in cache1, and cache2 publishes once more when it removes key-1
	assert.Equal(t, 6, len(ps.CalledKeys()), "6 events, key-1 expired %+v", ps.CalledKeys())
}

func TestExpirableCache_ConcurrentAdmission(t *testing.T) {
	loadAll := func(t *testing.T, c *ExpirableCache[sizedString], n int, val func(i int) sizedString) {
		t.Helper()
		var arrived, done sync.WaitGroup
		start := make(chan struct{})
		arrived.Add(n)
		done.Add(n)
		res := make([]sizedString, n)
		for i := 0; i < n; i++ {
			go func(i int) {
				defer done.Done()
				res[i], _ = c.Get(fmt.Sprintf("key-%d", i), func() (sizedString, error) {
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
		o := NewOpts[sizedString]()
		for round := 0; round < 200; round++ {
			c, err := NewExpirableCache(o.MaxCacheSize(100), o.MaxKeys(1000))
			require.NoError(t, err)
			loadAll(t, c, 100, func(i int) sizedString { return sizedString(fmt.Sprintf("%060d", i)) })
			require.Equal(t, int64(60), c.size(), "round %d", round)
			require.Equal(t, 1, c.keys(), "round %d", round)
			require.NoError(t, c.Close())
		}
	})

	t.Run("max keys", func(t *testing.T) {
		o := NewOpts[sizedString]()
		for round := 0; round < 200; round++ {
			var evicted atomic.Int32
			c, err := NewExpirableCache(o.MaxKeys(5), o.TTL(time.Hour),
				o.OnEvicted(func(string, sizedString) { evicted.Add(1) }))
			require.NoError(t, err)
			loadAll(t, c, 50, func(i int) sizedString { return sizedString(fmt.Sprintf("value-%d", i)) })
			require.Equal(t, 5, c.keys(), "round %d", round)
			require.Equal(t, int32(0), evicted.Load(), "round %d", round)
			require.NoError(t, c.Close())
		}
	})
}

// a reload replaced an expired entry without the eviction callback, so its size was never subtracted
func TestExpirableCache_ReloadExpiredKey(t *testing.T) {
	t.Run("size of the replaced value is subtracted", func(t *testing.T) {
		o := NewOpts[string]()
		var evicted []string
		c, err := NewExpirableCache(o.TTL(time.Hour),
			o.OnEvicted(func(_ string, v string) { evicted = append(evicted, v) }))
		require.NoError(t, err)
		defer c.Close()

		_, err = c.Get("a", func() (string, error) { return "0123456789", nil })
		require.NoError(t, err)
		c.store("a", "abcdefghij")
		assert.Equal(t, int64(10), c.Stat().Size)
		assert.Equal(t, 1, c.Stat().Keys)
		assert.Equal(t, []string{"0123456789"}, evicted, "expired value reported as evicted")

		c.Delete("a")
		assert.Equal(t, int64(0), c.Stat().Size)
	})

	o := NewOpts[string]()
	for name, opt := range map[string]Option[string]{"max keys": o.MaxKeys(1), "max cache size": o.MaxCacheSize(15)} {
		t.Run("full cache takes the reloaded value, "+name, func(t *testing.T) {
			c, err := NewExpirableCache(o.TTL(time.Hour), opt)
			require.NoError(t, err)
			defer c.Close()

			_, err = c.Get("a", func() (string, error) { return "0123456789", nil })
			require.NoError(t, err)
			c.store("a", "abcdefghij")
			v, ok := c.Peek("a")
			require.True(t, ok)
			assert.Equal(t, "abcdefghij", v)
			assert.Equal(t, 1, c.Stat().Keys)
			assert.Equal(t, int64(10), c.Stat().Size)
		})
	}

	t.Run("other instances keep the key", func(t *testing.T) {
		ps := &mockPubSub{}
		a, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps))
		require.NoError(t, err)
		defer a.Close()
		b, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps))
		require.NoError(t, err)
		defer b.Close()

		for _, c := range []*ExpirableCache[string]{a, b} {
			_, err = c.Get("k", func() (string, error) { return "v", nil })
			require.NoError(t, err)
		}
		a.store("k", "v2")
		ps.Wait()

		assert.Empty(t, ps.CalledKeys(), "replacing the entry of a key publishes nothing")
		v, ok := a.Peek("k")
		assert.True(t, ok)
		assert.Equal(t, "v2", v)
		v, ok = b.Peek("k")
		assert.True(t, ok)
		assert.Equal(t, "v", v)

		a.Delete("k")
		ps.Wait()
		assert.Contains(t, ps.CalledKeys(), "k", "other evictions of the key are published")
	})

	t.Run("a removal of the key racing with store is published", func(t *testing.T) {
		ps := &mockPubSub{}
		inRemoval, release := make(chan struct{}), make(chan struct{})
		c, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps), o.OnEvicted(func(_, v string) {
			if v == "old" {
				close(inRemoval)
				<-release
			}
		}))
		require.NoError(t, err)
		defer c.Close()
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()

		c.store("k", "old")
		deleted, stored := make(chan struct{}), make(chan struct{})
		go func() { defer close(deleted); c.onBusEvent("other", "k") }()
		select {
		case <-inRemoval:
		case <-deleted:
			require.FailNow(t, "the removal did not call OnEvicted")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the removal did not reach OnEvicted")
		}
		go func() { defer close(stored); c.store("k", "new") }()
		require.Eventually(t, func() bool { return c.storing.Load() != nil }, 5*time.Second, time.Millisecond,
			"store did not reach the removal")
		unblock()
		for _, ch := range []chan struct{}{deleted, stored} {
			select {
			case <-ch:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the removal or store did not return")
			}
		}
		ps.Wait()

		assert.Equal(t, []string{"k"}, ps.CalledKeys(), "the removal of the key is published once")
		v, ok := c.Peek("k")
		assert.True(t, ok)
		assert.Equal(t, "new", v)
	})

	t.Run("a removal racing with store is published after Close", func(t *testing.T) {
		ps := &mockPubSub{}
		inRemoval, release := make(chan struct{}), make(chan struct{})
		c, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps), o.OnEvicted(func(_, v string) {
			if v == "old" {
				close(inRemoval)
				<-release
			}
		}))
		require.NoError(t, err)
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		defer unblock()

		c.store("k", "old")
		removed, stored, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() { defer close(removed); c.onBusEvent("other", "k") }()
		waitClosed(t, inRemoval, "the removal did not reach OnEvicted")
		go func() { defer close(stored); c.store("k", "new") }()
		require.Eventually(t, func() bool { return c.storing.Load() != nil }, 5*time.Second, time.Millisecond,
			"store did not reach the removal")
		go func() { defer close(closed); assert.NoError(t, c.Close()) }()
		require.Eventually(t, c.closed.Load, 5*time.Second, time.Millisecond, "Close did not start")
		unblock()
		for _, ch := range []chan struct{}{removed, stored, closed} {
			waitClosed(t, ch, "the removal, store or Close did not return")
		}
		ps.Wait()

		assert.Equal(t, []string{"k"}, ps.CalledKeys(), "the removal of the key is published once")
	})
}

// Close published every key it removed, so other instances dropped theirs
func TestExpirableCache_CloseKeepsPeers(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()
	var evicted []string
	a, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps),
		o.OnEvicted(func(key, _ string) { evicted = append(evicted, key) }))
	require.NoError(t, err)
	b, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps))
	require.NoError(t, err)
	defer b.Close()

	for _, c := range []*ExpirableCache[string]{a, b} {
		_, err = c.Get("k", func() (string, error) { return "v", nil })
		require.NoError(t, err)
	}

	require.NoError(t, a.Close())
	ps.Wait()
	assert.Equal(t, []string{"k"}, evicted, "OnEvicted still called on Close")
	assert.Equal(t, 0, a.Stat().Keys)
	assert.Empty(t, ps.CalledKeys(), "nothing published on Close")
	v, ok := b.Peek("k")
	assert.True(t, ok, "the other instance keeps its key")
	assert.Equal(t, "v", v)
}

// a reload the limits refused dropped the key without publishing it
func TestExpirableCache_RefusedReloadIsPublished(t *testing.T) {
	o := NewOpts[string]()
	for name, opt := range map[string]Option[string]{"max value size": o.MaxValSize(10), "max cache size": o.MaxCacheSize(10)} {
		t.Run(name, func(t *testing.T) {
			ps := &mockPubSub{}
			a, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps), opt)
			require.NoError(t, err)
			defer a.Close()
			b, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps), opt)
			require.NoError(t, err)
			defer b.Close()

			for _, c := range []*ExpirableCache[string]{a, b} {
				_, err = c.Get("k", func() (string, error) { return "v", nil })
				require.NoError(t, err)
			}
			a.store("k", "0123456789a")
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

	t.Run("closed cache publishes nothing", func(t *testing.T) {
		ps := &mockPubSub{}
		c, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps), o.MaxValSize(10))
		require.NoError(t, err)
		defer c.Close()
		_, err = c.Get("k", func() (string, error) { return "v", nil })
		require.NoError(t, err)

		c.closed.Store(true)
		c.store("k", "0123456789a")
		ps.Wait()
		assert.Empty(t, ps.CalledKeys())
	})
}

// a Delete, Invalidate or Purge between store's removal of an expired entry and its add published nothing
func TestExpirableCache_RemovalDuringStore(t *testing.T) {
	removals := map[string]func(c *ExpirableCache[*heldValue]){
		"Delete":     func(c *ExpirableCache[*heldValue]) { c.Delete("k") },
		"Invalidate": func(c *ExpirableCache[*heldValue]) { c.Invalidate(func(key string) bool { return key == "k" }) },
		"Purge":      func(c *ExpirableCache[*heldValue]) { c.Purge() },
	}
	for name, remove := range removals {
		t.Run(name, func(t *testing.T) {
			ps := &mockPubSub{}
			o := NewOpts[*heldValue]()
			a, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps))
			require.NoError(t, err)
			defer a.Close()
			b, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps))
			require.NoError(t, err)
			defer b.Close()
			for _, c := range []*ExpirableCache[*heldValue]{a, b} {
				_, err = c.Get("k", func() (*heldValue, error) { return &heldValue{v: "v"}, nil })
				require.NoError(t, err)
			}

			inStore, release := make(chan struct{}), make(chan struct{})
			var hold, releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			reloaded := &heldValue{v: "v2", hold: func() { hold.Do(func() { close(inStore); <-release }) }}
			stored, removed := make(chan struct{}), make(chan struct{})
			go func() { defer close(stored); a.store("k", reloaded) }()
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

// a Delete still in its OnEvicted handler when Close started was not published
func TestExpirableCache_CloseDuringDelete(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()
	inDelete, release := make(chan struct{}), make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	c, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps), o.OnEvicted(func(string, string) {
		holdOnce.Do(func() {
			close(inDelete)
			<-release
		})
	}))
	require.NoError(t, err)
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	for _, k := range []string{"k", "j"} {
		_, err = c.Get(k, func() (string, error) { return "v", nil })
		require.NoError(t, err)
	}

	deleted, closed := make(chan struct{}), make(chan error, 1)
	go func() { defer close(deleted); c.Delete("k") }()
	select {
	case <-inDelete:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Delete did not reach OnEvicted")
	}
	go func() { closed <- c.Close() }()
	require.Eventually(t, c.closed.Load, 5*time.Second, time.Millisecond, "Close did not start")
	unblock()
	select {
	case <-deleted:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Delete did not return")
	}
	select {
	case err = <-closed:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Close did not return")
	}
	ps.Wait()

	assert.Equal(t, []string{"k"}, ps.CalledKeys(), "Delete of the key is published once, Close publishes nothing")
	assert.Equal(t, 0, c.Stat().Keys)
}

func TestExpirableCache_CloseWaitsForOnEvictedOfMissedEvents(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()
	var calls atomic.Int32
	release := make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	lc, err := NewExpirableCache(o.TTL(time.Hour), o.EventBus(ps), o.OnEvicted(func(string, string) {
		<-release
		calls.Add(1)
	}))
	require.NoError(t, err)
	c := NewScache[string](lc)
	load := func(id string) {
		_, err := c.Get(NewKey("site").ID(id), func() (string, error) { return "v", nil })
		require.NoError(t, err)
	}
	load("one")
	load("two")
	require.NoError(t, ps.Publish("", ""))
	ps.Wait()

	closed, loaded := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(closed)
		assert.NoError(t, lc.Close())
		assert.Equal(t, int32(2), calls.Load())
	}()
	require.Never(t, func() bool { return isClosed(closed) }, 50*time.Millisecond, 5*time.Millisecond, "Close did not wait")
	go func() {
		defer close(loaded)
		load("three")
	}()
	waitClosed(t, loaded, "Close holds a lock while it waits")
	unblock.Do(func() { close(release) })
	waitClosed(t, closed, "Close did not return")

	require.NoError(t, ps.Publish("", ""))
	ps.Wait()
	assert.Equal(t, 1, lc.Stat().Keys, "a closed cache calls no handlers")
	assert.Equal(t, int32(2), calls.Load())
}

// Close reset the size of a load counted during its eviction callback
func TestExpirableCache_CloseKeepsSizeOfLoadInFlight(t *testing.T) {
	o := NewOpts[*heldValue]()
	inEvict, releaseEvict := make(chan struct{}), make(chan struct{})
	inStore, releaseStore := make(chan struct{}), make(chan struct{})
	var holdEvict, holdStore, unblockEvict, unblockStore sync.Once
	defer unblockEvict.Do(func() { close(releaseEvict) })
	defer unblockStore.Do(func() { close(releaseStore) })
	c, err := NewExpirableCache(o.TTL(0), o.OnEvicted(func(key string, _ *heldValue) {
		if key == "a" {
			holdEvict.Do(func() { close(inEvict); <-releaseEvict })
		}
	}))
	require.NoError(t, err)
	_, err = c.Get("a", func() (*heldValue, error) { return &heldValue{v: "0123456789"}, nil })
	require.NoError(t, err)

	loaded, closed := make(chan struct{}), make(chan struct{})
	b := &heldValue{v: "abcdefghij", hold: func() { holdStore.Do(func() { close(inStore); <-releaseStore }) }}
	go func() {
		defer close(loaded)
		_, _ = c.Get("b", func() (*heldValue, error) { return b, nil })
	}()
	waitClosed(t, inStore, "store did not reach the limit checks")
	go func() {
		defer close(closed)
		_ = c.Close()
	}()
	waitClosed(t, inEvict, "Close did not reach OnEvicted")
	unblockStore.Do(func() { close(releaseStore) })
	require.Eventually(t, func() bool { return c.currentSize.Load() == 20 }, 5*time.Second, time.Millisecond,
		"store did not count the size of b")
	unblockEvict.Do(func() { close(releaseEvict) })
	waitClosed(t, closed, "Close did not return")
	waitClosed(t, loaded, "Get did not return")

	assert.Equal(t, []string{"b"}, c.Keys())
	assert.Equal(t, int64(10), c.Stat().Size)
}

func TestExpirableCache_ShortTTL(t *testing.T) {
	o := NewOpts[string]()

	for _, ttl := range []time.Duration{1, 99} {
		_, err := NewExpirableCache(o.TTL(ttl))
		require.EqualError(t, err, fmt.Sprintf("ttl %v is too short, the minimum is 100ns", ttl))
	}
	_, err := New[string]("mem://expirable?ttl=1ns")
	require.ErrorContains(t, err, "ttl 1ns is too short")

	for _, opts := range [][]Option[string]{{o.TTL(0)}, {o.TTL(1), o.TTL(time.Minute)}} {
		c, err := NewExpirableCache(opts...)
		require.NoError(t, err)
		require.NoError(t, c.Close())
	}
}
