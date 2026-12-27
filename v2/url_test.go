package lcw

import (
	"fmt"
	"net/url"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUrl_optionsFromQuery(t *testing.T) {
	tbl := []struct {
		url  string
		num  int
		fail bool
	}{
		{"mem://lru?ttl=26s&max_keys=100&max_val_size=1024&max_key_size=64&max_cache_size=111", 5, false},
		{"mem://lru?ttl=26s&max_keys=100&foo=bar", 2, false},
		{"mem://lru?ttl=xx26s&max_keys=100&foo=bar", 0, true},
		{"mem://lru?foo=bar", 0, false},
		{"mem://lru?foo=bar&max_keys=abcd", 0, true},
		{"mem://lru?foo=bar&max_val_size=abcd", 0, true},
		{"mem://lru?foo=bar&max_cache_size=abcd", 0, true},
		{"mem://lru?foo=bar&max_key_size=abcd", 0, true},
	}

	for i, tt := range tbl {
		tt := tt
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			u, err := url.Parse(tt.url)
			require.NoError(t, err)
			r, err := optionsFromQuery[string](u.Query())
			if tt.fail {
				require.Error(t, err)
				return
			}
			assert.Equal(t, tt.num, len(r))
		})
	}
	t.Run("integer errors in option order", func(t *testing.T) {
		q, err := url.ParseQuery("max_keys=x&max_key_size=y&max_val_size=z")
		require.NoError(t, err)
		_, err = optionsFromQuery[string](q)
		require.EqualError(t, err, `max_val_size query param z: strconv.Atoi: parsing "z": invalid syntax
max_key_size query param y: strconv.Atoi: parsing "y": invalid syntax
max_keys query param x: strconv.Atoi: parsing "x": invalid syntax`)
	})
}

func TestUrl_redisOptionsFromURL(t *testing.T) {
	tbl := []struct {
		url  string
		fail bool
		opts redis.Options
	}{
		{"redis://127.0.0.1:12345?db=xa19", true, redis.Options{}},
		{"redis://127.0.0.1:12345?foo=bar&max_keys=abcd&db=19", false, redis.Options{Addr: "127.0.0.1:12345", DB: 19}},
		{"redis://[::1]:12345?db=19", false, redis.Options{Addr: "[::1]:12345", DB: 19}},
		{"redis://localhost?db=19", false, redis.Options{Addr: "localhost:", DB: 19}},
		{"redis://localhost:1?db=19&read_timeout=", false, redis.Options{Addr: "localhost:1", DB: 19}},
		{
			"redis://127.0.0.1:12345?db=19&password=xyz&network=tcp4&dial_timeout=1s&read_timeout=2s&write_timeout=3m",
			false, redis.Options{Addr: "127.0.0.1:12345", DB: 19, Password: "xyz", Network: "tcp4",
				DialTimeout: 1 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 3 * time.Minute},
		},
	}

	for i, tt := range tbl {
		tt := tt
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			u, err := url.Parse(tt.url)
			require.NoError(t, err)
			r, err := redisOptionsFromURL(u)
			if tt.fail {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.opts, *r)
		})
	}
}

func TestUrl_NewLru(t *testing.T) {
	u := "mem://lru?max_keys=10&max_key_size=20&max_val_size=1024&max_cache_size=4294967296"
	res, err := New[string](u)
	require.NoError(t, err)
	r, ok := res.(*LruCache[string])
	require.True(t, ok)
	assert.Equal(t, 10, r.maxKeys)
	assert.Equal(t, 20, r.maxKeySize)
	assert.Equal(t, 1024, r.maxValueSize)
	assert.Equal(t, int64(4294967296), r.maxCacheSize)
}

func TestUrl_NewExpirable(t *testing.T) {
	u := "mem://expirable?max_keys=10&ttl=30m"
	res, err := New[string](u)
	require.NoError(t, err)
	defer res.Close()
	r, ok := res.(*ExpirableCache[string])
	require.True(t, ok)
	assert.Equal(t, 10, r.maxKeys)
	assert.Equal(t, 30*time.Minute, r.ttl)
}

func TestUrl_NewNop(t *testing.T) {
	u := "nop://"
	res, err := New[string](u)
	require.NoError(t, err)
	_, ok := res.(*Nop[string])
	require.True(t, ok)
}

func TestUrl_NewRedis(t *testing.T) {
	srv := newTestRedisServer()
	defer srv.Close()
	u := fmt.Sprintf("redis://%s?db=1&ttl=10s", srv.Addr())
	res, err := New[string](u)
	require.NoError(t, err)
	defer res.Close()
	r, ok := res.(*RedisCache[string])
	require.True(t, ok)
	assert.Equal(t, 10*time.Second, r.ttl)

	u = fmt.Sprintf("redis://%s?db=1&ttl=zz10s", srv.Addr())
	_, err = New[string](u)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ttl query param zz10s: time: invalid duration")

	_, err = New[string]("redis://localhost:xxx?db=1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse cache uri redis://localhost:xxx?db=1: parse")
	assert.Contains(t, err.Error(), "redis://localhost:xxx?db=1")
	assert.Contains(t, err.Error(), "invalid port \":xxx\" after host")
}

func TestUrl_NewFailed(t *testing.T) {
	u := "blah://ip?foo=bar"
	_, err := New[string](u)
	require.EqualError(t, err, "unsupported cache type blah")

	u = "mem://blah?foo=bar"
	_, err = New[string](u)
	require.EqualError(t, err, "unsupported mem cache type blah")

	u = "mem://lru?max_keys=xyz"
	_, err = New[string](u)
	require.EqualError(t, err, "parse uri options mem://lru?max_keys=xyz: max_keys query param xyz: strconv.Atoi: parsing \"xyz\": invalid syntax")
}

func TestUrl_NewBrokenQuery(t *testing.T) {
	for uri, msg := range map[string]string{
		"mem://lru?max_keys=5;max_cache_size=10":                                  "invalid semicolon separator in query",
		"mem://expirable?ttl=1m&max_keys=5;max_key_size=10":                       "invalid semicolon separator in query",
		"redis://127.0.0.1:6379?db=1&max_keys=50;redis_key_prefix=lcw:":           "invalid semicolon separator in query",
		"redis://127.0.0.1:6379?db=1&redis_key_prefix=100%":                       "invalid URL escape \"%\"",
		"redis://127.0.0.1:6379?db=1&redis_key_prefix=lcw:&max_keys=50&ttl=1m%zz": "invalid URL escape \"%zz\"",
	} {
		t.Run(uri, func(t *testing.T) {
			_, err := New[string](uri)
			require.EqualError(t, err, "parse uri options "+uri+": "+msg)
		})
	}

	c, err := New[string]("mem://lru?max_keys=5&redis_key_prefix=a%3Bb")
	require.NoError(t, err, "an escaped semicolon is a part of the value")
	assert.Equal(t, "a;b", c.(*LruCache[string]).redisKeyPrefix)
}

func TestUrl_NewUnescapedHash(t *testing.T) {
	for _, uri := range []string{
		"mem://lru?max_keys=5#0&max_cache_size=10",
		"redis://127.0.0.1:6379?db=1&max_keys=50#&redis_key_prefix=lcw:",
		"redis://127.0.0.1:6379#?db=1",
		"redis://127.0.0.1:6379?db=1&redis_key_prefix=#",
		"nop://#a",
	} {
		t.Run(uri, func(t *testing.T) {
			_, err := New[string](uri)
			require.EqualError(t, err, "parse cache uri "+uri+": unescaped # in uri")
		})
	}

	c, err := New[string]("mem://lru?max_keys=5&redis_key_prefix=a%23b")
	require.NoError(t, err, "an escaped hash is a part of the value")
	assert.Equal(t, "a#b", c.(*LruCache[string]).redisKeyPrefix)
}

func TestUrl_NewBadRedisTimeout(t *testing.T) {
	for _, name := range []string{"dial_timeout", "read_timeout", "write_timeout"} {
		t.Run(name, func(t *testing.T) {
			uri := "redis://127.0.0.1:6379?db=1&" + name + "=30"
			_, err := New[string](uri)
			require.EqualError(t, err, "redis options from "+uri+": "+name+` query param 30: time: missing unit in duration "30"`)
		})
	}

	_, err := New[string]("redis://127.0.0.1:6379?db=1&write_timeout=z&read_timeout=y&dial_timeout=x")
	require.EqualError(t, err, `redis options from redis://127.0.0.1:6379?db=1&write_timeout=z&read_timeout=y&dial_timeout=x: `+
		`dial_timeout query param x: time: invalid duration "x"
read_timeout query param y: time: invalid duration "y"
write_timeout query param z: time: invalid duration "z"`)
}

func TestUrl_NewErrorHidesPassword(t *testing.T) {
	const noDB = `strconv.Atoi: parsing "": invalid syntax`
	const semicolon = "invalid semicolon separator in query"
	const hash = "unescaped # in uri"
	const badKeys = `max_keys query param ten: strconv.Atoi: parsing "ten": invalid syntax`
	tbl := []struct {
		name, uri, err string
	}{
		{"bad uri", "redis://127.0.0.1:6379?db=1&password=sec\x7fret", "parse cache uri [hidden uri]: invalid uri"},
		{"bad option", "redis://127.0.0.1:6379?password=secret&db=1&max_keys=ten", "parse uri options [hidden uri]: " + badKeys},
		{"bad cache option", "redis://127.0.0.1:6379?password=secret&db=1&max_keys=-1",
			"make redis for [hidden uri]: failed to set cache option: negative max keys"},
		{"no db", "redis://127.0.0.1:6379?password=secret", "db from [hidden uri]: " + noDB},
		{"hash in the password", "redis://127.0.0.1:6379?password=sec#ret&db=1", "parse cache uri [hidden uri]: " + hash},
		{"hash in the password after db", "redis://127.0.0.1:6379?db=1&password=sec#ret", "parse cache uri [hidden uri]: " + hash},
		{"bad timeout", "redis://127.0.0.1:6379?db=1&password=secret&read_timeout=30",
			`redis options from [hidden uri]: read_timeout query param 30: time: missing unit in duration "30"`},
		{"two question marks, timeout", "redis://127.0.0.1:6379?db=1&read_timeout=1s?password=secret",
			"redis options from [hidden uri]: invalid uri"},
		{"semicolon before the parameter", "redis://127.0.0.1:6379?db=1;password=secret", "parse uri options [hidden uri]: " + semicolon},
		{"semicolon in the password", "redis://127.0.0.1:6379?db=1&password=sec;ret", "parse uri options [hidden uri]: " + semicolon},
		{"bad escape in the password", "redis://127.0.0.1:6379?db=1&password=sec%ret", "parse uri options [hidden uri]: invalid uri"},
		{"no question mark", "redis://127.0.0.1:6379&password=secret", "parse cache uri [hidden uri]: invalid uri"},
		{"two question marks", "redis://127.0.0.1:6379?db=1?password=secret", "db from [hidden uri]: invalid uri"},
		{"two question marks, option", "redis://127.0.0.1:6379?db=1&ttl=1m?password=secret", "parse uri options [hidden uri]: invalid uri"},
		{"before the host", "redis://user:secret@127.0.0.1:6379", "db from [hidden uri]: " + noDB},
		{"before the host, slash in it", "redis://user:sec/ret@127.0.0.1:6379?db=1", "parse cache uri [hidden uri]: invalid uri"},
		{"before the host, digits and a slash in it", "redis://user:12/ret@127.0.0.1:6379", "db from [hidden uri]: " + noDB},
		{"two uris", "redis://127.0.0.1:6379?db=1,redis://user:secret@127.0.0.1:6380?db=1", "db from [hidden uri]: invalid uri"},
		{"two uris, ampersand in the password", "redis://127.0.0.1:6379?db=1,redis://user:sec&ret@127.0.0.1:6380?db=1",
			"db from [hidden uri]: invalid uri"},
		{"before the scheme", ":secret@redis://127.0.0.1:6379?db=1", "parse cache uri [hidden uri]: invalid uri"},
		{"upper case in the parameter", "redis://127.0.0.1:6379?Password=secret", "db from [hidden uri]: " + noDB},
		{"mem, no question mark", "mem://lru&password=secret", "unsupported mem cache type in [hidden uri]"},
		{"no password", "redis://127.0.0.1:6379?max_keys=5&redis_key_prefix=lcw:",
			"db from redis://127.0.0.1:6379?max_keys=5&redis_key_prefix=lcw:: " + noDB},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New[string](tt.uri)
			require.EqualError(t, err, tt.err)
		})
	}
}

func TestUrl_NewErrorClosesRedisClient(t *testing.T) {
	before := runtime.NumGoroutine()
	for i := 0; i < 10; i++ {
		_, err := New[string]("redis://127.0.0.1:6379?db=1&max_keys=-1")
		require.Error(t, err)
	}
	require.Eventually(t, func() bool { return runtime.NumGoroutine() <= before+1 }, 5*time.Second, 10*time.Millisecond)
}
