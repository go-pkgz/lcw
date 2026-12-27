---
worth: maybe
where: expirable_cache.go:Purge
added: 2026-12-27
---
# A removal of several entries counts the ones not yet reported to OnEvicted

`Purge`, `Invalidate` and the cleanup of expired entries of v1 `ExpirableCache` remove all the entries before they call
`OnEvicted` for each one. Each call subtracts the size of its own entry only, so with `MaxCacheSize` set, a handler that
loads a value larger than the entry just reported can have it refused, although there is room for it.

Repro: `MaxCacheSize(10)`, entries of 5 bytes each under `a` and `b`, `Purge`, and a handler that loads a value
of 10 bytes under `c` at its first call.

A fix subtracts the sizes of all the removed entries before the first call. The loops in `ExpirableCache` have all of
them at that point. Only the cleanup of expired entries reports them one by one.
