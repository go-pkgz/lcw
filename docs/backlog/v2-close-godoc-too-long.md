---
worth: later
where: v2/expirable_cache.go:ExpirableCache.Close
added: 2026-11-28
---
# v2 ExpirableCache.Close godoc describes race ordering instead of its contract

PR #56 gives `Close` a 9-line godoc over a 4-line body, mostly about how removals race with `Close` and
with a reload ("the reload may publish the removal in its place"). Callers reading pkg.go.dev need two
facts: Close removes all entries calling `OnEvicted` and publishes none of them on the event bus, and the
backend cleanup goroutine keeps running (hashicorp/golang-lru#159). The `store` comments in v1 and v2
have the same shape.

The PR 56 review asked the author to trim these. Delete this item if the merged version does; otherwise
cut the godoc to that contract and move any needed interleaving detail into a comment in `store`.
