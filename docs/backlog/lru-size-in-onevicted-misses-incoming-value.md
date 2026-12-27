---
worth: maybe
where: lru_cache.go:store
added: 2026-12-26
---
# Stat in OnEvicted misses the size of the value being added

When `LruCache` is at `MaxKeys`, `backend.Add` calls `OnEvicted` for the removed entry before `store` counts the size
of the new one. `Stat().Size` in the handler is too low by that size, and can become negative if the handler loads
another key: with `MaxKeys(1)` and values of one byte, load `a`, then `b`, and load `c` in the handler for `a`. The
handler for `b` gets -1. The size is right again once `Get` returns, and `MaxCacheSize` is enforced then.
`v2/lru_cache.go:store` is the same.

Counting the size before `backend.Add` looks like the fix, but a concurrent `store` then sees bytes that are not in the
cache yet and can evict an entry too early. A fix needs a test with concurrent loads. Surfaced in the PR #70 review.
