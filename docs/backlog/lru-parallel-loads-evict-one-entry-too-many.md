---
worth: maybe
where: lru_cache.go:store
added: 2026-12-26
---
# Parallel loads can evict more LruCache entries than MaxCacheSize needs

`LruCache.store` (v1 and v2) checks the size limit outside `updateMu`. Two loads that end together can both see the
cache over `MaxCacheSize`, and each removes an entry when one removal was enough. The cost is an extra load of the
entry removed for nothing, and an extra event on the bus.

Repro: `MaxCacheSize(10)`, a value of 8 bytes, then two values of 3 bytes loaded in parallel. Both fit once the first
value is gone, but in 2 of 20,000 runs one of them was evicted too.

A fix makes the check, the removal and the change of the size one step under the lock, with `OnEvicted` and the publish
left outside. Surfaced in the review of PR #72.
