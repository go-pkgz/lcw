// Package cache implements LoadingCache.
//
// Support LRC TTL-based eviction.
package cache

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// LoadingCache provides expirable loading cache with LRC eviction.
type LoadingCache struct {
	purgeEvery time.Duration
	ttl        time.Duration
	maxKeys    int64
	done       chan struct{}
	onEvicted  func(key string, value any)
	now        func() time.Time

	mu   sync.Mutex
	data map[string]*cacheItem
}

// noEvictionTTL - very long ttl to prevent eviction
const noEvictionTTL = time.Hour * 24 * 365 * 10

// NewLoadingCache returns a new expirable LRC cache, activates purge with purgeEvery (0 to never purge).
// Default MaxKeys is unlimited (0).
func NewLoadingCache(options ...Option) (*LoadingCache, error) {
	res := LoadingCache{
		data:       map[string]*cacheItem{},
		ttl:        noEvictionTTL,
		purgeEvery: 0,
		maxKeys:    0,
		done:       make(chan struct{}),
		now:        time.Now,
	}

	for _, opt := range options {
		if err := opt(&res); err != nil {
			return nil, fmt.Errorf("failed to set cache option: %w", err)
		}
	}

	if res.maxKeys > 0 || res.purgeEvery > 0 {
		if res.purgeEvery == 0 {
			res.purgeEvery = time.Minute * 5 // non-zero purge enforced because maxKeys defined
		}
		go func(done <-chan struct{}) {
			ticker := time.NewTicker(res.purgeEvery)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ticker.C:
					res.mu.Lock()
					evicted := res.purge(res.maxKeys)
					res.mu.Unlock()
					res.notifyEvicted(evicted)
				}
			}
		}(res.done)
	}
	return &res, nil
}

// Set key
func (c *LoadingCache) Set(key string, value any) {
	c.mu.Lock()

	now := c.now()
	if _, ok := c.data[key]; !ok {
		c.data[key] = &cacheItem{}
	}
	c.data[key].data = value
	c.data[key].expiresAt = now.Add(c.ttl)

	// Enforced purge call in addition the one from the ticker
	// to limit the worst-case scenario with a lot of sets in the
	// short period of time (between two timed purge calls)
	var evicted []evictedItem
	if c.maxKeys > 0 && int64(len(c.data)) >= c.maxKeys*2 {
		evicted = c.purge(c.maxKeys)
	}
	c.mu.Unlock()

	c.notifyEvicted(evicted)
}

// Get returns the key value
func (c *LoadingCache) Get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.getValue(key)
	if !ok {
		return nil, false
	}
	return value, ok
}

// Peek returns the key value (or undefined if not found) without updating the "recently used"-ness of the key.
func (c *LoadingCache) Peek(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.getValue(key)
	if !ok {
		return nil, false
	}
	return value, ok
}

// Invalidate key (item) from the cache
func (c *LoadingCache) Invalidate(key string) {
	c.mu.Lock()
	var evicted []evictedItem
	if value, ok := c.data[key]; ok {
		delete(c.data, key)
		evicted = append(evicted, evictedItem{key: key, value: value.data})
	}
	c.mu.Unlock()

	c.notifyEvicted(evicted)
}

// InvalidateFn deletes multiple keys if predicate is true
func (c *LoadingCache) InvalidateFn(fn func(key string) bool) {
	// predicate runs outside the lock, it may call back into the cache
	keys := c.Keys()
	matched := make([]string, 0, len(keys))
	for _, key := range keys {
		if fn(key) {
			matched = append(matched, key)
		}
	}

	c.mu.Lock()
	evicted := make([]evictedItem, 0, len(matched))
	for _, key := range matched {
		if value, ok := c.data[key]; ok {
			delete(c.data, key)
			evicted = append(evicted, evictedItem{key: key, value: value.data})
		}
	}
	c.mu.Unlock()

	c.notifyEvicted(evicted)
}

// Keys return slice of current keys in the cache
func (c *LoadingCache) Keys() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	keys := make([]string, 0, len(c.data))
	for k := range c.data {
		keys = append(keys, k)
	}
	return keys
}

// get value respecting the expiration, should be called with lock
func (c *LoadingCache) getValue(key string) (any, bool) {
	value, ok := c.data[key]
	if !ok {
		return nil, false
	}
	if c.now().After(c.data[key].expiresAt) {
		return nil, false
	}
	return value.data, ok
}

// Purge clears the cache completely.
func (c *LoadingCache) Purge() {
	c.mu.Lock()

	// to release the memory, as otherwise old map would store same amount of entries to prevent reallocations
	oldData := c.data
	c.data = make(map[string]*cacheItem)
	c.mu.Unlock()

	evicted := make([]evictedItem, 0, len(oldData))
	for k, v := range oldData {
		evicted = append(evicted, evictedItem{key: k, value: v.data})
	}
	c.notifyEvicted(evicted)
}

// RemoveAll deletes every entry and returns their values, expired or not.
// Unlike Purge it does not call OnEvicted, the caller handles the removed values.
func (c *LoadingCache) RemoveAll() map[string]any {
	c.mu.Lock()
	oldData := c.data
	c.data = make(map[string]*cacheItem)
	c.mu.Unlock()

	removed := make(map[string]any, len(oldData))
	for k, v := range oldData {
		removed[k] = v.data
	}
	return removed
}

// Remove deletes the key and returns its value, expired or not.
// Unlike Invalidate it does not call OnEvicted, the caller handles the removed value.
func (c *LoadingCache) Remove(key string) (value any, removed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.data[key]
	if !ok {
		return nil, false
	}
	delete(c.data, key)
	return item.data, true
}

// DeleteExpired clears cache of expired items
func (c *LoadingCache) DeleteExpired() {
	c.mu.Lock()
	evicted := c.purge(0)
	c.mu.Unlock()

	c.notifyEvicted(evicted)
}

// ItemCount return count of items in cache
func (c *LoadingCache) ItemCount() int {
	c.mu.Lock()
	n := len(c.data)
	c.mu.Unlock()
	return n
}

// Close cleans the cache and destroys running goroutines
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

// keysWithTS includes list of keys with ts. This is for sorting keys
// in order to provide least recently added sorting for size-based eviction
type keysWithTS []struct {
	key string
	ts  time.Time
}

// purge records > maxKeys. Has to be called with lock!
// call with maxKeys 0 will only clear expired entries.
// returns evicted items, the caller is expected to notify about them after releasing the lock.
func (c *LoadingCache) purge(maxKeys int64) (evicted []evictedItem) {
	kts := keysWithTS{}

	for key, value := range c.data {
		// ttl eviction
		if c.now().After(value.expiresAt) {
			delete(c.data, key)
			evicted = append(evicted, evictedItem{key: key, value: value.data})
			continue // gone already, taking it as a size eviction candidate would waste an eviction
		}

		// prepare list of keysWithTS for size eviction
		if maxKeys > 0 && int64(len(c.data)) > maxKeys {
			kts = append(kts, struct {
				key string
				ts  time.Time
			}{key, value.expiresAt})
		}
	}

	// size eviction
	size := int64(len(c.data))
	if len(kts) > 0 {
		sort.Slice(kts, func(i int, j int) bool { return kts[i].ts.Before(kts[j].ts) })
		for d := 0; int64(d) < size-maxKeys && d < len(kts); d++ {
			key := kts[d].key
			value, ok := c.data[key]
			if !ok {
				continue
			}
			delete(c.data, key)
			evicted = append(evicted, evictedItem{key: key, value: value.data})
		}
	}

	return evicted
}

// notifyEvicted calls onEvicted for every removed item, has to be called without the lock
// as the callback is external code and may call back into the cache
func (c *LoadingCache) notifyEvicted(evicted []evictedItem) {
	if c.onEvicted == nil {
		return
	}
	for _, e := range evicted {
		c.onEvicted(e.key, e.value)
	}
}

type cacheItem struct {
	expiresAt time.Time
	data      any
}

// evictedItem is a removed entry, kept until the lock is released to notify about it
type evictedItem struct {
	key   string
	value any
}
