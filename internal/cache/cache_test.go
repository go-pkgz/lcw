package cache

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadingCacheNoPurge(t *testing.T) {
	lc := NewLoadingCache()
	defer lc.Close()

	lc.Set("key1", "val1")
	assert.Equal(t, 1, lc.ItemCount())

	v, ok := lc.Get("key1")
	assert.Equal(t, "val1", v)
	assert.True(t, ok)

	v, ok = lc.Get("key2")
	assert.Empty(t, v)
	assert.False(t, ok)

	assert.Equal(t, []string{"key1"}, lc.Keys())
}

func TestLoadingCacheWithPurge(t *testing.T) {
	// callbacks run outside the cache lock, the callback state needs its own synchronization
	var mu sync.Mutex
	var evicted []string
	evictedList := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string{}, evicted...)
	}
	lc := NewLoadingCache(
		PurgeEvery(time.Millisecond*100),
		TTL(150*time.Millisecond),
		OnEvicted(func(key string, value any) {
			mu.Lock()
			defer mu.Unlock()
			evicted = append(evicted, key, value.(string))
		}),
	)
	defer lc.Close()

	lc.Set("key1", "val1")

	time.Sleep(100 * time.Millisecond) // not enough to expire
	assert.Equal(t, 1, lc.ItemCount())

	v, ok := lc.Get("key1")
	assert.Equal(t, "val1", v)
	assert.True(t, ok)

	time.Sleep(200 * time.Millisecond) // expire
	v, ok = lc.Get("key1")
	assert.False(t, ok)
	assert.Nil(t, v)

	assert.Equal(t, 0, lc.ItemCount())
	assert.Equal(t, []string{"key1", "val1"}, evictedList())

	// add new entry
	lc.Set("key2", "val2")
	assert.Equal(t, 1, lc.ItemCount())

	time.Sleep(200 * time.Millisecond) // expire key2

	// DeleteExpired, key2 deleted
	lc.DeleteExpired()
	assert.Equal(t, 0, lc.ItemCount())
	assert.Equal(t, []string{"key1", "val1", "key2", "val2"}, evictedList())
}

func TestLoadingCacheConcurrency(t *testing.T) {
	lc := NewLoadingCache()
	defer lc.Close()
	wg := sync.WaitGroup{}
	wg.Add(1000)
	for i := 0; i < 1000; i++ {
		go func(i int) {
			lc.Set(fmt.Sprintf("key-%d", i/10), fmt.Sprintf("val-%d", i/10))
			wg.Done()
		}(i)
	}
	wg.Wait()
	assert.Equal(t, 100, lc.ItemCount())
}

func TestLoadingExpired(t *testing.T) {
	lc := NewLoadingCache(TTL(time.Millisecond * 5))
	defer lc.Close()

	lc.Set("key1", "val1")
	assert.Equal(t, 1, lc.ItemCount())

	v, ok := lc.Get("key1")
	assert.Equal(t, v, "val1")
	assert.True(t, ok)

	time.Sleep(time.Millisecond * 10)  // wait for entry to expire
	assert.Equal(t, 1, lc.ItemCount()) // but not purged

	v, ok = lc.Get("key1")
	assert.Empty(t, v)
	assert.False(t, ok)
}

func TestDoubleClose(_ *testing.T) {
	lc := NewLoadingCache(TTL(time.Millisecond * 5))
	lc.Close()
	lc.Close() // don't panic in case service is already closed
}

func TestBucketsLeak(t *testing.T) {
	const n = 1_000_000

	gcAndGetAllocKb := func() int {
		stats := runtime.MemStats{}
		runtime.GC()
		runtime.ReadMemStats(&stats)
		return int(stats.Alloc / 1024)
	}

	lc := NewLoadingCache()
	allocKB := gcAndGetAllocKb()
	t.Logf("allocated before start: %dKB\n", allocKB)
	assert.Less(t, allocKB, 1024, "alloc should be less than 1024KB before we start")

	for i := 0; i < n; i++ {
		lc.Set(fmt.Sprintf("key-%d", i), fmt.Sprintf("val-%d", i))
	}
	allocKB = gcAndGetAllocKb()
	t.Logf("alloc after storing %d entries: %dKB\n", n, allocKB)
	assert.Greater(t, allocKB, 1024, "alloc should be more than 1024KB when we have a lot of entries")

	lc.RemoveAll()
	allocKB = gcAndGetAllocKb()
	t.Logf("allocated after the RemoveAll call: %dKB\n", allocKB)
	assert.Less(t, allocKB, 1024, "alloc should be less than 1024KB after the RemoveAll call")

	// Prevents optimization
	runtime.KeepAlive(lc)
}

// the callback used to deadlock on the cache lock when it called the cache
func TestLoadingCache_CallbackOutsideLock(t *testing.T) {
	var lc *LoadingCache
	var evicted []string
	lc = NewLoadingCache(TTL(10*time.Millisecond), OnEvicted(func(key string, _ any) {
		evicted = append(evicted, key)
		lc.Keys()
	}))

	lc.Set("key1", "val1")
	time.Sleep(50 * time.Millisecond)
	done := make(chan struct{})
	go func() { defer close(done); lc.DeleteExpired() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "DeleteExpired calls OnEvicted with the cache lock held")
	}
	assert.Equal(t, []string{"key1"}, evicted)
}

func TestLoadingCache_Remove(t *testing.T) {
	var evicted []string
	lc := NewLoadingCache(TTL(time.Hour), OnEvicted(func(key string, _ any) { evicted = append(evicted, key) }))
	defer lc.Close()

	lc.Set("key1", "val1")
	v, ok := lc.Remove("key1")
	assert.True(t, ok)
	assert.Equal(t, "val1", v)
	assert.Equal(t, 0, lc.ItemCount())
	assert.Empty(t, evicted, "Remove does not call OnEvicted")

	v, ok = lc.Remove("key1")
	assert.False(t, ok)
	assert.Nil(t, v)
}

func TestLoadingCache_RemoveAll(t *testing.T) {
	var evicted []string
	lc := NewLoadingCache(TTL(time.Hour), OnEvicted(func(key string, _ any) { evicted = append(evicted, key) }))
	defer lc.Close()

	lc.Set("key1", "val1")
	lc.Set("key2", "val2")
	assert.Equal(t, map[string]any{"key1": "val1", "key2": "val2"}, lc.RemoveAll())
	assert.Equal(t, 0, lc.ItemCount())
	assert.Empty(t, evicted, "RemoveAll does not call OnEvicted")
}

func TestLoadingCache_Clock(t *testing.T) {
	now := time.Now()
	lc := NewLoadingCache(TTL(time.Minute), Clock(func() time.Time { return now }))
	defer lc.Close()

	lc.Set("key1", "val1")
	_, ok := lc.Get("key1")
	assert.True(t, ok)
	now = now.Add(2 * time.Minute)
	_, ok = lc.Get("key1")
	assert.False(t, ok, "the entry expires by the clock")
}

// zero TTL expired every entry as it was set
func TestLoadingCache_ZeroTTL(t *testing.T) {
	lc := NewLoadingCache(TTL(0))
	defer lc.Close()

	lc.Set("key1", "val1")
	v, ok := lc.Get("key1")
	assert.True(t, ok, "TTL(0) keeps the entry")
	assert.Equal(t, "val1", v)
	assert.Equal(t, noEvictionTTL, lc.ttl)
}
