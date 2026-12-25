// Package cache keeps values in memory until they expire.
package cache

import (
	"sync"
	"time"
)

// LoadingCache is a thread-safe storage of expirable values. It has no limit on their number or size.
type LoadingCache struct {
	purgeEvery time.Duration
	ttl        time.Duration
	done       chan struct{}
	onEvicted  func(key string, value any)
	now        func() time.Time

	mu   sync.Mutex
	data map[string]cacheItem
}

type cacheItem struct {
	expiresAt time.Time
	data      any
}

// noEvictionTTL - very long ttl to prevent eviction
const noEvictionTTL = time.Hour * 24 * 365 * 10

// NewLoadingCache returns a new expirable cache, which removes expired entries every purgeEvery (0 to never do it).
func NewLoadingCache(options ...Option) *LoadingCache {
	res := LoadingCache{
		data: map[string]cacheItem{},
		ttl:  noEvictionTTL,
		done: make(chan struct{}),
		now:  time.Now,
	}
	for _, opt := range options {
		opt(&res)
	}

	if res.purgeEvery > 0 {
		go func() {
			ticker := time.NewTicker(res.purgeEvery)
			defer ticker.Stop()
			for {
				select {
				case <-res.done:
					return
				case <-ticker.C:
					res.DeleteExpired()
				}
			}
		}()
	}
	return &res
}

// Set adds the value, or replaces the value and the expiration time of an existing key
func (c *LoadingCache) Set(key string, value any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[key] = cacheItem{data: value, expiresAt: c.now().Add(c.ttl)}
}

// Get returns the value of the key unless it is missing or expired
func (c *LoadingCache) Get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.data[key]
	if !ok || c.now().After(item.expiresAt) {
		return nil, false
	}
	return item.data, true
}

// Keys returns the keys of all entries, expired ones included
func (c *LoadingCache) Keys() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := make([]string, 0, len(c.data))
	for k := range c.data {
		keys = append(keys, k)
	}
	return keys
}

// Remove deletes the key and returns its value, expired or not.
// It does not call OnEvicted, the caller handles the removed value.
func (c *LoadingCache) Remove(key string) (value any, removed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.data[key]
	delete(c.data, key)
	return item.data, ok
}

// RemoveAll deletes every entry and returns their values, expired or not.
// It does not call OnEvicted, the caller handles the removed values.
func (c *LoadingCache) RemoveAll() map[string]any {
	c.mu.Lock()
	oldData := c.data
	c.data = make(map[string]cacheItem) // a new map, as the old one keeps the memory of its entries when emptied
	c.mu.Unlock()

	removed := make(map[string]any, len(oldData))
	for k, v := range oldData {
		removed[k] = v.data
	}
	return removed
}

// DeleteExpired removes the expired entries, then calls OnEvicted for each of them.
// It is called without the lock, as it is external code and may call back into the cache.
func (c *LoadingCache) DeleteExpired() {
	expired := map[string]any{}
	c.mu.Lock()
	for key, item := range c.data {
		if c.now().After(item.expiresAt) {
			delete(c.data, key)
			expired[key] = item.data
		}
	}
	c.mu.Unlock()

	if c.onEvicted == nil {
		return
	}
	for key, value := range expired {
		c.onEvicted(key, value)
	}
}

// ItemCount returns the number of entries, expired ones included
func (c *LoadingCache) ItemCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.data)
}

// Close stops the removal of expired entries, the entries stay. It may be called more than once.
func (c *LoadingCache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	// don't panic in case service is already closed
	select {
	case <-c.done:
		return
	default:
	}
	close(c.done)
}
