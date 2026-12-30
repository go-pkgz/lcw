package lcw

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-pkgz/lcw/eventbus"
	"github.com/go-pkgz/lcw/internal/cache"
	"github.com/google/uuid"
)

// ExpirableCache implements LoadingCache with TTL.
type ExpirableCache struct {
	options
	CacheStat // not updated, Stat reports the statistics
	counters
	flushRelay
	currentSize atomic.Int64
	id          string
	backend     *cache.LoadingCache
	loads       loadGroup
	storeMu     sync.Mutex
}

// NewExpirableCache makes expirable LoadingCache implementation, 1000 max keys by default and 5m TTL.
// TTL(0) makes entries never expire.
func NewExpirableCache(opts ...Option) (*ExpirableCache, error) {
	res := ExpirableCache{
		options: options{
			maxKeys:      1000,
			maxValueSize: 0,
			ttl:          5 * time.Minute,
			eventBus:     &eventbus.NopPubSub{},
		},
		id: uuid.New().String(),
	}

	if err := res.applyOptions(opts); err != nil {
		return nil, err
	}

	purgeEvery := res.ttl / 2
	if purgeEvery == 0 && res.maxKeys > 0 { // a TTL of a nanosecond, or none
		purgeEvery = 5 * time.Minute
	}
	res.backend = cache.NewLoadingCache(
		cache.TTL(res.ttl),
		cache.PurgeEvery(purgeEvery),
		cache.OnEvicted(res.onBackendEvicted),
	)

	// subscribed once the backend exists, as the bus can deliver an event from another instance right away
	if err := res.eventBus.Subscribe(res.onBusEvent); err != nil {
		res.backend.Close()
		return nil, fmt.Errorf("can't subscribe to event bus: %w", err)
	}
	return &res, nil
}

func (c *ExpirableCache) onBackendEvicted(key string, value any) {
	c.drop(key, value)
	// ignore the error on Publish as we don't have log inside the module and
	// there is no other way to handle it: we publish the cache invalidation
	// and hope for the best
	_ = c.eventBus.Publish(c.id, key)
}

func (c *ExpirableCache) drop(key string, value any) {
	if size, ok := sizeOf(value); ok { // before the handler, which may load another value
		c.currentSize.Add(-1 * int64(size))
	}
	if c.onEvicted != nil {
		c.onEvicted(key, value)
	}
}

// Get gets value by key or load with fn if not found in cache
func (c *ExpirableCache) Get(key string, fn func() (any, error)) (data any, err error) {
	if v, ok := c.backend.Get(key); ok {
		c.hits.Add(1)
		return v, nil
	}

	// concurrent callers for the same key wait for the first load instead of loading on their own,
	// otherwise each of them would set the value and count its size again
	var expired any
	var replaced, stored, full bool
	data, err = c.loads.do(key, func() (any, error) {
		if v, ok := c.backend.Get(key); ok { // filled by the load we were waiting for
			c.hits.Add(1)
			return v, nil
		}

		loaded, loadErr := fn()
		if loadErr != nil {
			c.errors.Add(1)
			return loaded, loadErr
		}
		c.misses.Add(1)

		expired, replaced, stored, full = c.store(key, loaded)
		return loaded, nil
	})

	// OnEvicted is called only after the load of this key is over, as it may call back into the cache,
	// for this key too: for the expired entry store removed, and for the entries DeleteExpired removes
	if replaced && c.onEvicted != nil {
		c.onEvicted(key, expired)
	}
	if replaced && !stored {
		_ = c.eventBus.Publish(c.id, key) // the limits refused the new value, nothing replaces the removed entry
	}
	if full {
		c.backend.DeleteExpired()
	}
	return data, err
}

// store adds data to the backend if the limits allow it and reports whether it stored it and whether MaxCacheSize
// refused it. The checks and the insert run under one lock, otherwise concurrent loads of different keys
// all pass the checks and overshoot MaxKeys and MaxCacheSize.
// It also returns the expired entry of the key it removed, for the caller to report to OnEvicted.
func (c *ExpirableCache) store(key string, data any) (expired any, replaced, stored, full bool) {
	c.storeMu.Lock()
	defer c.storeMu.Unlock()

	// Set would replace an expired entry of the key without subtracting its size, so it is removed and
	// subtracted here. The caller publishes the removal only if the limits refuse the new value.
	if expired, replaced = c.backend.Remove(key); replaced {
		if size, ok := sizeOf(expired); ok {
			c.currentSize.Add(-1 * int64(size))
		}
	}

	if !c.allowed(key, data) {
		return expired, replaced, false, false
	}

	if size, ok := sizeOf(data); ok {
		if c.maxCacheSize > 0 && c.currentSize.Load()+int64(size) > c.maxCacheSize {
			return expired, replaced, false, true
		}
		c.currentSize.Add(int64(size))
	}

	c.backend.Set(key, data)
	return expired, replaced, true, false
}

// Invalidate removes keys with passed predicate fn, i.e. fn(key) should be true to get evicted
func (c *ExpirableCache) Invalidate(fn func(key string) bool) {
	// the keys are read under storeMu, so a key whose expired entry store is replacing is not missed,
	// and fn runs without it, as it may call back into the cache
	c.storeMu.Lock()
	keys := c.backend.Keys()
	c.storeMu.Unlock()
	matched := make([]string, 0, len(keys))
	for _, key := range keys {
		if fn(key) {
			matched = append(matched, key)
		}
	}
	// all matches go before the first OnEvicted, which may read another matched key
	type entry struct {
		key   string
		value any
	}
	removed := make([]entry, 0, len(matched))
	c.storeMu.Lock()
	for _, key := range matched {
		if value, ok := c.backend.Remove(key); ok {
			removed = append(removed, entry{key: key, value: value})
		}
	}
	c.storeMu.Unlock()
	for _, e := range removed {
		c.onBackendEvicted(e.key, e.value)
	}
}

// Peek returns the key value (or undefined if not found) without updating the "recently used"-ness of the key.
func (c *ExpirableCache) Peek(key string) (any, bool) {
	return c.backend.Get(key)
}

// Purge clears the cache completely.
func (c *ExpirableCache) Purge() {
	// OnEvicted runs after the lock, as it may call back into the cache
	c.storeMu.Lock()
	removed := c.backend.RemoveAll()
	c.storeMu.Unlock()
	for key, value := range removed {
		c.onBackendEvicted(key, value)
	}
}

// Delete cache item by key
func (c *ExpirableCache) Delete(key string) {
	// under storeMu, so the removal can't fall between store's removal of an expired entry and its add,
	// where it would find nothing to publish. OnEvicted runs after the lock, as it may call back into the cache
	c.storeMu.Lock()
	value, ok := c.backend.Remove(key)
	c.storeMu.Unlock()
	if ok {
		c.onBackendEvicted(key, value)
	}
}

// Keys returns cache keys
func (c *ExpirableCache) Keys() (res []string) {
	return c.backend.Keys()
}

// Stat returns cache statistics
func (c *ExpirableCache) Stat() CacheStat {
	return c.stat(c.size(), c.keys())
}

// String formats the hits, misses and errors, with no call to the backend, so it is safe in an OnEvicted handler
func (c *ExpirableCache) String() string {
	return c.stat(0, 0).String()
}

// Close kills cleanup goroutine
func (c *ExpirableCache) Close() error {
	c.backend.Close()
	return nil
}

// onBusEvent reacts on invalidation message triggered by event bus from another cache instance. The removal of
// a key is not published again: with OnEvicted handlers that reload it, two instances would invalidate each other
// without end.
func (c *ExpirableCache) onBusEvent(id, key string) {
	if id == c.id {
		return
	}
	if c.relayFlush(id, key) {
		return
	}
	if value, ok := c.backend.Remove(key); ok {
		c.drop(key, value)
	}
}

// dropStale removes the keys and does not publish them. It does not wait for OnEvicted, as the bus and Get of Scache
// call it, and the handler may wait for either of them.
func (c *ExpirableCache) dropStale(keys ...string) {
	var removed []evictedEntry
	c.storeMu.Lock()
	for _, key := range keys {
		value, ok := c.backend.Remove(key)
		if !ok {
			continue
		}
		if size, sized := sizeOf(value); sized {
			c.currentSize.Add(-1 * int64(size))
		}
		removed = append(removed, evictedEntry{key: key, value: value})
	}
	c.storeMu.Unlock()
	if c.onEvicted == nil {
		return
	}
	go func() {
		for _, e := range removed {
			c.onEvicted(e.key, e.value)
		}
	}()
}

// publishFlush sends a Scache Flush event to the other instances
func (c *ExpirableCache) publishFlush(event string) {
	_ = c.eventBus.Publish(c.id, event)
}

func (c *ExpirableCache) size() int64 {
	return c.currentSize.Load()
}

func (c *ExpirableCache) keys() int {
	return c.backend.ItemCount()
}

func (c *ExpirableCache) allowed(key string, data any) bool {
	if c.maxKeys > 0 && c.backend.ItemCount() >= c.maxKeys {
		return false
	}
	return c.fits(key, data)
}
