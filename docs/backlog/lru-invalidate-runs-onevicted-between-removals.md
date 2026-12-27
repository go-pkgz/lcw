---
worth: later
where: lru_cache.go:Invalidate
added: 2026-12-26
---
# LruCache.Invalidate runs OnEvicted between matching removals

`LruCache.Invalidate` (v1 and v2) removes the matching keys one at a time and calls `OnEvicted` after each one. A
handler for the first key can still read a second key that is about to be removed, and cache a value built from that
stale data. 6d2c6af fixed this order for v1 `ExpirableCache`
(`TestExpirableCache_InvalidateRemovesMatchesBeforeCallbacks`). `scache-remote-flush-evicts-between-removals.md` is the
same problem in `Scache.flush`.

Fix: call the predicate for all the keys first, outside `updateMu`, then remove all the matches in one `update` call.
That makes `Invalidate` count the entries not yet reported, as in `batch-removal-counts-unreported-entries.md`.
Surfaced in the review of PR #72.
