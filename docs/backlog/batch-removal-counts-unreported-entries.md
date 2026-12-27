---
worth: maybe
where: lru_cache.go:Purge
added: 2026-12-27
---
# A removal of several entries counts the ones not yet reported to OnEvicted

`Purge` of `LruCache` in v1 and v2 removes all the entries before it calls `OnEvicted` for each one. The same applies
to `Purge`, `Invalidate` and the cleanup of expired entries in v1 `ExpirableCache`. Each call subtracts the size of its
own entry only, so with `MaxCacheSize` set, a handler that loads a value larger than the entry just reported can have
it refused or evicted at once, although there is room for it.

Repro: `MaxCacheSize(10)`, entries of 5 bytes each under `a` and `b`, `Purge`, and a handler that loads a value
of 10 bytes under `c` at its first call. In `LruCache` this `c` is evicted, so a handler that loads `c` for every
key hangs, as in `lru-hang-when-onevicted-reloads-oversized-value.md`.

A fix subtracts the sizes of all the removed entries before the first call. `LruCache.update` and the loops in
`ExpirableCache` have all of them at that point. Only the cleanup of expired entries reports them one by one.
