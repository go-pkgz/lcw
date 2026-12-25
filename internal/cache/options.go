package cache

import "time"

// Option func type
type Option func(lc *LoadingCache)

// OnEvicted sets the func DeleteExpired calls for every entry it removes
func OnEvicted(fn func(key string, value any)) Option {
	return func(lc *LoadingCache) { lc.onEvicted = fn }
}

// PurgeEvery sets how often expired entries are removed. By default it is 0, i.e. never.
func PurgeEvery(interval time.Duration) Option {
	return func(lc *LoadingCache) { lc.purgeEvery = interval }
}

// Clock sets the source of the current time, time.Now by default.
func Clock(now func() time.Time) Option {
	return func(lc *LoadingCache) { lc.now = now }
}

// TTL sets how long an entry is kept.
// TTL of 0 means the same as the default of 10 years, entries do not expire.
func TTL(ttl time.Duration) Option {
	return func(lc *LoadingCache) {
		if ttl == 0 {
			ttl = noEvictionTTL
		}
		lc.ttl = ttl
	}
}
