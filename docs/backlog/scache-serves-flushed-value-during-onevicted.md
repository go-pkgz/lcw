---
worth: later
where: scache.go:Scache.Get
added: 2026-12-26
---
# Scache serves a flushed value while OnEvicted of the same load runs

`Scache.Get` removes a value that a `Flush` marked in the deferred `endLoad`, once `Get` of the backend returns.
`LruCache.Get` stores the value first and then calls `OnEvicted` for the entries it evicted, so until the last handler
returns, other callers find the old value in the cache, although the `Flush` is over. `v2/scache.go` is the same.

Repro: an `LruCache` with `MaxKeys(1)` under `Scache`, with `b` stored. Load `a` from another partition, and flush the
partition of `a` in its loader before it returns the old value. Storing `a` evicts `b`. While the handler for `b` is
blocked, `Get` of `a` returns the old value. After the handler returns, `Get` loads the new one.

A load that `Flush` marked should return its value to its caller without making it available to later `Get` calls.
Removing it between the store and the handlers only shortens the window. The fix has to work across `Scache` and
`LruCache`, in v1 and v2. Older than PR #74, surfaced in its review.
