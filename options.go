package lcw

import (
	"fmt"
	"time"

	"github.com/go-pkgz/lcw/eventbus"
)

type options struct {
	maxKeys        int
	maxValueSize   int
	maxKeySize     int
	maxCacheSize   int64
	ttl            time.Duration
	onEvicted      func(key string, value any)
	eventBus       eventbus.PubSub
	redisKeyPrefix string
}

// fits checks the key and the value against MaxKeySize and MaxValSize
func (o *options) fits(key string, data any) bool {
	if o.maxKeySize > 0 && len(key) > o.maxKeySize {
		return false
	}
	size, ok := sizeOf(data)
	return !ok || o.maxValueSize <= 0 || size <= o.maxValueSize
}

// Option func type
type Option func(o *options) error

func (o *options) applyOptions(opts []Option) error {
	for _, opt := range opts {
		if err := opt(o); err != nil {
			return fmt.Errorf("failed to set cache option: %w", err)
		}
	}
	return nil
}

// MaxValSize functional option defines the largest value's size allowed to be cached.
// Applies to values implementing Sizer as well as []byte and string, other types are not limited.
// By default it is 0, which means unlimited.
func MaxValSize(maximum int) Option {
	return func(o *options) error {
		if maximum < 0 {
			return fmt.Errorf("negative max value size")
		}
		o.maxValueSize = maximum
		return nil
	}
}

// MaxKeySize functional option defines the largest key's size allowed to be used in cache
// By default it is 0, which means unlimited.
func MaxKeySize(maximum int) Option {
	return func(o *options) error {
		if maximum < 0 {
			return fmt.Errorf("negative max key size")
		}
		o.maxKeySize = maximum
		return nil
	}
}

// MaxKeys functional option defines how many keys to keep.
// By default it is 1000 for LruCache and ExpirableCache, and unlimited for RedisCache. 0 means unlimited.
func MaxKeys(maximum int) Option {
	return func(o *options) error {
		if maximum < 0 {
			return fmt.Errorf("negative max keys")
		}
		o.maxKeys = maximum
		return nil
	}
}

// MaxCacheSize functional option defines the total size of cached data.
// Applies to values implementing Sizer as well as []byte and string, other types are not counted.
// Not supported by RedisCache, which accepts the option but ignores it.
// By default it is 0, which means unlimited.
func MaxCacheSize(maximum int64) Option {
	return func(o *options) error {
		if maximum < 0 {
			return fmt.Errorf("negative max cache size")
		}
		o.maxCacheSize = maximum
		return nil
	}
}

// TTL functional option defines how long an entry is kept.
// Used by ExpirableCache and RedisCache. TTL of 0 means entries do not expire.
func TTL(ttl time.Duration) Option {
	return func(o *options) error {
		if ttl < 0 {
			return fmt.Errorf("negative ttl")
		}
		o.ttl = ttl
		return nil
	}
}

// RedisKeyPrefix sets the prefix for all keys stored in redis, making the cache
// use only its own namespace instead of the whole redis database.
// Applies to RedisCache only, ignored by other backends. Empty by default, which means
// the cache assumes exclusive ownership of the selected redis database.
// Note that with a prefix set and MaxKeys defined, key counting scans the keyspace on every miss.
func RedisKeyPrefix(prefix string) Option {
	return func(o *options) error {
		o.redisKeyPrefix = prefix
		return nil
	}
}

// OnEvicted sets callback on invalidation event.
// The callback runs outside the cache lock, so it may call back into the same cache.
// It has to be safe for concurrent calls, and its key may be loaded again by the time it runs.
func OnEvicted(fn func(key string, value any)) Option {
	return func(o *options) error {
		o.onEvicted = fn
		return nil
	}
}

// EventBus sets PubSub for distributed cache invalidation
func EventBus(pubSub eventbus.PubSub) Option {
	return func(o *options) error {
		o.eventBus = pubSub
		return nil
	}
}
