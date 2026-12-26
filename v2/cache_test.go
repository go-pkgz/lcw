package lcw

import (
	"errors"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNop_Get(t *testing.T) {
	var coldCalls atomic.Int32
	var c LoadingCache[string] = NewNopCache[string]()
	res, err := c.Get("key1", func() (string, error) {
		coldCalls.Add(1)
		return "result", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result", res)
	assert.Equal(t, int32(1), coldCalls.Load())

	res, err = c.Get("key1", func() (string, error) {
		coldCalls.Add(1)
		return "result2", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result2", res)
	assert.Equal(t, int32(2), coldCalls.Load())

	assert.Equal(t, CacheStat{}, c.Stat())
}

func TestNop_Peek(t *testing.T) {
	var coldCalls atomic.Int32
	c := NewNopCache[string]()
	res, err := c.Get("key1", func() (string, error) {
		coldCalls.Add(1)
		return "result", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result", res)
	assert.Equal(t, int32(1), coldCalls.Load())

	_, ok := c.Peek("key1")
	assert.False(t, ok)
}

func TestStat_String(t *testing.T) {
	s := CacheStat{Keys: 100, Hits: 60, Misses: 10, Size: 12345, Errors: 5}
	assert.Equal(t, "{hits:60, misses:10, ratio:0.86, keys:100, size:12345, errors:5}", s.String())
}

func TestCache_BadOptions(t *testing.T) {
	o := NewOpts[string]()
	tbl := []struct {
		opts []Option[string]
		want string
	}{
		{[]Option[string]{o.MaxCacheSize(-1)}, "negative max cache size"},
		{[]Option[string]{o.MaxKeySize(-1)}, "negative max key size"},
		{[]Option[string]{o.MaxKeys(-1)}, "negative max keys"},
		{[]Option[string]{o.MaxValSize(-1)}, "negative max value size"},
		{[]Option[string]{o.TTL(-1)}, "negative ttl"},
		{[]Option[string]{o.MaxKeys(1), o.MaxValSize(-1), o.TTL(-1)}, "negative max value size"},
	}

	for _, tt := range tbl {
		check := func(c LoadingCache[string], err error) {
			t.Helper()
			assert.EqualError(t, err, "failed to set cache option: "+tt.want, "%T", c)
		}
		check(NewLruCache(tt.opts...))
		check(NewExpirableCache(tt.opts...))
		check(NewRedisCache(nil, tt.opts...))
	}
}

func TestCache_Get(t *testing.T) {
	caches, teardown := cachesTestList[string](t)
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			var coldCalls atomic.Int32
			res, err := c.Get("key", func() (string, error) {
				coldCalls.Add(1)
				return "result", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, "result", res)
			assert.Equal(t, int32(1), coldCalls.Load())

			res, err = c.Get("key", func() (string, error) {
				coldCalls.Add(1)
				return "result2", nil
			})

			assert.NoError(t, err)
			assert.Equal(t, "result", res)
			assert.Equal(t, int32(1), coldCalls.Load(), "cache hit")

			_, err = c.Get("key-2", func() (string, error) {
				coldCalls.Add(1)
				return "result2", fmt.Errorf("some error")
			})
			assert.Error(t, err)
			assert.Equal(t, int32(2), coldCalls.Load(), "cache hit")

			_, err = c.Get("key-2", func() (string, error) {
				coldCalls.Add(1)
				return "result2", fmt.Errorf("some error")
			})
			assert.Error(t, err)
			assert.Equal(t, int32(3), coldCalls.Load(), "cache hit")
		})
	}
}

func TestCache_MaxValueSize(t *testing.T) {
	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList(t, o.MaxKeys(5), o.MaxValSize(10), o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			// put good size value to cache and make sure it cached
			res, err := c.Get("key-Z", func() (sizedString, error) {
				return "result-Z", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("result-Z"), res)

			res, err = c.Get("key-Z", func() (sizedString, error) {
				return "result-Zzzz", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("result-Z"), res, "got cached value")

			// put too big value to cache and make sure it is not cached
			res, err = c.Get("key-Big", func() (sizedString, error) {
				return "12345678901", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("12345678901"), res)

			res, err = c.Get("key-Big", func() (sizedString, error) {
				return "result-big", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("result-big"), res, "got not cached value")

			// put too big value to cache
			res, err = c.Get("key-Big2", func() (sizedString, error) {
				return "12345678901", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("12345678901"), res)

			res, err = c.Get("key-Big2", func() (sizedString, error) {
				return "xyz", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("xyz"), res, "too long, but not Sizer. from cache")
		})
	}
}

func TestCache_MaxCacheSize(t *testing.T) {
	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList(t, o.MaxKeys(50), o.MaxCacheSize(20), o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			// put good size value to cache and make sure it cached
			res, err := c.Get("key-Z", func() (sizedString, error) {
				return "result-Z", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("result-Z"), res)
			res, err = c.Get("key-Z", func() (sizedString, error) {
				return "result-Zzzz", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("result-Z"), res, "got cached value")
			if _, ok := c.(*RedisCache[sizedString]); !ok {
				assert.Equal(t, int64(8), c.size())
			}
			_, err = c.Get("key-Z2", func() (sizedString, error) {
				return "result-Y", nil
			})
			assert.NoError(t, err)
			if _, ok := c.(*RedisCache[sizedString]); !ok {
				assert.Equal(t, int64(16), c.size())
			}

			// this will cause removal
			_, err = c.Get("key-Z3", func() (sizedString, error) {
				return "result-Z", nil
			})
			assert.NoError(t, err)
			if _, ok := c.(*RedisCache[sizedString]); !ok {
				assert.Equal(t, int64(16), c.size())
				// Due RedisCache[sizedString] does not support MaxCacheSize this assert should be skipped
				assert.Equal(t, 2, c.keys())
			}
		})
	}
}

func TestCache_MaxCacheSizeParallel(t *testing.T) {
	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList(t, o.MaxCacheSize(123), o.MaxKeys(10000), o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			wg := sync.WaitGroup{}
			for i := 0; i < 1000; i++ {
				wg.Add(1)
				i := i
				go func() {
					//nolint:gosec // not used for security	purpose
					time.Sleep(time.Duration(rand.Intn(100)) * time.Nanosecond)
					defer wg.Done()
					res, err := c.Get(fmt.Sprintf("key-%d", i), func() (sizedString, error) {
						return sizedString(fmt.Sprintf("result-%d", i)), nil
					})
					require.NoError(t, err)
					require.Equal(t, sizedString(fmt.Sprintf("result-%d", i)), res)
				}()
			}
			wg.Wait()
			assert.True(t, c.size() <= 123 && c.size() >= 0)
			t.Log("size", c.size())
		})
	}

}

func TestCache_MaxKeySize(t *testing.T) {
	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList(t, o.MaxKeySize(5), o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			res, err := c.Get("key", func() (sizedString, error) {
				return "value", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("value"), res)

			res, err = c.Get("key", func() (sizedString, error) {
				return "valueXXX", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("value"), res, "cached")

			res, err = c.Get("key1234", func() (sizedString, error) {
				return "value", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("value"), res)

			res, err = c.Get("key1234", func() (sizedString, error) {
				return "valueXYZ", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, sizedString("valueXYZ"), res, "not cached")
		})
	}
}

func TestCache_Peek(t *testing.T) {
	caches, teardown := cachesTestList[string](t)
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			var coldCalls atomic.Int32
			res, err := c.Get("key", func() (string, error) {
				coldCalls.Add(1)
				return "result", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, "result", res)
			assert.Equal(t, int32(1), coldCalls.Load())

			r, ok := c.Peek("key")
			assert.True(t, ok)
			assert.Equal(t, "result", r)
		})
	}
}

func TestLruCache_ParallelHits(t *testing.T) {
	caches, teardown := cachesTestList[string](t)
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			var coldCalls atomic.Int32

			res, err := c.Get("key", func() (string, error) {
				return "value", nil
			})
			assert.NoError(t, err)
			assert.Equal(t, "value", res)

			wg := sync.WaitGroup{}
			for i := 0; i < 1000; i++ {
				wg.Add(1)
				i := i
				go func() {
					defer wg.Done()
					res, err := c.Get("key", func() (string, error) {
						coldCalls.Add(1)
						return fmt.Sprintf("result-%d", i), nil
					})
					require.NoError(t, err)
					require.Equal(t, "value", res)
				}()
			}
			wg.Wait()
			assert.Equal(t, int32(0), coldCalls.Load())
		})
	}
}

func TestCache_Purge(t *testing.T) {
	caches, teardown := cachesTestList[string](t)
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			var coldCalls atomic.Int32
			// fill cache
			for i := 0; i < 1000; i++ {
				i := i
				_, err := c.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
					coldCalls.Add(1)
					return fmt.Sprintf("result-%d", i), nil
				})
				require.NoError(t, err)
			}
			assert.Equal(t, int32(1000), coldCalls.Load())
			assert.Equal(t, 1000, c.keys())

			c.Purge()
			assert.Equal(t, 0, c.keys(), "all keys removed")
		})
	}
}

func TestCache_Invalidate(t *testing.T) {
	caches, teardown := cachesTestList[string](t)
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			var coldCalls atomic.Int32

			// fill cache
			for i := 0; i < 1000; i++ {
				i := i
				_, err := c.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
					coldCalls.Add(1)
					return fmt.Sprintf("result-%d", i), nil
				})
				require.NoError(t, err)
			}
			assert.Equal(t, int32(1000), coldCalls.Load())
			assert.Equal(t, 1000, c.keys())

			c.Invalidate(func(key string) bool {
				return strings.HasSuffix(key, "0")
			})

			assert.Equal(t, 900, c.keys(), "100 keys removed")
			res, err := c.Get("key-1", func() (string, error) {
				coldCalls.Add(1)
				return "result-xxx", nil
			})
			require.NoError(t, err)
			assert.Equal(t, "result-1", res, "from the cache")

			res, err = c.Get("key-10", func() (string, error) {
				coldCalls.Add(1)
				return "result-xxx", nil
			})
			require.NoError(t, err)
			assert.Equal(t, "result-xxx", res, "not from the cache")
		})
	}
}

func TestCache_Delete(t *testing.T) {
	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList[sizedString](t, o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			// fill cache
			for i := 0; i < 1000; i++ {
				i := i
				_, err := c.Get(fmt.Sprintf("key-%d", i), func() (sizedString, error) {
					return sizedString(fmt.Sprintf("result-%d", i)), nil
				})
				require.NoError(t, err)
			}
			assert.Equal(t, 1000, c.Stat().Keys)
			if _, ok := c.(*RedisCache[sizedString]); !ok {
				assert.Equal(t, int64(9890), c.Stat().Size)
			}
			c.Delete("key-2")
			assert.Equal(t, 999, c.Stat().Keys)
			if _, ok := c.(*RedisCache[sizedString]); !ok {
				assert.Equal(t, int64(9890-8), c.Stat().Size)
			}
		})
	}
}

func TestCache_DeleteWithEvent(t *testing.T) {
	var evKey string
	var evVal sizedString
	var evCount int
	onEvict := func(key string, value sizedString) {
		evKey = key
		evVal = value
		evCount++
	}

	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList(t, o.OnEvicted(onEvict), o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c

		evKey, evVal, evCount = "", "", 0
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			if _, ok := c.(*RedisCache[sizedString]); ok {
				t.Skip("RedisCache[sizedString] doesn't support delete events")
			}
			// fill cache
			for i := 0; i < 1000; i++ {
				i := i
				_, err := c.Get(fmt.Sprintf("key-%d", i), func() (sizedString, error) {
					return sizedString(fmt.Sprintf("result-%d", i)), nil
				})
				require.NoError(t, err)
			}
			assert.Equal(t, 1000, c.Stat().Keys)
			assert.Equal(t, int64(9890), c.Stat().Size)

			c.Delete("key-2")
			assert.Equal(t, 999, c.Stat().Keys)
			assert.Equal(t, "key-2", evKey)
			assert.Equal(t, sizedString("result-2"), evVal)
			assert.Equal(t, 1, evCount)
		})
	}
}

func TestCache_StatDuringGet(t *testing.T) {
	caches, teardown := cachesTestList[string](t)
	defer teardown()

	for _, c := range caches {
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			done := make(chan struct{})
			var reader sync.WaitGroup
			reader.Add(1)
			go func() {
				defer reader.Done()
				for {
					select {
					case <-done:
						return
					default:
						_ = c.Stat()
						_ = fmt.Sprint(c)
					}
				}
			}()
			var wg sync.WaitGroup
			for i := 0; i < 4; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					for j := 0; j < 25; j++ {
						key := fmt.Sprintf("key-%d-%d", i, j)
						_, err := c.Get(key, func() (string, error) { return "value", nil })
						assert.NoError(t, err)
						_, err = c.Get(key, func() (string, error) { return "other", nil })
						assert.NoError(t, err)
						_, err = c.Get("failed-"+key, func() (string, error) { return "", errors.New("failed") })
						assert.Error(t, err)
					}
				}(i)
			}
			wg.Wait()
			close(done)
			reader.Wait()
			stat := c.Stat()
			assert.Equal(t, int64(100), stat.Hits)
			assert.Equal(t, int64(100), stat.Misses)
			assert.Equal(t, int64(100), stat.Errors)
			assert.Equal(t, CacheStat{Hits: 100, Misses: 100, Errors: 100}.String(), fmt.Sprint(c), "String reports the counters")
		})
	}
}

type eagerPubSub struct{}

func (eagerPubSub) Subscribe(fn func(fromID, key string)) error {
	fn("another-cache", "key")
	return nil
}

func (eagerPubSub) Publish(string, string) error { return nil }

type failingPubSub struct{}

func (failingPubSub) Subscribe(func(fromID, key string)) error { return errors.New("subscribe failed") }

func (failingPubSub) Publish(string, string) error { return nil }

func TestExpirableCache_StringInOnEvicted(t *testing.T) {
	o := NewOpts[string]()
	var ec *ExpirableCache[string]
	var logged []string
	ec, err := NewExpirableCache(o.MaxKeys(1), o.OnEvicted(func(string, string) { logged = append(logged, fmt.Sprintf("evicted, cache %v", ec)) }))
	require.NoError(t, err)
	_, err = ec.Get("key", func() (string, error) { return "value", nil })
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		ec.Delete("key")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("formatting the cache in OnEvicted blocked")
	}
	assert.Equal(t, []string{"evicted, cache " + CacheStat{Misses: 1}.String()}, logged)
	require.NoError(t, ec.Close())
}

func TestCache_EventDuringSubscribe(t *testing.T) {
	o := NewOpts[string]()
	lc, err := NewLruCache(o.EventBus(eagerPubSub{}))
	require.NoError(t, err)
	defer lc.Close()
	ec, err := NewExpirableCache(o.EventBus(eagerPubSub{}))
	require.NoError(t, err)
	defer ec.Close()

	_, err = NewLruCache(o.EventBus(failingPubSub{}))
	require.EqualError(t, err, "can't subscribe to event bus: subscribe failed")
	_, err = NewExpirableCache(o.EventBus(failingPubSub{}))
	require.EqualError(t, err, "can't subscribe to event bus: subscribe failed")
}

func TestCache_Stats(t *testing.T) {
	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList[sizedString](t, o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			// fill cache
			for i := 0; i < 100; i++ {
				i := i
				_, err := c.Get(fmt.Sprintf("key-%d", i), func() (sizedString, error) {
					return sizedString(fmt.Sprintf("result-%d", i)), nil
				})
				require.NoError(t, err)
			}
			stats := c.Stat()
			switch c.(type) {
			case *RedisCache[sizedString]:
				assert.Equal(t, CacheStat{Hits: 0, Misses: 100, Keys: 100, Size: 0}, stats)
			default:
				assert.Equal(t, CacheStat{Hits: 0, Misses: 100, Keys: 100, Size: 890}, stats)
			}

			_, err := c.Get("key-1", func() (sizedString, error) {
				return "xyz", nil
			})
			require.NoError(t, err)
			switch c.(type) {
			case *RedisCache[sizedString]:
				assert.Equal(t, CacheStat{Hits: 1, Misses: 100, Keys: 100, Size: 0}, c.Stat())
			default:
				assert.Equal(t, CacheStat{Hits: 1, Misses: 100, Keys: 100, Size: 890}, c.Stat())
			}

			_, err = c.Get("key-1123", func() (sizedString, error) {
				return sizedString("xyz"), nil
			})
			require.NoError(t, err)
			switch c.(type) {
			case *RedisCache[sizedString]:
				assert.Equal(t, CacheStat{Hits: 1, Misses: 101, Keys: 101, Size: 0}, c.Stat())
			default:
				assert.Equal(t, CacheStat{Hits: 1, Misses: 101, Keys: 101, Size: 893}, c.Stat())
			}

			_, err = c.Get("key-9999", func() (sizedString, error) {
				return "", fmt.Errorf("err")
			})
			require.Error(t, err)
			switch c.(type) {
			case *RedisCache[sizedString]:
				assert.Equal(t, CacheStat{Hits: 1, Misses: 101, Keys: 101, Size: 0, Errors: 1}, c.Stat())
			default:
				assert.Equal(t, CacheStat{Hits: 1, Misses: 101, Keys: 101, Size: 893, Errors: 1}, c.Stat())
			}
		})
	}
}

// ExampleLoadingCache_Get illustrates creation of a cache and loading value from it
func ExampleLoadingCache_Get() {
	o := NewOpts[string]()
	c, err := NewExpirableCache(o.MaxKeys(10), o.TTL(time.Minute*30)) // make expirable cache (30m o.TTL) with up to 10 keys
	if err != nil {
		panic("can' make cache")
	}
	defer c.Close()

	// try to get from cache and because mykey is not in will put it
	_, _ = c.Get("mykey", func() (string, error) {
		fmt.Println("cache miss 1")
		return "myval-1", nil
	})

	// get from cache, func won't run because mykey in
	v, err := c.Get("mykey", func() (string, error) {
		fmt.Println("cache miss 2")
		return "myval-2", nil
	})

	if err != nil {
		panic("can't get from cache")
	}
	fmt.Printf("got %s from cache, stats: %s", v, c.Stat())
	// Output: cache miss 1
	// got myval-1 from cache, stats: {hits:1, misses:1, ratio:0.50, keys:1, size:7, errors:0}
}

// ExampleLoadingCache_Delete illustrates cache value eviction and OnEvicted function usage.
func ExampleLoadingCache_Delete() {
	// make expirable cache (30m TTL) with up to 10 keys. Set callback on eviction event
	o := NewOpts[string]()
	c, err := NewExpirableCache(o.MaxKeys(10), o.TTL(time.Minute*30), o.OnEvicted(func(key string, _ string) {
		fmt.Println("key " + key + " evicted")
	}))
	if err != nil {
		panic("can' make cache")
	}
	defer c.Close()

	// try to get from cache and because mykey is not in will put it
	_, _ = c.Get("mykey", func() (string, error) {
		return "myval-1", nil
	})

	c.Delete("mykey")
	fmt.Println("stats: " + c.Stat().String())
	// Output: key mykey evicted
	// stats: {hits:0, misses:1, ratio:0.00, keys:0, size:0, errors:0}
}

// nolint:govet //false positive due to example name
// ExampleLoadingCacheMutability illustrates changing mutable stored item outside of cache, works only for non-Redis cache.
func Example_loadingCacheMutability() {
	o := NewOpts[[]string]()
	c, err := NewExpirableCache(o.MaxKeys(10), o.TTL(time.Minute*30)) // make expirable cache (30m o.TTL) with up to 10 keys
	if err != nil {
		panic("can' make cache")
	}
	defer c.Close()

	mutableSlice := []string{"key1", "key2"}

	// put mutableSlice in "mutableSlice" cache key
	_, _ = c.Get("mutableSlice", func() ([]string, error) {
		return mutableSlice, nil
	})

	// get from cache, func won't run because mutableSlice is cached
	// value is original now
	v, _ := c.Get("mutableSlice", func() ([]string, error) {
		return nil, nil
	})
	fmt.Printf("got %v slice from cache\n", v)

	mutableSlice[0] = "another_key_1"
	mutableSlice[1] = "another_key_2"

	// get from cache, func won't run because mutableSlice is cached
	// value is changed inside the cache now because mutableSlice stored as-is, in mutable state
	v, _ = c.Get("mutableSlice", func() ([]string, error) {
		return nil, nil
	})
	fmt.Printf("got %v slice from cache after it's change outside of cache\n", v)

	// Output:
	// got [key1 key2] slice from cache
	// got [another_key_1 another_key_2] slice from cache after it's change outside of cache
}

type counts interface {
	size() int64 // cache size in bytes
	keys() int   // number of keys in cache
}

type countedCache[V any] interface {
	LoadingCache[V]
	counts
}

func cachesTestList[V any](t *testing.T, opts ...Option[V]) (c []countedCache[V], teardown func()) {
	caches := make([]countedCache[V], 0, 3)
	ec, err := NewExpirableCache(opts...)
	require.NoError(t, err, "can't make exp cache")
	caches = append(caches, ec)
	lc, err := NewLruCache(opts...)
	require.NoError(t, err, "can't make lru cache")
	caches = append(caches, lc)

	server := newTestRedisServer()
	client := redis.NewClient(&redis.Options{
		Addr: server.Addr()})
	rc, err := NewRedisCache(client, opts...)
	require.NoError(t, err, "can't make redis cache")
	caches = append(caches, rc)

	return caches, func() {
		_ = client.Close()
		_ = ec.Close()
		_ = lc.Close()
		_ = rc.Close()
		server.Close()
	}
}

type sizedString string

func (s sizedString) Size() int { return len(s) }

func (s sizedString) MarshalBinary() (data []byte, err error) {
	return []byte(s), nil
}

// mockPubSub delivers each published key to every subscriber in its own goroutine.
// Wait tracks the deliveries with a condition variable instead of sync.WaitGroup because
// the cache publishes from its own eviction goroutine, so Publish can run while a test
// is in Wait, and a WaitGroup must not get Add on a zero counter concurrently with Wait.
type mockPubSub struct {
	calledKeys []string
	fns        []func(fromID, key string)
	pending    int        // deliveries started and not yet returned
	idle       *sync.Cond // signaled when pending drops to zero, created on first use
	sync.Mutex
}

func (m *mockPubSub) CalledKeys() []string {
	m.Lock()
	defer m.Unlock()
	return m.calledKeys
}

func (m *mockPubSub) Subscribe(fn func(fromID, key string)) error {
	m.Lock()
	defer m.Unlock()
	m.fns = append(m.fns, fn)
	return nil
}

func (m *mockPubSub) Publish(fromID, key string) error {
	m.Lock()
	defer m.Unlock()
	m.calledKeys = append(m.calledKeys, key)
	for _, fn := range m.fns {
		fn := fn
		m.pending++
		// run in goroutine to prevent deadlock
		go func() {
			fn(fromID, key)
			m.Lock()
			defer m.Unlock()
			m.pending--
			if m.pending == 0 {
				m.idleCond().Broadcast()
			}
		}()
	}
	return nil
}

// Wait blocks until every delivery started so far has returned
func (m *mockPubSub) Wait() {
	m.Lock()
	defer m.Unlock()
	for m.pending > 0 {
		m.idleCond().Wait()
	}
}

// idleCond returns the condition variable for pending, the caller must hold the lock
func (m *mockPubSub) idleCond() *sync.Cond {
	if m.idle == nil {
		m.idle = sync.NewCond(&m.Mutex)
	}
	return m.idle
}

func TestCache_ConcurrentSameKeyLoad(t *testing.T) {
	o := NewOpts[sizedString]()
	caches, teardown := cachesTestList(t, o.MaxKeys(50), o.MaxCacheSize(1000),
		o.StrToV(func(s string) sizedString { return sizedString(s) }))
	defer teardown()

	for _, c := range caches {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			var coldCalls atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})

			for i := 0; i < 10; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					res, err := c.Get("key", func() (sizedString, error) {
						coldCalls.Add(1)
						time.Sleep(10 * time.Millisecond) // make the overlap wide enough
						return sizedString("result"), nil
					})
					assert.NoError(t, err)
					assert.Equal(t, sizedString("result"), res)
				}()
			}
			close(start)
			wg.Wait()

			assert.Equal(t, int32(1), coldCalls.Load(), "loaded once for all callers")
			assert.Equal(t, 1, c.Stat().Keys)
			assert.Equal(t, int64(1), c.Stat().Misses, "one miss counted")
		})
	}
}

func TestCache_ConcurrentSameKeySizeAccounting(t *testing.T) {
	// concurrent cold loads used to add the value size once per caller, overflowing maxCacheSize
	// and leaving the lru eviction loop spinning over an empty cache
	o := NewOpts[sizedString]()
	lc, err := NewLruCache(o.MaxKeys(50), o.MaxCacheSize(10))
	require.NoError(t, err)
	defer lc.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, e := lc.Get("key", func() (sizedString, error) {
					time.Sleep(10 * time.Millisecond)
					return sizedString("123456"), nil
				})
				assert.NoError(t, e)
			}()
		}
		wg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.Fail(t, "concurrent loads hang, size accounting overflowed")
	}

	assert.Equal(t, int64(6), lc.Stat().Size, "size counted once")
	assert.Equal(t, 1, lc.Stat().Keys)
}

func TestCache_MaxKeysZeroUnlimited(t *testing.T) {
	// MaxKeys(0) is documented as unlimited, it used to reject every insert in the expirable cache
	// and fail the lru cache construction
	o := NewOpts[string]()
	ec, err := NewExpirableCache(o.MaxKeys(0))
	require.NoError(t, err)
	defer ec.Close()

	lc, err := NewLruCache(o.MaxKeys(0))
	require.NoError(t, err)
	defer lc.Close()

	for _, c := range []countedCache[string]{ec, lc} {
		c := c
		t.Run(strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1), func(t *testing.T) {
			var coldCalls atomic.Int32
			for i := 0; i < 2; i++ {
				_, err := c.Get("key", func() (string, error) {
					coldCalls.Add(1)
					return "value", nil
				})
				require.NoError(t, err)
			}
			assert.Equal(t, int32(1), coldCalls.Load(), "second get from cache")
			assert.Equal(t, 1, c.Stat().Keys)

			for i := 0; i < 100; i++ {
				_, err := c.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
					return "value", nil
				})
				require.NoError(t, err)
			}
			assert.Equal(t, 101, c.Stat().Keys, "no limit applied")
		})
	}
}

func TestCache_LoaderPanicReleasesWaiters(t *testing.T) {
	// a panicking loader used to release waiters with a zero value and no error,
	// so they silently treated it as a successful load
	o := NewOpts[string]()
	lc, err := NewLruCache(o.MaxKeys(50))
	require.NoError(t, err)
	defer lc.Close()

	leaderIn, release := make(chan struct{}), make(chan struct{})
	var waiterEntered, waiterLoaded int32
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			assert.NotNil(t, recover(), "panic still propagates to the caller that loaded")
		}()
		_, _ = lc.Get("key", func() (string, error) {
			close(leaderIn)
			<-release // held until the waiter is in, so it joins this load instead of starting its own
			panic("loader blew up")
		})
	}()

	<-leaderIn
	done := make(chan struct{})
	var waiterVal string
	var waiterErr error
	go func() {
		defer close(done)
		atomic.StoreInt32(&waiterEntered, 1)
		waiterVal, waiterErr = lc.Get("key", func() (string, error) {
			atomic.StoreInt32(&waiterLoaded, 1)
			return "should not be called", nil
		})
	}()

	require.Eventually(t, func() bool { return atomic.LoadInt32(&waiterEntered) == 1 },
		5*time.Second, time.Millisecond, "waiter goroutine did not start")
	runtime.Gosched()
	time.Sleep(50 * time.Millisecond) // let the waiter reach the load group
	close(release)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.Fail(t, "waiter not released after the loader panicked")
	}
	wg.Wait()

	require.Zero(t, atomic.LoadInt32(&waiterLoaded), "waiter joined the in-flight load")
	require.ErrorIs(t, waiterErr, ErrLoaderPanic, "waiter gets an error, not a silent zero value")
	assert.Empty(t, waiterVal)
	assert.Equal(t, 0, lc.Stat().Keys, "nothing cached")
}

// TestCache_LimitsInclusive checks that every limit admits a key or value of exactly the configured size
func TestCache_LimitsInclusive(t *testing.T) {
	o := NewOpts[sizedString]()
	strToV := o.StrToV(func(s string) sizedString { return sizedString(s) })

	tbl := []struct {
		name    string
		opts    []Option[sizedString]
		entries map[string]sizedString // all of them are expected to be cached
		noRedis bool                   // redis ignores MaxCacheSize
	}{
		{name: "value of exactly MaxValSize", opts: []Option[sizedString]{o.MaxValSize(10)},
			entries: map[string]sizedString{"key": "1234567890"}},
		{name: "key of exactly MaxKeySize", opts: []Option[sizedString]{o.MaxKeySize(5)},
			entries: map[string]sizedString{"12345": "value"}},
		{name: "exactly MaxKeys keys", opts: []Option[sizedString]{o.MaxKeys(2)},
			entries: map[string]sizedString{"key1": "value1", "key2": "value2"}},
		{name: "values filling exactly MaxCacheSize", opts: []Option[sizedString]{o.MaxCacheSize(16)},
			entries: map[string]sizedString{"key1": "12345678", "key2": "abcdefgh"}, noRedis: true},
	}

	for _, tt := range tbl {
		caches, teardown := cachesTestList(t, append(tt.opts, strToV)...)
		for _, c := range caches {
			name := strings.Replace(fmt.Sprintf("%T", c), "*lcw.", "", 1)
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				if _, ok := c.(*RedisCache[sizedString]); ok && tt.noRedis {
					t.Skip("not supported by redis")
				}
				for k, v := range tt.entries {
					_, err := c.Get(k, func() (sizedString, error) { return v, nil })
					require.NoError(t, err)
				}
				for k, v := range tt.entries {
					res, err := c.Get(k, func() (sizedString, error) { return "not-cached", nil })
					require.NoError(t, err)
					assert.Equal(t, v, res, "key %q expected to be cached", k)
				}
			})
		}
		teardown()
	}
}
