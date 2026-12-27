package lcw

import (
	"fmt"
	"math"
	"sync"
	"sync/atomic"

	"github.com/go-pkgz/lcw/eventbus"
	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru"
)

// LruCache wraps lru.Cache with loading cache Get and size limits
type LruCache struct {
	options
	CacheStat // not updated, Stat reports the statistics
	counters
	flushRelay
	backend     *lru.Cache
	currentSize atomic.Int64
	id          string // uuid identifying cache instance
	loads       loadGroup
	updateMu    sync.Mutex // held while the backend changes, so each change collects only its own entries in evicted
	evicted     []evictedEntry
}

type evictedEntry struct {
	key   string
	value any
}

// NewLruCache makes LRU LoadingCache implementation, 1000 max keys by default
func NewLruCache(opts ...Option) (*LruCache, error) {
	res := LruCache{
		options: options{
			maxKeys:      1000,
			maxValueSize: 0,
			eventBus:     &eventbus.NopPubSub{},
		},
		id: uuid.New().String(),
	}
	if err := res.applyOptions(opts); err != nil {
		return nil, err
	}

	err := res.init()
	return &res, err
}

func (c *LruCache) init() error {
	onEvicted := func(key any, value any) { // runs inside the backend call that removed the entry, under updateMu
		c.evicted = append(c.evicted, evictedEntry{key: key.(string), value: value})
	}

	var err error
	// OnEvicted called automatically for evicted and manually deleted
	maxKeys := c.maxKeys
	if maxKeys <= 0 { // 0 means unlimited, lru backend requires a positive size
		maxKeys = math.MaxInt
	}
	if c.backend, err = lru.NewWithEvict(maxKeys, onEvicted); err != nil {
		return fmt.Errorf("failed to make lru cache backend: %w", err)
	}

	// subscribed once the backend exists, as the bus can deliver an event from another instance right away
	if err := c.eventBus.Subscribe(c.onBusEvent); err != nil {
		return fmt.Errorf("can't subscribe to event bus: %w", err)
	}
	return nil
}

// Get gets value by key or load with fn if not found in cache
func (c *LruCache) Get(key string, fn func() (any, error)) (data any, err error) {
	if v, ok := c.backend.Get(key); ok {
		c.hits.Add(1)
		return v, nil
	}

	// concurrent callers for the same key wait for the first load instead of loading on their own,
	// otherwise each of them would add the value and count its size again
	return c.loads.do(key, func() (any, error) {
		if v, ok := c.backend.Get(key); ok { // filled by the load we were waiting for
			c.hits.Add(1)
			return v, nil
		}

		data, err := fn()
		if err != nil {
			c.errors.Add(1)
			return data, err
		}
		c.misses.Add(1)

		c.store(key, data)
		return data, nil
	})
}

// store adds data to the backend if the limits allow it, and removes the oldest entries while the cache is over MaxCacheSize
func (c *LruCache) store(key string, data any) {
	if !c.fits(key, data) {
		return
	}
	c.update(func() { c.backend.Add(key, data) })

	size, ok := sizeOf(data)
	if !ok {
		return
	}
	c.currentSize.Add(int64(size))
	for c.maxCacheSize > 0 && c.currentSize.Load() > c.maxCacheSize {
		var removed bool
		c.update(func() { _, _, removed = c.backend.RemoveOldest() })
		if !removed { // nothing left to evict
			break
		}
	}
}

func (c *LruCache) update(fn func()) {
	for _, e := range c.collect(fn) {
		c.drop(e)
		_ = c.eventBus.Publish(c.id, e.key) // signal invalidation to other nodes
	}
}

// collect runs fn, a change of the backend, and returns the entries it removed. The caller handles them after the
// lock is released, as OnEvicted may call back into the cache.
func (c *LruCache) collect(fn func()) []evictedEntry {
	c.updateMu.Lock()
	defer c.updateMu.Unlock()
	fn()
	res := c.evicted
	c.evicted = nil
	return res
}

func (c *LruCache) drop(e evictedEntry) {
	if size, ok := sizeOf(e.value); ok { // before the handler, which may load another value
		c.currentSize.Add(-1 * int64(size))
	}
	if c.onEvicted != nil {
		c.onEvicted(e.key, e.value)
	}
}

// Peek returns the key value (or undefined if not found) without updating the "recently used"-ness of the key.
func (c *LruCache) Peek(key string) (any, bool) {
	return c.backend.Peek(key)
}

// Purge clears the cache completely.
func (c *LruCache) Purge() {
	c.update(c.backend.Purge)
}

// Invalidate removes keys with passed predicate fn, i.e. fn(key) should be true to get evicted
func (c *LruCache) Invalidate(fn func(key string) bool) {
	for _, k := range c.backend.Keys() { // Keys() returns copy of cache's key, safe to remove directly
		if key, ok := k.(string); ok && fn(key) {
			c.Delete(key)
		}
	}
}

// Delete cache item by key
func (c *LruCache) Delete(key string) {
	c.update(func() { c.backend.Remove(key) })
}

// Keys returns cache keys
func (c *LruCache) Keys() (res []string) {
	keys := c.backend.Keys()
	res = make([]string, 0, len(keys))
	for _, key := range keys {
		res = append(res, key.(string))
	}
	return res
}

// Stat returns cache statistics
func (c *LruCache) Stat() CacheStat {
	return c.stat(c.size(), c.keys())
}

// String formats the hits, misses and errors, with no call to the backend, so it is safe in an OnEvicted handler
func (c *LruCache) String() string {
	return c.stat(0, 0).String()
}

// Close does nothing for this type of cache
func (c *LruCache) Close() error {
	return nil
}

// onBusEvent reacts on invalidation message triggered by event bus from another cache instance. The removal of
// a key is not published again: with OnEvicted handlers that reload it, two instances would invalidate each other
// without end.
func (c *LruCache) onBusEvent(id, key string) {
	if id == c.id { // prevent reaction on event from this cache
		return
	}
	if c.relayFlush(key) {
		return
	}
	for _, e := range c.collect(func() { c.backend.Remove(key) }) {
		c.drop(e)
	}
}

// publishFlush sends a Scache Flush event to the other instances
func (c *LruCache) publishFlush(event string) {
	_ = c.eventBus.Publish(c.id, event)
}

func (c *LruCache) size() int64 {
	return c.currentSize.Load()
}

func (c *LruCache) keys() int {
	return c.backend.Len()
}
