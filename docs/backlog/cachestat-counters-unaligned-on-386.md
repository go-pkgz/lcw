---
worth: maybe
where: cache.go:CacheStat
added: 2026-11-29
---
# CacheStat int64 counters may panic on linux/386

`LruCache` and `ExpirableCache` (v1 and v2) embed `CacheStat` and update its `Hits`, `Misses` and `Errors`
`int64` fields with `atomic.AddInt64`. On 32-bit platforms 64-bit atomics need 8-byte alignment, and the
embedded struct's offset does not guarantee it. PR #58's description reports a linux/386 program that
panics on a loader error in the v1 `ExpirableCache` and `LruCache`, and on a hit or successful load in
their v2 equivalents. Not verified here; `currentSize` already moved to `atomic.Int64` in #56, which is
always aligned.

Fix: turn the counters into `atomic.Int64` fields, or move `CacheStat` to the start of each struct.
`CacheStat` is exported and returned by `Stat()`, so changing its field types is an API change; keeping
the public struct and holding atomic counters privately avoids that. Only worth doing if 386 support
matters to anyone.
