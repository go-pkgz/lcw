---
worth: later
where: lru_cache.go:store
added: 2026-12-25
---
# LruCache hangs when OnEvicted reloads a value larger than MaxCacheSize

A value larger than the whole `MaxCacheSize` is added and evicted at once by `store`, which runs inside
the load of its key. `store` reports the evicted value to `OnEvicted` there, so a handler that calls `Get` for the
same key waits in `loadGroup.do` for the load that waits for the handler. Both hang, and so does every later `Get`
of that key. `v2/lru_cache.go:store` is the same. The `OnEvicted` godoc allows calls to the same cache.

Repro: `MaxCacheSize(1)`, load `"ab"`, reload the key in the handler. Present since v1.2.0, when #51 made
concurrent loads of one key wait for each other.

A value that fits hangs too, with no size limit at all: with `MaxKeys(1)`, load `a`, then `b`, and reload each
evicted key in the handler. Adding `b` evicts `a`, the reload of `a` evicts `b`, and the reload of `b` waits for the
load of `b` that waits for the handler.

A fix is to call the handler for the key being loaded after the load ends, as v1 `ExpirableCache.Get`
does, with the size accounting and the bus publish kept. That removes the wait, but the handler above would then
reload `a` and `b` in turn without end, so what a handler may reload has to be decided first. Surfaced in the PR #62
review, the case with `MaxKeys` in the PR #70 review.
