---
worth: maybe
where: lru_cache.go:init
added: 2026-12-25
---
# a value loaded in OnEvicted is not cached, the removed size still counts

The eviction callbacks call `OnEvicted` before they subtract the size of the removed value. A handler that
loads another value sees the old size in `currentSize`. With `MaxCacheSize(10)`, deleting a ten-byte `a`
while the handler loads a ten-byte `b` leaves the cache empty. v1 `ExpirableCache` refuses `b`, which costs
one extra load. Both LRU caches add `b` and evict it at once, so they also call `OnEvicted` for it and publish
its invalidation, and the other instances on the event bus drop their copy of `b`.

The same order is in `expirable_cache.go:onBackendEvicted` and `v2/lru_cache.go:init`. The fix is to subtract
the size before the handler runs, in all three. Best done together with
`lru-hang-when-onevicted-reloads-oversized-value`. Surfaced in the PR #62 review.
