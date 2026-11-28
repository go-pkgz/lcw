---
worth: yes
where: expirable_cache.go:ExpirableCache.Purge
added: 2026-11-28
---
# Purge resets the size counter while a store can be in flight

`ExpirableCache.Purge` runs `backend.Purge()` and then sets `currentSize` to 0, without `storeMu`.
`backend.Purge` calls the per-entry eviction callbacks (user `OnEvicted` plus one `Publish` each) after it
unlocks, so a `store` that adds a value inside that loop has its size wiped by the reset. Reproduced at
17cc803c through the public API: OnEvicted blocked during Purge while another key loaded gave
`Stat().Size=0` with one key, and then 3 live 10-byte values under `MaxCacheSize(20)`. The cache admits
data past `MaxCacheSize` and under-reports `Stat().Size`. PR #56 adds one more small window (Purge between
store's removal of an expired entry and the subtraction of its size).

Fix: delete the reset and rely on per-entry subtraction. That is safe only once PR #56 is in, since its
store subtracts the size of the expired entry it replaces; before it, the reset was the only thing
correcting the reload drift. The v1 suite plus both probes pass with the reset removed on the PR #56 head.
`LruCache.Purge` (v1 and v2) and `v2` `ExpirableCache.Purge`/`Close` have the same reset; check each the
same way.
