---
worth: later
where: lru_cache.go:onBusEvent
added: 2026-12-26
---
# Without a Scache, an invalidation from the event bus is missed while the key is loading

`onBusEvent` removes only a key the cache already has. If the event comes while the key is loading, there is nothing to
remove, and the load then stores the value it read before the change. The instance keeps that stale value until it
expires, or until the next removal with no TTL.

Repro: instance A starts to load `k` and reads the old value, instance B changes the source and deletes its `k`,
then the load of A ends. The next `Get` of A returns the old value. Reproduced with v1 `LruCache` and
`ExpirableCache`, and both v2 caches handle the event the same way.

A `Scache` over the cache is not affected: it marks the running load of the key when the event comes and does not keep
its value. A fix is to do the same in the caches. It touches all four caches. Surfaced in the PR #70 review.
