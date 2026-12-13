---
worth: later
where: scache.go:Scache.flush
added: 2026-12-13
---
# Scache flush runs OnEvicted between matching removals

`Scache.flush` (v1 and v2) deletes the matching keys one at a time, so on a v1 `ExpirableCache` each
`OnEvicted` runs before the next match is removed. A handler that reads another key of the same scope gets
its stale value. 6d2c6af fixed this ordering for `Invalidate` (remove the whole batch, then call the
callbacks; `TestExpirableCache_InvalidateRemovesMatchesBeforeCallbacks`).

Not introduced by PR #59: local flushes always did this, and peers already removed keys one bus event at a
time. Since #59, peers also run it on a remote flush for keys the flusher did not hold. Fix: give
`Scache.flush` a batch removal, as `Invalidate` does, so the callbacks run after every match is gone.
Surfaced in the PR #59 review.
