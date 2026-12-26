package lcw

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	mrserver "github.com/alicebob/miniredis/v2/server"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestRedisServer starts a miniredis server.
func newTestRedisServer() *miniredis.Miniredis {
	mr, err := miniredis.Run()
	if err != nil {
		panic(err)
	}

	return mr
}

func TestExpirableRedisCache(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{
		Addr: server.Addr()})
	defer client.Close()
	o := NewOpts[string]()
	rc, err := NewRedisCache(client, o.MaxKeys(5), o.TTL(time.Second*6))
	require.NoError(t, err)
	defer rc.Close()
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		i := i
		_, e := rc.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		server.FastForward(1000 * time.Millisecond)
	}

	assert.Equal(t, 5, rc.Stat().Keys)
	assert.Equal(t, int64(5), rc.Stat().Misses)

	keys := rc.Keys()
	slices.Sort(keys)
	assert.EqualValues(t, []string{"key-0", "key-1", "key-2", "key-3", "key-4"}, keys)

	_, e := rc.Get("key-xx", func() (string, error) {
		return "result-xx", nil
	})
	assert.NoError(t, e)
	assert.Equal(t, 5, rc.Stat().Keys)
	assert.Equal(t, int64(6), rc.Stat().Misses)

	server.FastForward(1000 * time.Millisecond)
	assert.Equal(t, 4, rc.Stat().Keys)

	server.FastForward(4000 * time.Millisecond)
	assert.Equal(t, 0, rc.keys())

}

func TestRedisCache(t *testing.T) {
	var coldCalls atomic.Int32

	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{
		Addr: server.Addr()})
	defer client.Close()
	o := NewOpts[string]()
	rc, err := NewRedisCache(client, o.MaxKeys(5), o.MaxValSize(10), o.MaxKeySize(10))
	require.NoError(t, err)
	defer rc.Close()
	// put 5 keys to cache
	for i := 0; i < 5; i++ {
		i := i
		res, e := rc.Get(fmt.Sprintf("key-%d", i), func() (string, error) {
			coldCalls.Add(1)
			return fmt.Sprintf("result-%d", i), nil
		})
		assert.NoError(t, e)
		assert.Equal(t, fmt.Sprintf("result-%d", i), res)
		assert.Equal(t, int32(i+1), coldCalls.Load())
	}

	// check if really cached
	res, err := rc.Get("key-3", func() (string, error) {
		return "result-blah", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-3", res, "should be cached")

	// try to cache after maxKeys reached
	res, err = rc.Get("key-X", func() (string, error) {
		return "result-X", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-X", res)
	assert.Equal(t, int64(5), rc.backend.DBSize(context.Background()).Val())

	// the cache is full, make sure the value is not cached
	res, err = rc.Get("key-Z", func() (string, error) {
		return "result-Z", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Z", res)

	res, err = rc.Get("key-Z", func() (string, error) {
		return "result-Zzzz", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Zzzz", res, "got non-cached value")
	assert.Equal(t, 5, rc.keys())

	res, err = rc.Get("key-Zzzzzzz", func() (string, error) {
		return "result-Zzzz", nil
	})
	assert.NoError(t, err)
	assert.Equal(t, "result-Zzzz", res, "got non-cached value")
	assert.Equal(t, 5, rc.keys())

	res, ok := rc.Peek("error-key-Z2")
	assert.False(t, ok)
	assert.Empty(t, res)
}

func TestRedisCacheErrors(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{
		Addr: server.Addr()})
	defer client.Close()
	rc, err := NewRedisCache[string](client)
	require.NoError(t, err)
	defer rc.Close()

	res, err := rc.Get("error-key-Z", func() (string, error) {
		return "error-result-Z", fmt.Errorf("some error")
	})
	assert.Error(t, err)
	assert.Equal(t, "error-result-Z", res)
	assert.Equal(t, int64(1), rc.Stat().Errors)

	server.Close()
	res, err = rc.Get("error-key-Z2", func() (string, error) {
		t.Error("nothing should be loaded when redis can't be read")
		return "error-result-Z2", nil
	})
	require.Error(t, err)
	assert.Empty(t, res)
	assert.Equal(t, int64(2), rc.Stat().Errors)
	assert.Equal(t, int64(0), rc.Stat().Misses)
}

func TestRedisCache_ErrorInsideLoad(t *testing.T) {
	srv := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: srv.Addr()})
	defer client.Close()
	rc, err := NewRedisCache[string](client)
	require.NoError(t, err)
	var reads atomic.Int32
	srv.Server().SetPreHook(func(c *mrserver.Peer, cmd string, _ ...string) bool {
		if cmd != "GET" || reads.Add(1) == 1 {
			return false
		}
		c.WriteError("ERR broken")
		return true
	})

	res, err := rc.Get("key", func() (string, error) {
		t.Error("nothing should be loaded when redis can't be read")
		return "value", nil
	})
	require.EqualError(t, err, "ERR broken")
	assert.Empty(t, res)
	assert.Equal(t, CacheStat{Errors: 1}, rc.Stat())
}

// should not work with non-string types
func TestRedisCacheCreationErrors(t *testing.T) {
	// string case, no error
	// no close is needed as it will call client.Close(), which will cause panic
	rcString, err := NewRedisCache[string](nil)
	require.NoError(t, err)
	assert.NotNil(t, rcString)
	// string-based type but no StrToV option, error expected
	rcSizedString, err := NewRedisCache[sizedString](nil)
	require.EqualError(t, err, "StrToV option should be set for string-like type")
	assert.Nil(t, rcSizedString)
	// string-based type with StrToV option, no error
	// no close is needed as it will call client.Close(), which will cause panic
	o := NewOpts[sizedString]()
	rcSizedString, err = NewRedisCache[sizedString](nil, o.StrToV(func(s string) sizedString { return sizedString(s) }))
	require.NoError(t, err)
	assert.NotNil(t, rcSizedString)
	// non-string based type, error expected
	rcInt, err := NewRedisCache[int](nil)
	require.EqualError(t, err, "can't store non-string types in Redis cache")
	assert.Nil(t, rcInt)
	rcAny, err := NewRedisCache[any](nil)
	require.EqualError(t, err, "can't store non-string types in Redis cache")
	assert.Nil(t, rcAny)
	rcStringer, err := NewRedisCache[fmt.Stringer](nil)
	require.EqualError(t, err, "can't store non-string types in Redis cache")
	assert.Nil(t, rcStringer)
}

func TestRedisCache_BadOptions(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{
		Addr: server.Addr()})
	defer client.Close()

	o := NewOpts[string]()
	_, err := NewRedisCache(client, o.MaxCacheSize(-1))
	assert.EqualError(t, err, "failed to set cache option: negative max cache size")

	_, err = NewRedisCache(client, o.MaxCacheSize(-1))
	assert.EqualError(t, err, "failed to set cache option: negative max cache size")

	_, err = NewRedisCache(client, o.MaxKeys(-1))
	assert.EqualError(t, err, "failed to set cache option: negative max keys")

	_, err = NewRedisCache(client, o.MaxValSize(-1))
	assert.EqualError(t, err, "failed to set cache option: negative max value size")

	_, err = NewRedisCache(client, o.TTL(-1))
	assert.EqualError(t, err, "failed to set cache option: negative ttl")

	_, err = NewRedisCache(client, o.MaxKeySize(-1))
	assert.EqualError(t, err, "failed to set cache option: negative max key size")

}

func TestRedisCache_PeekStringBasedType(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()

	o := NewOpts[sizedString]()
	rc, err := NewRedisCache(client, o.StrToV(func(s string) sizedString { return sizedString(s) }))
	require.NoError(t, err)

	_, err = rc.Get("key", func() (sizedString, error) { return "value", nil })
	require.NoError(t, err)

	// Peek asserted the redis string to V directly, which panics for a string-based type
	res, ok := rc.Peek("key")
	require.True(t, ok)
	assert.Equal(t, sizedString("value"), res)
}

// plainString is a named string type without MarshalBinary, which go-redis can't marshal by itself
type plainString string

// go-redis refused a named string type without MarshalBinary, so such values were never cached
func TestRedisCache_NamedStringType(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()

	o := NewOpts[plainString]()
	rc, err := NewRedisCache(client, o.StrToV(func(s string) plainString { return plainString(s) }))
	require.NoError(t, err)

	loads := 0
	for i := 0; i < 3; i++ {
		res, err := rc.Get("key", func() (plainString, error) { loads++; return "value", nil })
		require.NoError(t, err)
		assert.Equal(t, plainString("value"), res)
	}
	assert.Equal(t, 1, loads, "loaded once, then served from redis")
	assert.Equal(t, []string{"key"}, rc.Keys())
	assert.Equal(t, int64(2), rc.Stat().Hits)
	assert.Equal(t, int64(0), rc.Stat().Errors)
}

func TestRedisCache_KeyPrefix(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()
	ctx := context.Background()

	// data belonging to somebody else in the same redis db
	require.NoError(t, client.Set(ctx, "foreign-key", "foreign-value", 0).Err())

	o := NewOpts[string]()
	rc, err := NewRedisCache(client, o.RedisKeyPrefix("lcw:"))
	require.NoError(t, err)

	_, err = rc.Get("key", func() (string, error) { return "value", nil })
	require.NoError(t, err)

	stored, err := client.Get(ctx, "lcw:key").Result()
	require.NoError(t, err)
	assert.Equal(t, "value", stored, "stored under the prefix")

	assert.Equal(t, []string{"key"}, rc.Keys(), "keys reported without the prefix")
	assert.Equal(t, 1, rc.Stat().Keys, "foreign key not counted")

	// a key colliding with foreign data is a miss, not a hit on somebody else's value
	var coldCalls atomic.Int32
	res, err := rc.Get("foreign-key", func() (string, error) {
		coldCalls.Add(1)
		return "own-value", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "own-value", res)
	assert.Equal(t, int32(1), coldCalls.Load())
	foreign, err := client.Get(ctx, "foreign-key").Result()
	require.NoError(t, err)
	assert.Equal(t, "foreign-value", foreign, "foreign value untouched")

	// invalidate gets logical keys and removes only prefixed ones
	rc.Invalidate(func(key string) bool {
		assert.NotContains(t, key, "lcw:", "predicate gets the logical key")
		return key == "key"
	})
	assert.Equal(t, 1, rc.Stat().Keys)
	require.NoError(t, client.Get(ctx, "foreign-key").Err(), "foreign key kept")

	// several keys, purge used to issue one multi-key Del which a cluster client
	// routes by the first key's slot and rejects across slots
	for _, k := range []string{"k1", "k2", "k3"} {
		_, err = rc.Get(k, func() (string, error) { return "value", nil })
		require.NoError(t, err)
	}

	// purge clears own namespace only, no FlushDB
	rc.Purge()
	assert.Equal(t, 0, rc.Stat().Keys)
	assert.Empty(t, rc.Keys())
	foreign, err = client.Get(ctx, "foreign-key").Result()
	require.NoError(t, err, "foreign key survives purge")
	assert.Equal(t, "foreign-value", foreign)
}

func TestRedisCache_KeyPrefixGlobChars(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()
	ctx := context.Background()

	o := NewOpts[string]()
	rc, err := NewRedisCache(client, o.RedisKeyPrefix("lcw[1]:"))
	require.NoError(t, err)

	_, err = rc.Get("key", func() (string, error) { return "value", nil })
	require.NoError(t, err)

	// a key that a naive, unescaped glob would also match
	require.NoError(t, client.Set(ctx, "lcw1:other", "other-value", 0).Err())

	assert.Equal(t, []string{"key"}, rc.Keys(), "glob metacharacters matched literally")
	assert.Equal(t, 1, rc.Stat().Keys)

	rc.Purge()
	require.NoError(t, client.Get(ctx, "lcw1:other").Err(), "key matching the unescaped glob kept")
}

func TestRedisCache_NoPrefixOwnsDatabase(t *testing.T) {
	server := newTestRedisServer()
	defer server.Close()
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()
	ctx := context.Background()

	require.NoError(t, client.Set(ctx, "foreign-key", "foreign-value", 0).Err())

	o := NewOpts[string]()
	rc, err := NewRedisCache(client, o.MaxKeys(100))
	require.NoError(t, err)

	_, err = rc.Get("key", func() (string, error) { return "value", nil })
	require.NoError(t, err)

	// documented behavior without a prefix, the whole db belongs to the cache
	assert.Equal(t, 2, rc.Stat().Keys, "foreign key counted")
	rc.Purge()
	assert.Equal(t, redis.Nil, client.Get(ctx, "foreign-key").Err(), "purge flushes the db")
}

func TestRedisCache_SeveralNodes(t *testing.T) {
	clients := map[string]func(addr1, addr2 string) redis.UniversalClient{
		"cluster": func(addr1, addr2 string) redis.UniversalClient {
			return redis.NewClusterClient(&redis.ClusterOptions{ClusterSlots: func(context.Context) ([]redis.ClusterSlot, error) {
				return []redis.ClusterSlot{
					{Start: 0, End: 8191, Nodes: []redis.ClusterNode{{Addr: addr1}}},
					{Start: 8192, End: 16383, Nodes: []redis.ClusterNode{{Addr: addr2}}},
				}, nil
			}})
		},
		"ring": func(addr1, addr2 string) redis.UniversalClient {
			return redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"node1": addr1, "node2": addr2}})
		},
	}
	for name, makeClient := range clients {
		for _, prefix := range []string{"", "lcw:"} {
			name, makeClient, prefix := name, makeClient, prefix
			t.Run(name+" "+prefix, func(t *testing.T) {
				node1, node2 := newTestRedisServer(), newTestRedisServer()
				defer node1.Close()
				defer node2.Close()
				var failed sync.Map
				for _, node := range []*miniredis.Miniredis{node1, node2} {
					addr := node.Addr()
					node.Server().SetPreHook(func(c *mrserver.Peer, cmd string, _ ...string) bool {
						if cmd != "KEYS" && cmd != "DEL" && cmd != "FLUSHDB" {
							return false
						}
						if _, found := failed.LoadOrStore(addr+cmd, true); found {
							return false
						}
						c.WriteError("LOADING Redis is loading the dataset in memory")
						return true
					})
				}
				rc, err := NewRedisCache(makeClient(node1.Addr(), node2.Addr()), NewOpts[string]().RedisKeyPrefix(prefix))
				require.NoError(t, err)
				defer rc.Close()

				for i := 0; i < 20; i++ {
					_, err = rc.Get(fmt.Sprintf("key-%d", i), func() (string, error) { return "value", nil })
					require.NoError(t, err)
				}
				require.NotEmpty(t, node1.Keys())
				require.NotEmpty(t, node2.Keys())
				assert.Len(t, rc.Keys(), 20)
				assert.Equal(t, 20, rc.Stat().Keys)

				rc.Invalidate(func(key string) bool { return strings.HasPrefix(key, "key-1") })
				assert.Len(t, rc.Keys(), 9, "without key-1 and key-10 to key-19")

				rc.Purge()
				assert.Empty(t, append(node1.Keys(), node2.Keys()...))

				require.NoError(t, node1.Set(prefix+"copy", "value"))
				require.NoError(t, node2.Set(prefix+"copy", "value"))
				assert.Equal(t, []string{"copy"}, rc.Keys())
				if name != "ring" {
					return
				}

				for _, remove := range []func(){
					func() { rc.Invalidate(func(key string) bool { return key == "copy" }) },
					rc.Purge,
					func() { rc.Delete("copy") },
				} {
					require.NoError(t, node1.Set(prefix+"copy", "value"))
					require.NoError(t, node2.Set(prefix+"copy", "value"))
					remove()
					assert.Empty(t, append(node1.Keys(), node2.Keys()...))
				}
			})
		}
	}
}

func TestRedisCache_NodeAttempts(t *testing.T) {
	cluster := func(addr string, maxRedirects int) redis.UniversalClient {
		return redis.NewClusterClient(&redis.ClusterOptions{
			ClusterSlots: func(context.Context) ([]redis.ClusterSlot, error) {
				return []redis.ClusterSlot{{Start: 0, End: 16383, Nodes: []redis.ClusterNode{{Addr: addr}}}}, nil
			},
			MaxRedirects: maxRedirects,
		})
	}
	ring := func(addr string, maxRetries int) redis.UniversalClient {
		return redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"node": addr}, MaxRetries: maxRetries})
	}
	tests := []struct {
		name     string
		client   func(addr string, retries int) redis.UniversalClient
		retries  int
		attempts int32
	}{
		{name: "cluster", client: cluster, attempts: 3},
		{name: "cluster without retries", client: cluster, retries: -1, attempts: 1},
		{name: "ring", client: ring, attempts: 3},
		{name: "ring without retries", client: ring, retries: -1, attempts: 1},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			node := newTestRedisServer()
			defer node.Close()
			var calls atomic.Int32
			node.Server().SetPreHook(func(c *mrserver.Peer, cmd string, _ ...string) bool {
				if cmd != "KEYS" && cmd != "FLUSHDB" {
					return false
				}
				calls.Add(1)
				c.WriteError("LOADING Redis is loading the dataset in memory")
				return true
			})
			client := tt.client(node.Addr(), tt.retries)
			defer client.Close()
			rc, err := NewRedisCache(client, NewOpts[string]().RedisKeyPrefix("lcw:"), NewOpts[string]().MaxKeys(10))
			require.NoError(t, err)

			assert.Empty(t, rc.Keys())
			assert.Equal(t, tt.attempts, calls.Swap(0))

			_, err = rc.Get("key", func() (string, error) { return "value", nil })
			require.NoError(t, err)
			assert.Equal(t, int32(1), calls.Swap(0), "every new key is counted, without more attempts")

			noPrefix, err := NewRedisCache[string](client)
			require.NoError(t, err)
			noPrefix.Purge()
			assert.Equal(t, tt.attempts, calls.Load())
		})
	}
}

func TestRedisCache_RingDeleteWaitsBetweenAttempts(t *testing.T) {
	node := newTestRedisServer()
	defer node.Close()
	var firstDel atomic.Int64
	node.Server().SetPreHook(func(c *mrserver.Peer, cmd string, _ ...string) bool {
		if cmd != "DEL" {
			return false
		}
		firstDel.CompareAndSwap(0, time.Now().UnixNano())
		if time.Since(time.Unix(0, firstDel.Load())) > 50*time.Millisecond {
			return false
		}
		c.WriteError("LOADING Redis is loading the dataset in memory")
		return true
	})
	ring := redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"node": node.Addr()}, MinRetryBackoff: 20 * time.Millisecond})
	rc, err := NewRedisCache[string](ring)
	require.NoError(t, err)
	defer rc.Close()

	_, err = rc.Get("key", func() (string, error) { return "value", nil })
	require.NoError(t, err)
	rc.Delete("key")
	assert.Empty(t, node.Keys())
}

func TestRedisCache_RingDeleteWithoutRetries(t *testing.T) {
	node := newTestRedisServer()
	defer node.Close()
	var calls atomic.Int32
	node.Server().SetPreHook(func(c *mrserver.Peer, cmd string, _ ...string) bool {
		if cmd != "DEL" {
			return false
		}
		calls.Add(1)
		c.WriteError("LOADING Redis is loading the dataset in memory")
		return true
	})
	ring := redis.NewRing(&redis.RingOptions{Addrs: map[string]string{"node": node.Addr()}, MaxRetries: -1})
	rc, err := NewRedisCache[string](ring)
	require.NoError(t, err)
	defer rc.Close()

	rc.Delete("key")
	assert.Equal(t, int32(1), calls.Load())
}
