package lcw

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScache_Get(t *testing.T) {
	lru, err := NewLruCache[[]byte]()
	require.NoError(t, err)
	lc := NewScache[[]byte](lru)
	defer lc.Close()

	var coldCalls atomic.Int32

	res, err := lc.Get(NewKey("site").ID("key"), func() ([]byte, error) {
		coldCalls.Add(1)
		return []byte("result"), nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result", string(res))
	assert.Equal(t, int32(1), coldCalls.Load())

	res, err = lc.Get(NewKey("site").ID("key"), func() ([]byte, error) {
		coldCalls.Add(1)
		return []byte("result"), nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result", string(res))
	assert.Equal(t, int32(1), coldCalls.Load())

	lc.Flush(Flusher("site"))

	_, err = lc.Get(NewKey("site").ID("key"), func() ([]byte, error) {
		return nil, fmt.Errorf("err")
	})
	assert.Error(t, err)
}

func TestScache_Scopes(t *testing.T) {
	lru, err := NewLruCache[[]byte]()
	require.NoError(t, err)
	lc := NewScache[[]byte](lru)
	defer lc.Close()

	res, err := lc.Get(NewKey("site").ID("key").Scopes("s1", "s2"), func() ([]byte, error) {
		return []byte("value"), nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "value", string(res))

	res, err = lc.Get(NewKey("site").ID("key2").Scopes("s2"), func() ([]byte, error) {
		return []byte("value2"), nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "value2", string(res))

	assert.Equal(t, 2, len(lc.lc.Keys()))
	lc.Flush(Flusher("site").Scopes("s1"))
	assert.Equal(t, 1, len(lc.lc.Keys()))

	_, err = lc.Get(NewKey("site").ID("key2").Scopes("s2"), func() ([]byte, error) {
		assert.Fail(t, "should stay")
		return nil, nil
	})
	assert.NoError(t, err)
	res, err = lc.Get(NewKey("site").ID("key").Scopes("s1", "s2"), func() ([]byte, error) {
		return []byte("value-upd"), nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "value-upd", string(res), "was deleted, update")

	assert.Equal(t, CacheStat{Hits: 1, Misses: 3, Keys: 2, Size: 15, Errors: 0}, lc.Stat())
}

func TestScache_Flush(t *testing.T) {
	lru, err := NewLruCache[[]byte]()
	require.NoError(t, err)
	lc := NewScache[[]byte](lru)

	addToCache := func(id string, scopes ...string) {
		res, err := lc.Get(NewKey("site").ID(id).Scopes(scopes...), func() ([]byte, error) {
			return []byte("value" + id), nil
		})
		require.NoError(t, err)
		require.Equal(t, "value"+id, string(res))
	}

	init := func() {
		lc.Flush(Flusher("site"))
		addToCache("key1", "s1", "s2")
		addToCache("key2", "s1", "s2", "s3")
		addToCache("key3", "s1", "s2", "s3")
		addToCache("key4", "s2", "s3")
		addToCache("key5", "s2")
		addToCache("key6")
		addToCache("key7", "s4", "s3")
		require.Equal(t, 7, len(lc.lc.Keys()), "cache init")
	}

	tbl := []struct {
		scopes []string
		left   int
		msg    string
	}{
		{[]string{}, 0, "full flush, no scopes"},
		{[]string{"s0"}, 7, "flush wrong scope"},
		{[]string{"s1"}, 4, "flush s1 scope"},
		{[]string{"s2", "s1"}, 2, "flush s2+s1 scope"},
		{[]string{"s1", "s2"}, 2, "flush s1+s2 scope"},
		{[]string{"s1", "s2", "s4"}, 1, "flush s1+s2+s4 scope"},
		{[]string{"s1", "s2", "s3"}, 1, "flush s1+s2+s3 scope"},
		{[]string{"s1", "s2", "ss"}, 2, "flush s1+s2+wrong scope"},
	}

	for i, tt := range tbl {
		tt := tt
		i := i
		t.Run(tt.msg, func(t *testing.T) {
			init()
			lc.Flush(Flusher("site").Scopes(tt.scopes...))
			assert.Equal(t, tt.left, len(lc.lc.Keys()), "keys size, %s #%d", tt.msg, i)
		})
	}
}

// a value loaded while a matching Flush runs may predate the change the Flush is for, so it must not stay cached
func TestScache_FlushDuringLoad(t *testing.T) {
	lru, err := NewLruCache[[]byte]()
	require.NoError(t, err)
	lc := NewScache[[]byte](lru)
	key := NewKey("site").ID("post1").Scopes("s1")

	// load key while flush runs, and return what the Get got
	loadDuring := func(flush FlusherRequest) []byte {
		started, release := make(chan struct{}), make(chan struct{})
		done := make(chan []byte)
		go func() {
			res, err := lc.Get(key, func() ([]byte, error) {
				close(started)
				<-release
				return []byte("before"), nil
			})
			assert.NoError(t, err)
			done <- res
		}()
		<-started
		lc.Flush(flush)
		close(release)
		return <-done
	}
	reload := func() []byte {
		res, err := lc.Get(key, func() ([]byte, error) { return []byte("after"), nil })
		require.NoError(t, err)
		return res
	}

	assert.Equal(t, "before", string(loadDuring(Flusher("site").Scopes("s1"))), "the caller gets what it loaded")
	assert.Equal(t, "after", string(reload()), "the value loaded during the flush was not kept")

	lc.Flush(Flusher("site"))
	assert.Equal(t, "before", string(loadDuring(Flusher("site"))), "the caller gets what it loaded")
	assert.Equal(t, "after", string(reload()), "a flush of the whole partition drops it too")

	for _, flush := range []FlusherRequest{Flusher("site").Scopes("s2"), Flusher("other").Scopes("s1")} {
		lc.Flush(Flusher("site"))
		assert.Equal(t, "before", string(loadDuring(flush)))
		assert.Equal(t, "before", string(reload()), "a flush of other keys keeps the value, %+v", flush)
	}
}

// the record of a load in progress is gone once the load ends, whether it succeeds, fails or panics
func TestScache_LoadRecordReleased(t *testing.T) {
	lru, err := NewLruCache[[]byte]()
	require.NoError(t, err)
	lc := NewScache[[]byte](lru)
	key := NewKey("site").ID("post1")
	records := func() int {
		lc.mu.Lock()
		defer lc.mu.Unlock()
		return len(lc.loads)
	}

	_, err = lc.Get(key, func() ([]byte, error) { return nil, fmt.Errorf("failed") })
	require.EqualError(t, err, "failed")
	assert.Equal(t, 0, records(), "after an error")

	assert.Panics(t, func() {
		_, _ = lc.Get(key, func() ([]byte, error) { panic("loader") })
	})
	assert.Equal(t, 0, records(), "after a panic")

	_, err = lc.Get(key, func() ([]byte, error) { return []byte("value"), nil })
	require.NoError(t, err)
	assert.Equal(t, 0, records(), "after a load")
}

func TestScache_FlushReachesOtherInstances(t *testing.T) {
	o := NewOpts[[]byte]()
	makeCaches := map[string]func(ps *mockPubSub) (LoadingCache[[]byte], error){
		"LruCache": func(ps *mockPubSub) (LoadingCache[[]byte], error) { return NewLruCache(o.EventBus(ps)) },
		"ExpirableCache": func(ps *mockPubSub) (LoadingCache[[]byte], error) {
			return NewExpirableCache(o.EventBus(ps), o.TTL(time.Hour))
		},
	}
	for name, makeCache := range makeCaches {
		t.Run(name, func(t *testing.T) {
			ps := &mockPubSub{}
			lcA, err := makeCache(ps)
			require.NoError(t, err)
			defer lcA.Close()
			lcB, err := makeCache(ps)
			require.NoError(t, err)
			defer lcB.Close()
			a, b := NewScache[[]byte](lcA), NewScache[[]byte](lcB)

			load := func(c *Scache[[]byte], key Key, val string) string {
				res, err := c.Get(key, func() ([]byte, error) { return []byte(val), nil })
				require.NoError(t, err)
				return string(res)
			}
			post := NewKey("site").ID("post").Scopes("site", "post-url")
			other := NewKey("site").ID("other").Scopes("site", "other-url")
			otherSite := NewKey("site2").ID("post").Scopes("site2", "post-url")
			for _, k := range []Key{post, other, otherSite} {
				load(b, k, "old")
			}
			require.Empty(t, lcA.Keys(), "the flushing instance holds no keys")

			a.Flush(Flusher("site").Scopes("post-url"))
			ps.Wait()
			assert.Equal(t, "new", load(b, post, "new"), "the matching key is gone from the other instance")
			assert.Equal(t, "old", load(b, other, "new"), "a key of another scope stays")
			assert.Equal(t, "old", load(b, otherSite, "new"), "a key of another partition stays")

			a.Flush(Flusher("site"))
			ps.Wait()
			assert.Equal(t, "new", load(b, other, "new"), "a flush of the whole partition reaches it too")
			assert.Equal(t, "old", load(b, otherSite, "new"))

			lcB.Delete(otherSite.String())
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan string)
			go func() {
				res, err := b.Get(otherSite, func() ([]byte, error) {
					close(started)
					<-release
					return []byte("during"), nil
				})
				assert.NoError(t, err)
				done <- string(res)
			}()
			<-started
			a.Flush(Flusher("site2").Scopes("post-url"))
			ps.Wait()
			close(release)
			assert.Equal(t, "during", <-done, "the caller gets what it loaded")
			assert.Equal(t, "after", load(b, otherSite, "after"), "the value loaded during the flush was not kept")

			flushEvents := 0
			for _, k := range ps.CalledKeys() {
				if strings.HasPrefix(k, flushPrefix) {
					flushEvents++
				}
			}
			assert.Equal(t, 3, flushEvents, "one event per Flush, the receiving instance sends none back")
		})
	}
}

func eachBusCache(t *testing.T, test func(t *testing.T, makeCache func(opts ...Option[[]byte]) (LoadingCache[[]byte], error))) {
	t.Run("LruCache", func(t *testing.T) {
		test(t, func(opts ...Option[[]byte]) (LoadingCache[[]byte], error) { return NewLruCache(opts...) })
	})
	t.Run("ExpirableCache", func(t *testing.T) {
		test(t, func(opts ...Option[[]byte]) (LoadingCache[[]byte], error) {
			return NewExpirableCache(append(opts, NewOpts[[]byte]().TTL(time.Hour))...)
		})
	})
}

func TestScache_MissedEvents(t *testing.T) {
	o := NewOpts[[]byte]()
	eachBusCache(t, func(t *testing.T, makeCache func(opts ...Option[[]byte]) (LoadingCache[[]byte], error)) {
		ps := &mockPubSub{}
		evicted, release := make(chan string, 10), make(chan struct{})
		lc, err := makeCache(o.EventBus(ps), o.OnEvicted(func(key string, _ []byte) {
			evicted <- key
			<-release
		}))
		require.NoError(t, err)
		defer lc.Close()
		var unblock sync.Once
		defer unblock.Do(func() { close(release) })
		c := NewScache[[]byte](lc)
		load := func(key Key, val string) string {
			res, err := c.Get(key, func() ([]byte, error) { return []byte(val), nil })
			require.NoError(t, err)
			return string(res)
		}
		one, two, loading := NewKey("site").ID("one"), NewKey("site2").ID("two").Scopes("s"), NewKey("site").ID("three")
		load(one, "old")
		load(two, "old")
		started, finish, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			res, err := c.Get(loading, func() ([]byte, error) {
				close(started)
				<-finish
				return []byte("during"), nil
			})
			assert.NoError(t, err)
			assert.Equal(t, []byte("during"), res, "the caller gets what it loaded")
		}()
		waitClosed(t, started, "the load did not start")

		require.NoError(t, ps.Publish("", ""))
		ps.Wait()
		assert.Equal(t, 0, lc.Stat().Keys)
		assert.Equal(t, int64(0), lc.Stat().Size)
		assert.Equal(t, "new", load(one, "new"))
		close(finish)
		waitClosed(t, done, "Get waits for OnEvicted")
		assert.Equal(t, "new", load(loading, "new"), "a value that was loading is not kept")
		assert.Equal(t, "new", load(one, "newer"), "a value loaded after the reconnect stays")

		unblock.Do(func() { close(release) })
		keys := make([]string, 0, 3)
		for len(keys) < 3 {
			select {
			case key := <-evicted:
				keys = append(keys, key)
			case <-time.After(5 * time.Second):
				require.FailNow(t, "no OnEvicted call", "got %v", keys)
			}
		}
		assert.ElementsMatch(t, []string{one.String(), two.String(), loading.String()}, keys)
		assert.Equal(t, []string{""}, ps.CalledKeys(), "the removals are not published")
	})
}

func TestScache_KeyEventDuringLoad(t *testing.T) {
	o := NewOpts[[]byte]()
	eachBusCache(t, func(t *testing.T, makeCache func(opts ...Option[[]byte]) (LoadingCache[[]byte], error)) {
		ps := &mockPubSub{}
		lc, err := makeCache(o.EventBus(ps))
		require.NoError(t, err)
		defer lc.Close()
		c := NewScache[[]byte](lc)
		key, other := NewKey("site").ID("key"), NewKey("site").ID("other")
		load := func(key Key, val string, during func()) string {
			res, err := c.Get(key, func() ([]byte, error) {
				during()
				return []byte(val), nil
			})
			require.NoError(t, err)
			return string(res)
		}
		publishKey := func() {
			require.NoError(t, ps.Publish("another instance", key.String()))
			ps.Wait()
		}

		assert.Equal(t, "old", load(key, "old", publishKey), "the caller gets what it loaded")
		assert.Equal(t, "new", load(key, "new", func() {}), "the value is not kept")
		lc.Delete(key.String())
		assert.Equal(t, "first", load(other, "first", publishKey))
		assert.Equal(t, "first", load(other, "second", func() {}), "an event for another key does not matter")
		assert.Equal(t, 3, len(ps.CalledKeys()), "only Delete publishes: %v", ps.CalledKeys())
	})
}

func TestScache_MissedEventsWithoutScache(t *testing.T) {
	o := NewOpts[string]()
	ps := &mockPubSub{}
	lru, err := NewLruCache(o.EventBus(ps))
	require.NoError(t, err)
	expirable, err := NewExpirableCache(o.EventBus(ps), o.TTL(time.Hour))
	require.NoError(t, err)
	defer expirable.Close()
	for _, c := range []LoadingCache[string]{lru, expirable} {
		for _, key := range []string{"", "key"} {
			_, err = c.Get(key, func() (string, error) { return "val", nil })
			require.NoError(t, err)
		}
	}

	require.NoError(t, ps.Publish("", ""))
	ps.Wait()
	assert.ElementsMatch(t, []string{"", "key"}, lru.Keys())
	assert.ElementsMatch(t, []string{"", "key"}, expirable.Keys())
	assert.Equal(t, []string{""}, ps.CalledKeys())

	lru.Delete("key")
	ps.Wait()
	assert.Equal(t, []string{""}, expirable.Keys(), "a removal still reaches the other instance")
}

func TestScache_FlushEmptyScopeReachesOtherInstances(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[[]byte]()
	lcA, err := NewLruCache(o.EventBus(ps))
	require.NoError(t, err)
	lcB, err := NewLruCache(o.EventBus(ps))
	require.NoError(t, err)
	a, b := NewScache[[]byte](lcA), NewScache[[]byte](lcB)
	for _, c := range []*Scache[[]byte]{a, b} {
		for _, k := range []Key{NewKey("p").ID("one").Scopes("s1"), NewKey("p").ID("two").Scopes("s1", "")} {
			_, err = c.Get(k, func() ([]byte, error) { return []byte("value"), nil })
			require.NoError(t, err)
		}
	}

	a.Flush(Flusher("p").Scopes(""))
	ps.Wait()
	assert.Equal(t, []string{NewKey("p").ID("one").Scopes("s1").String()}, lcA.Keys())
	assert.Equal(t, []string{NewKey("p").ID("one").Scopes("s1").String()}, lcB.Keys())
}

func TestScache_FlushDuringClose(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[[]byte]()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	lcA, err := NewExpirableCache(o.EventBus(ps), o.TTL(time.Hour), o.OnEvicted(func(string, []byte) {
		once.Do(func() {
			close(entered)
			<-release
		})
	}))
	require.NoError(t, err)
	lcB, err := NewExpirableCache(o.EventBus(ps), o.TTL(time.Hour))
	require.NoError(t, err)
	defer lcB.Close()
	a, b := NewScache[[]byte](lcA), NewScache[[]byte](lcB)
	load := func(c *Scache[[]byte], id string) {
		_, err := c.Get(NewKey("site").ID(id).Scopes("s1"), func() ([]byte, error) { return []byte("value"), nil })
		require.NoError(t, err)
	}
	load(a, "held-by-both")
	load(b, "held-by-both")
	load(b, "held-by-b")

	flushed := make(chan struct{})
	go func() {
		a.Flush(Flusher("site").Scopes("s1"))
		close(flushed)
	}()
	<-entered
	closed := make(chan struct{})
	go func() {
		_ = lcA.Close()
		close(closed)
	}()
	require.Eventually(t, lcA.closed.Load, time.Second, time.Millisecond, "Close has started")
	close(release)
	<-flushed
	<-closed
	ps.Wait()
	assert.Empty(t, lcB.Keys(), "the other instance removed the key only it held")
}

func TestScache_FlushEventWithoutScache(t *testing.T) {
	ps := &mockPubSub{}
	o := NewOpts[[]byte]()
	lcA, err := NewLruCache(o.EventBus(ps))
	require.NoError(t, err)
	lcB, err := NewLruCache(o.EventBus(ps))
	require.NoError(t, err)
	a := NewScache[[]byte](lcA)
	_, err = lcB.Get("plain", func() ([]byte, error) { return []byte("value"), nil })
	require.NoError(t, err)

	a.Flush(Flusher("site"))
	ps.Wait()
	assert.Equal(t, []string{"plain"}, lcB.Keys())
}

func TestScache_FlushFailed(t *testing.T) {
	lru, err := NewLruCache[[]byte]()
	require.NoError(t, err)
	lc := NewScache[[]byte](lru)

	val, err := lc.Get(NewKey("site").ID("invalid-composite"), func() ([]byte, error) {
		return []byte("value"), nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "value", string(val))
	assert.Equal(t, 1, len(lc.lc.Keys()))

	lc.Flush(Flusher("site").Scopes("invalid-composite"))
	assert.Equal(t, 1, len(lc.lc.Keys()))
}

func TestScope_Key(t *testing.T) {
	tbl := []struct {
		key       string
		partition string
		scopes    []string
		full      string
	}{
		{"key1", "p1", []string{"s1"}, "p1@@key1@@s1"},
		{"key2", "p2", []string{"s11", "s2"}, "p2@@key2@@s11$$s2"},
		{"key3", "", []string{}, "@@key3@@"},
		{"key3", "", []string{"xx", "yyy"}, "@@key3@@xx$$yyy"},
		{"/find?url=https://example.com/a@@b", "p@1", []string{"https://example.com/a@@b", "s$$2", "100%"},
			"p%401@@/find?url=https://example.com/a%40%40b@@https://example.com/a%40%40b$$s%24%242$$100%25"},
		{"%40", "", []string{"%24"}, "@@%2540@@%2524"},
	}

	for _, tt := range tbl {
		tt := tt
		t.Run(tt.full, func(t *testing.T) {
			k := NewKey(tt.partition).ID(tt.key).Scopes(tt.scopes...)
			assert.Equal(t, tt.full, k.String())
			k, err := parseKey(tt.full)
			require.NoError(t, err)
			assert.Equal(t, tt.partition, k.partition)
			assert.Equal(t, tt.key, k.id)
			assert.Equal(t, tt.scopes, k.scopes)
		})
	}

	// without partition
	k := NewKey().ID("id1").Scopes("s1", "s2")
	assert.Equal(t, "@@id1@@s1$$s2", k.String())

	// parse invalid key strings
	_, err := parseKey("abc")
	assert.Error(t, err)
	_, err = parseKey("")
	assert.Error(t, err)
}

func TestScache_Parallel(t *testing.T) {
	var coldCalls atomic.Int32
	lru, err := NewLruCache[[]byte]()
	require.NoError(t, err)
	lc := NewScache[[]byte](lru)

	res, err := lc.Get(NewKey("site").ID("key"), func() ([]byte, error) {
		return []byte("value"), nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "value", string(res))

	wg := sync.WaitGroup{}
	for i := 0; i < 1000; i++ {
		wg.Add(1)
		i := i
		go func() {
			defer wg.Done()
			res, err := lc.Get(NewKey("site").ID("key"), func() ([]byte, error) {
				coldCalls.Add(1)
				return fmt.Appendf(nil, "result-%d", i), nil
			})
			if assert.NoError(t, err) {
				assert.Equal(t, "value", string(res), "worker %d", i)
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(0), coldCalls.Load())
}

// ExampleScache illustrates the use of Scache on top of LruCache
func ExampleScache() {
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
	loadURL := func(url string) ([]byte, error) {
		resp, err := http.Get(url) // nolint
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		return b, nil
	}

	// fixed size LRU cache, 100 items, up to 10k in total size
	o := NewOpts[[]byte]()
	backend, err := NewLruCache(o.MaxKeys(100), o.MaxCacheSize(10*1024))
	if err != nil {
		log.Fatalf("can't make lru cache, %v", err)
	}

	cache := NewScache[[]byte](backend)

	// url not in cache, load data
	url := ts.URL + "/post/42"
	key := NewKey().ID(url).Scopes("test")
	val, err := cache.Get(key, func() (val []byte, err error) {
		return loadURL(url)
	})
	if err != nil {
		log.Fatalf("can't load url %s, %v", url, err)
	}
	fmt.Println(string(val))

	// url is in cache, data is not loaded again
	key = NewKey().ID(url).Scopes("test")
	val, err = cache.Get(key, func() (val []byte, err error) {
		return loadURL(url)
	})
	if err != nil {
		log.Fatalf("can't load url %s, %v", url, err)
	}
	fmt.Println(string(val))

	// url cached, skip load and get from the cache
	key = NewKey().ID(url).Scopes("test")
	val, err = cache.Get(key, func() (val []byte, err error) {
		return loadURL(url)
	})
	if err != nil {
		log.Fatalf("can't load url %s, %v", url, err)
	}
	fmt.Println(string(val))

	// get cache stats
	stats := cache.Stat()
	fmt.Printf("%+v\n", stats)

	// close cache and test HTTP server after all log.Fatalf are passed
	ts.Close()
	err = cache.Close()
	if err != nil {
		log.Fatalf("can't close cache %v", err)
	}

	// Output:
	// <html><body>test response</body></html>
	// <html><body>test response</body></html>
	// <html><body>test response</body></html>
	// {hits:2, misses:1, ratio:0.67, keys:1, size:39, errors:0}
}

func TestScache_FlushPartitions(t *testing.T) {
	o := NewOpts[[]byte]()
	lru, err := NewLruCache(o.MaxKeys(100))
	require.NoError(t, err)
	lc := NewScache(lru)
	defer lc.Close()

	addToCache := func(partition, id string, scopes ...string) {
		_, err := lc.Get(NewKey(partition).ID(id).Scopes(scopes...), func() ([]byte, error) {
			return []byte("value-" + partition + "-" + id), nil
		})
		require.NoError(t, err)
	}

	addToCache("site1", "key1", "s1", "shared")
	addToCache("site1", "key2", "s2")
	addToCache("site2", "key1", "s1", "shared")
	addToCache("site2", "key2", "s2")
	require.Equal(t, 4, len(lc.lc.Keys()))

	// scoped flush of one partition keeps the same scope in the other one
	lc.Flush(Flusher("site1").Scopes("shared"))
	keys := lc.lc.Keys()
	assert.Equal(t, 3, len(keys))
	assert.NotContains(t, keys, NewKey("site1").ID("key1").Scopes("s1", "shared").String())
	assert.Contains(t, keys, NewKey("site2").ID("key1").Scopes("s1", "shared").String(), "other partition kept")

	// flush with no scopes clears the whole partition and nothing else
	lc.Flush(Flusher("site1"))
	keys = lc.lc.Keys()
	assert.Equal(t, 2, len(keys))
	for _, k := range keys {
		key, err := parseKey(k)
		require.NoError(t, err)
		assert.Equal(t, "site2", key.partition, "only site2 keys left")
	}
}

func TestScache_FlushSeparatorsInKey(t *testing.T) {
	o := NewOpts[[]byte]()
	lru, err := NewLruCache(o.MaxKeys(100))
	require.NoError(t, err)
	lc := NewScache(lru)
	defer lc.Close()

	// a page URL may contain the separators used inside the key
	page := "https://example.com/a@@b$$c"
	_, err = lc.Get(NewKey("site").ID("/find?url="+page).Scopes("site", page), func() ([]byte, error) {
		return []byte("comments"), nil
	})
	require.NoError(t, err)
	_, err = lc.Get(NewKey("site").ID("/find?url=https://example.com/other").Scopes("site", "https://example.com/other"),
		func() ([]byte, error) { return []byte("other"), nil })
	require.NoError(t, err)
	require.Equal(t, 2, len(lc.lc.Keys()))

	lc.Flush(Flusher("site").Scopes(page))
	keys := lc.lc.Keys()
	assert.Equal(t, 1, len(keys), "the key of the page with separators in its URL is flushed")
	assert.Contains(t, keys, NewKey("site").ID("/find?url=https://example.com/other").Scopes("site", "https://example.com/other").String())
}
