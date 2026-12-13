---
worth: yes
where: lru_cache.go:LruCache
added: 2026-12-13
---
# release notes must warn that the embedded CacheStat fields stay at zero

PR #59 moved the hit, miss and error counters of `LruCache`, `ExpirableCache` and `RedisCache` (v1 and v2)
to private `atomic.Int64` values, because 64-bit atomics on the embedded `CacheStat` fields panicked on
linux/386. The caches still embed the exported `CacheStat`, so code that reads `lc.Hits`, `lc.CacheStat`,
or JSON-marshals a cache still compiles after upgrading and gets 0. `Stat` is the supported read and the
README says so.

The warning belongs in the next v1 and v2 release notes, in the "Before, ..." form: "the embedded
`CacheStat` fields of the caches are no longer updated; read the statistics with `Stat()`. Before, `Get`
updated them, which panicked on 32-bit platforms." Ship it beside `v1-ttl-zero-release-note.md`. Delete
this item in the release that ships the note.
