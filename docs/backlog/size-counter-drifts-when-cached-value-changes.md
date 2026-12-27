---
worth: maybe
where: expirable_cache.go:Get
added: 2026-12-26
---
# The size counter drifts when a cached value changes its size

`ExpirableCache` in v1 and v2 adds the size of a value when it stores it, and computes the size again to subtract it when
it removes the value. The values are stored as is and the README says that they can be changed outside of the cache, so
the two sizes can differ. The difference stays in `Stat().Size` even when no keys are left, and only `Purge` of v2
`ExpirableCache` resets it. With `MaxCacheSize` set, a counter that is too high makes the cache refuse new values
although there is room, and one that is too low lets it grow over the limit.

Repro: `MaxCacheSize(10)`, store a `Sizer` that reports 10, make it report 0, delete it. The cache has no keys and a
size of 10, and a value of 5 bytes loaded next is not kept.

A fix keeps the size counted at the time of storing, as `LruCache` does, and subtracts that one, also when an expired
entry is replaced. Surfaced in the review of the fix for the reload loop between caches (PR #72).
