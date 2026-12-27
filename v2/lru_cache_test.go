package lcw

import (
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/lcw/v2/eventbus"
)

func TestLruCache_MaxKeys(t *testing.T) {
	var coldCalls atomic.Int32
	o := NewOpts[string]()
	lc, err := NewLruCache(o.MaxKeys(5), o.MaxValSize(10))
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

	keys := lc.Keys()
	slices.Sort(keys)
	assert.EqualValues(t, []string{"key-0", "key-1", "key-2", "key-3", "key-4"}, keys)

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
	assert.Equal(t, 5, lc.backend.Len())

	// put to cache and make sure it cached
	res, err = lc.Get("key-Z", func() (string, error) {
		return "result-Z", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Z", res)

	res, err = lc.Get("key-Z", func() (string, error) {
		return "result-Zzzz", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Z", res, "got cached value")
	assert.Equal(t, 5, lc.backend.Len())
}

// a value loaded while Purge ran its callbacks lost its size to a reset of the counter after them
func TestLruCache_PurgeKeepsSizeOfLoadDuringCallbacks(t *testing.T) {
	var c *LruCache[string]
	c, err := NewLruCache(NewOpts[string]().OnEvicted(func(key, _ string) {
		if key != "a" {
			return
		}
		_, err := c.Get("b", func() (string, error) { return "abcdefghij", nil })
		require.NoError(t, err)
	}))
	require.NoError(t, err)
	defer c.Close()
	_, err = c.Get("a", func() (string, error) { return "0123456789", nil })
	require.NoError(t, err)

	c.Purge()

	assert.Equal(t, []string{"b"}, c.Keys())
	assert.Equal(t, int64(10), c.Stat().Size)
}

// the handler saw the size of the removed value still counted, so a value it loaded was evicted at once
func TestLruCache_LoadInOnEvicted(t *testing.T) {
	o := NewOpts[string]()
	var c *LruCache[string]
	var evicted []string
	c, err := NewLruCache(o.MaxCacheSize(10), o.OnEvicted(func(key string, _ string) {
		evicted = append(evicted, key)
		assert.Equal(t, int64(0), c.Stat().Size)
		if key == "a" {
			_, err := c.Get("b", func() (string, error) { return "abcdefghij", nil })
			require.NoError(t, err)
		}
	}))
	require.NoError(t, err)
	_, err = c.Get("a", func() (string, error) { return "0123456789", nil })
	require.NoError(t, err)

	c.Delete("a")

	assert.Equal(t, []string{"a"}, evicted)
	assert.Equal(t, []string{"b"}, c.Keys())
	assert.Equal(t, int64(10), c.Stat().Size)
}

// the handler ran inside the load that evicted the value, so a Get of the key being loaded waited for itself
func TestLruCache_ReloadInOnEvicted(t *testing.T) {
	o := NewOpts[string]()
	tbl := []struct {
		name    string
		opt     Option[string]
		keys    []string
		evicted []string
		left    []string
	}{
		{name: "no room for both, MaxCacheSize", opt: o.MaxCacheSize(10), keys: []string{"b", "a"},
			evicted: []string{"b", "a", "b"}, left: []string{"a"}},
		{name: "no room for both, MaxKeys", opt: o.MaxKeys(1), keys: []string{"b", "a"},
			evicted: []string{"b", "a", "b"}, left: []string{"a"}},
		{name: "no room for all, MaxKeys", opt: o.MaxKeys(2), keys: []string{"a", "b", "c"},
			evicted: []string{"a", "b", "c", "a"}, left: []string{"b", "c"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			var c *LruCache[string]
			var evicted []string
			load := func(key string) {
				v, err := c.Get(key, func() (string, error) { return "value " + key, nil })
				assert.NoError(t, err)
				assert.Equal(t, "value "+key, v)
			}
			c, err := NewLruCache(tt.opt, o.OnEvicted(func(key string, _ string) {
				assert.Equal(t, int64(7*len(c.Keys())), c.Stat().Size)
				evicted = append(evicted, key)
				if len(evicted) < len(tt.evicted) { // reloading every time would never end
					load(key)
				}
			}))
			require.NoError(t, err)

			done := make(chan struct{})
			go func() {
				defer close(done)
				for _, key := range tt.keys {
					load(key)
				}
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Get waits for itself")
			}
			assert.Equal(t, tt.evicted, evicted)
			assert.Equal(t, tt.left, c.Keys())
			assert.Equal(t, int64(7*len(tt.left)), c.Stat().Size)
		})
	}
}

func TestLruCache_ConcurrentReloadInOnEvicted(t *testing.T) {
	o := NewOpts[string]()
	var c *LruCache[string]
	var calls atomic.Int32
	load := func(key string) {
		v, err := c.Get(key, func() (string, error) { return "value " + key, nil })
		assert.NoError(t, err)
		assert.Equal(t, "value "+key, v)
	}
	c, err := NewLruCache(o.MaxKeys(2), o.OnEvicted(func(key string, _ string) {
		if calls.Add(1)%3 != 0 { // reloading every time would never end
			load(key)
		}
	}))
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 500; j++ {
					load(strconv.Itoa((i + j) % 5))
				}
			}()
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Get waits for itself")
	}
	assert.Len(t, c.Keys(), 2)
	assert.Equal(t, int64(14), c.Stat().Size)
}

type sizeFunc func() int

func (f sizeFunc) Size() int { return f() }

// each handler ran inside a load and waited for the load the other one ran in, if the loaded keys were gone by then
func TestLruCache_HandlersLoadKeysOfEachOther(t *testing.T) {
	o := NewOpts[string]()
	var c *LruCache[string]
	load := func(key string) {
		_, err := c.Get(key, func() (string, error) { return key, nil })
		assert.NoError(t, err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	c, err := NewLruCache(o.MaxKeys(2), o.OnEvicted(func(key string, _ string) {
		if key == "x" || key == "y" {
			return
		}
		started <- struct{}{}
		<-release
		load(map[string]string{"a": "y", "b": "x"}[key])
	}))
	require.NoError(t, err)
	load("a")
	load("b")

	done := make(chan struct{}, 2)
	for _, key := range []string{"x", "y"} {
		key := key
		go func() {
			load(key)
			done <- struct{}{}
		}()
		<-started
	}
	c.Delete("x")
	c.Delete("y")
	close(release)
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("handlers wait for each other")
		}
	}
	assert.ElementsMatch(t, []string{"x", "y"}, c.Keys())
}

// two loads that ended together both saw the cache over MaxCacheSize, and each removed an entry
func TestLruCache_ParallelLoadsEvictOneEntry(t *testing.T) {
	o := NewOpts[string]()
	c, err := NewLruCache(o.MaxCacheSize(10))
	require.NoError(t, err)

	var wg sync.WaitGroup
	for _, prefix := range []string{"a", "b"} {
		prefix := prefix
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 5000; i++ {
				_, err := c.Get(prefix+strconv.Itoa(i), func() (string, error) { return "123", nil })
				assert.NoError(t, err)
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		wg.Wait()
	}()

	maxSize := int64(0)
	for running := true; running; {
		select {
		case <-done:
			running = false
		default:
		}
		c.updateMu.Lock()
		maxSize = max(maxSize, c.currentSize.Load())
		c.updateMu.Unlock()
	}
	assert.LessOrEqual(t, maxSize, int64(10), "another load can see the cache over the limit")
	assert.Len(t, c.Keys(), 3)
	assert.Equal(t, int64(9), c.Stat().Size)
}

func TestLruCache_SizeCallsCache(t *testing.T) {
	o := NewOpts[sizeFunc]()
	c, err := NewLruCache(o.MaxKeys(2), o.MaxCacheSize(100))
	require.NoError(t, err)
	size := 10
	value := sizeFunc(func() int {
		c.Delete("no such key") // waits if Size is called with the cache locked
		return size
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, key := range []string{"a", "b", "c", "d"} {
			_, err := c.Get(key, func() (sizeFunc, error) { return value, nil })
			assert.NoError(t, err)
		}
		size = 20
		c.Delete("c")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Size called with the cache locked")
	}
	assert.Equal(t, []string{"d"}, c.Keys())
	assert.Equal(t, int64(10), c.Stat().Size, "counted as stored")
	assert.Equal(t, map[string]int64{"d": 10}, c.sizes)
}

func TestLruCache_ValueLargerThanMaxCacheSize(t *testing.T) {
	o := NewOpts[string]()
	c, err := NewLruCache(o.MaxCacheSize(10), o.OnEvicted(func(key string, _ string) {
		t.Errorf("%s evicted", key)
	}))
	require.NoError(t, err)
	for _, tt := range [][2]string{{"a", "12345"}, {"b", "1234"}, {"large", "12345678901"}} {
		key, value := tt[0], tt[1]
		v, e := c.Get(key, func() (string, error) { return value, nil })
		require.NoError(t, e)
		assert.Equal(t, value, v)
	}
	assert.ElementsMatch(t, []string{"a", "b"}, c.Keys())
	assert.Equal(t, int64(9), c.Stat().Size)

	c, err = NewLruCache(o.MaxCacheSize(10))
	require.NoError(t, err)
	_, err = c.Get("whole", func() (string, error) { return "1234567890", nil })
	require.NoError(t, err)
	assert.Equal(t, []string{"whole"}, c.Keys())
}

// a removal another cache asked for was published again, so two handlers that reload the key never stopped
func TestLruCache_ReloadInOnEvictedWithBus(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()
	load := func() (string, error) { return "value", nil }
	var evicted atomic.Int32
	caches := make([]*LruCache[string], 2)
	for i := range caches {
		i := i
		c, err := NewLruCache(o.EventBus(ps), o.OnEvicted(func(key string, _ string) {
			if evicted.Add(1) < 10 {
				_, err := caches[i].Get(key, load)
				assert.NoError(t, err)
			}
		}))
		require.NoError(t, err)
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

func TestLruCache_DeleteInOnEvictedOfBusEventIsPublished(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()
	load := func() (string, error) { return "value", nil }
	var c *LruCache[string]
	evicted := 0
	c, err := NewLruCache(o.EventBus(ps), o.OnEvicted(func(key string, _ string) {
		evicted++
		if evicted > 1 {
			return
		}
		_, err := c.Get(key, load)
		assert.NoError(t, err)
		c.Delete(key)
	}))
	require.NoError(t, err)
	_, err = c.Get("key", load)
	require.NoError(t, err)

	c.onBusEvent("another cache", "key")
	ps.Wait()

	assert.Equal(t, 2, evicted)
	assert.Equal(t, []string{"key"}, ps.CalledKeys(), "only the Delete is published")
	assert.Empty(t, c.Keys())
}

func TestLruCache_ConcurrentDeletesAndBusEvents(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()
	var evicted atomic.Int32
	c, err := NewLruCache(o.EventBus(ps), o.OnEvicted(func(string, string) { evicted.Add(1) }))
	require.NoError(t, err)
	var local []string
	for i := 0; i < 200; i++ {
		key := strconv.Itoa(i)
		_, err = c.Get(key, func() (string, error) { return "value", nil })
		require.NoError(t, err)
		if i%2 == 0 {
			local = append(local, key)
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < 800; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := strconv.Itoa(i % 200)
			if i%2 == 0 {
				c.Delete(key)
				return
			}
			c.onBusEvent("another cache", key)
		}(i)
	}
	wg.Wait()
	ps.Wait()

	assert.ElementsMatch(t, local, ps.CalledKeys(), "each local removal is published once, no other is")
	assert.Equal(t, int32(200), evicted.Load())
	assert.Equal(t, int64(0), c.Stat().Size)
}

func TestLruCache_LocalRemovalsArePublished(t *testing.T) {
	tbl := []struct {
		name      string
		remove    func(t *testing.T, c *LruCache[string])
		published []string
	}{
		{"purge", func(_ *testing.T, c *LruCache[string]) { c.Purge() }, []string{"a", "b", "c"}},
		{"invalidate", func(_ *testing.T, c *LruCache[string]) {
			c.Invalidate(func(key string) bool { return key != "b" })
		}, []string{"a", "c"}},
		{"max cache size", func(t *testing.T, c *LruCache[string]) {
			_, err := c.Get("d", func() (string, error) { return "0123456789", nil })
			require.NoError(t, err)
		}, []string{"a", "b"}},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			ps := &mockPubSub{}
			o := NewOpts[string]()
			c, err := NewLruCache(o.EventBus(ps), o.MaxCacheSize(15))
			require.NoError(t, err)
			for _, key := range []string{"a", "b", "c"} {
				_, err = c.Get(key, func() (string, error) { return "value", nil })
				require.NoError(t, err)
			}

			tt.remove(t, c)
			ps.Wait()

			assert.ElementsMatch(t, tt.published, ps.CalledKeys())
		})
	}
}

func TestLruCache_MaxKeysWithBus(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[string]()

	var coldCalls atomic.Int32
	lc1, err := NewLruCache(o.MaxKeys(5), o.MaxValSize(10), o.EventBus(ps))
	require.NoError(t, err)
	defer lc1.Close()

	lc2, err := NewLruCache(o.MaxKeys(50), o.MaxValSize(100), o.EventBus(ps))
	require.NoError(t, err)
	defer lc2.Close()

	// put 5 keys to cache1
	for i := 0; i < 5; i++ {
		i := i
		res, e := lc1.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
			coldCalls.Add(1)
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		assert.Equal(t, fmt.Sprintf("result-%d", i), res)
		assert.Equal(t, int32(i+1), coldCalls.Load())
	}
	// check if really cached
	res, err := lc1.Get("key-3", func() (string, error) {
		return "result-blah", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-3", res, "should be cached")

	assert.Equal(t, 0, len(ps.CalledKeys()), "no events")

	// put 1 key to cache2
	res, e := lc2.Get("key-1", func() (string, error) {
		return "result-111", nil
	})
	assert.NoError(t, e)
	assert.Equal(t, "result-111", res)

	// try to cache1 after maxKeys reached, will remove key-0
	res, err = lc1.Get("key-X", func() (string, error) {
		return "result-X", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-X", res)
	assert.Equal(t, 5, lc1.backend.Len())

	assert.Equal(t, 1, len(ps.CalledKeys()), "1 event, key-0 expired")

	assert.Equal(t, 1, lc2.backend.Len(), "cache2 still has key-1")

	// try to cache1 after maxKeys reached, will remove key-1
	res, err = lc1.Get("key-X2", func() (string, error) {
		return "result-X", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-X", res)

	// wait for onBusEvent goroutines to finish
	ps.Wait()

	assert.Equal(t, 2, len(ps.CalledKeys()), "2 events, cache2 doesn't publish the removal of key-1 again")
	assert.Equal(t, 0, lc2.backend.Len(), "cache2 removed key-1")
}

func TestLruCache_MaxKeysWithRedis(t *testing.T) {
	if _, ok := os.LookupEnv("ENABLE_REDIS_TESTS"); !ok {
		t.Skip("ENABLE_REDIS_TESTS env variable is not set, not expecting Redis to be ready at 127.0.0.1:6379")
	}

	var coldCalls atomic.Int32

	//nolint:gosec // not used for security	purpose
	channel := "lcw-test-" + strconv.Itoa(rand.Intn(1000000))

	redisPubSub1, err := eventbus.NewRedisPubSub("127.0.0.1:6379", channel)
	require.NoError(t, err)
	o := NewOpts[string]()
	lc1, err := NewLruCache(o.MaxKeys(5), o.MaxValSize(10), o.EventBus(redisPubSub1))
	require.NoError(t, err)
	defer lc1.Close()

	redisPubSub2, err := eventbus.NewRedisPubSub("127.0.0.1:6379", channel)
	require.NoError(t, err)
	lc2, err := NewLruCache(o.MaxKeys(50), o.MaxValSize(100), o.EventBus(redisPubSub2))
	require.NoError(t, err)
	defer lc2.Close()

	// put 5 keys to cache1
	for i := 0; i < 5; i++ {
		i := i
		res, e := lc1.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
			coldCalls.Add(1)
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		assert.Equal(t, fmt.Sprintf("result-%d", i), res)
		assert.Equal(t, int32(i+1), coldCalls.Load())
	}
	// check if really cached
	res, err := lc1.Get("key-3", func() (string, error) {
		return "result-blah", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-3", res, "should be cached")

	// put 1 key to cache2
	res, e := lc2.Get("key-1", func() (string, error) {
		return "result-111", nil
	})
	assert.NoError(t, e)
	assert.Equal(t, "result-111", res)

	// try to cache1 after maxKeys reached, will remove key-0
	res, err = lc1.Get("key-X", func() (string, error) {
		return "result-X", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-X", res)
	assert.Equal(t, 5, lc1.backend.Len())

	assert.Equal(t, 1, lc2.backend.Len(), "cache2 still has key-1")

	// try to cache1 after maxKeys reached, will remove key-1
	res, err = lc1.Get("key-X2", func() (string, error) {
		return "result-X", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-X", res)

	time.Sleep(time.Second)
	assert.Equal(t, 0, lc2.backend.Len(), "cache2 removed key-1")
	assert.NoError(t, redisPubSub1.Close())
	assert.NoError(t, redisPubSub2.Close())
}

// ExampleLruCache illustrates the use of LRU loading cache
func ExampleLruCache() {
	// set up test server for single response
	var hitCount atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() == "/post/42" && hitCount.Add(1) == 1 {
			_, _ = w.Write([]byte("<html><body>test response</body></html>"))
			return
		}
		w.WriteHeader(404)
	}))

	// load page function
	loadURL := func(url string) (string, error) {
		resp, err := http.Get(url) // nolint
		if err != nil {
			return "", err
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return "", err
		}
		return string(b), nil
	}

	// fixed size LRU cache, 100 items, up to 10k in total size
	o := NewOpts[string]()
	cache, err := NewLruCache(o.MaxKeys(100), o.MaxCacheSize(10*1024))
	if err != nil {
		log.Printf("can't make lru cache, %v", err)
	}

	// url not in cache, load data
	url := ts.URL + "/post/42"
	val, err := cache.Get(url, func() (val string, err error) {
		return loadURL(url)
	})
	if err != nil {
		log.Fatalf("can't load url %s, %v", url, err)
	}
	fmt.Println(val)

	// url is in cache, data is not loaded again
	val, err = cache.Get(url, func() (val string, err error) {
		return loadURL(url)
	})
	if err != nil {
		log.Fatalf("can't load url %s, %v", url, err)
	}
	fmt.Println(val)

	// url cached, skip load and get from the cache
	val, err = cache.Get(url, func() (val string, err error) {
		return loadURL(url)
	})
	if err != nil {
		log.Fatalf("can't load url %s, %v", url, err)
	}
	fmt.Println(val)

	// get cache stats
	stats := cache.Stat()
	fmt.Printf("%+v\n", stats)

	// close test HTTP server after all log.Fatalf are passed
	ts.Close()

	// Output:
	// <html><body>test response</body></html>
	// <html><body>test response</body></html>
	// <html><body>test response</body></html>
	// {hits:2, misses:1, ratio:0.67, keys:1, size:39, errors:0}
}

// ExampleNewLruCache matches the usage example in README.md, keeping it verified.
func ExampleNewLruCache() {
	o := NewOpts[string]()
	cache, err := NewLruCache(o.MaxKeys(500), o.MaxCacheSize(65536), o.MaxValSize(200), o.MaxKeySize(32))
	if err != nil {
		panic("failed to create cache")
	}
	defer cache.Close()

	val, err := cache.Get("key123", func() (string, error) {
		return "value123", nil // load the value from the actual source here
	})
	if err != nil {
		panic("failed to get data")
	}

	fmt.Println(val) // cached value
	// Output: value123
}
