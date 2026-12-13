---
worth: later
where: v2/expirable_cache.go:NewExpirableCache
added: 2026-12-13
---
# v2 ExpirableCache leaks its cleanup goroutine when Subscribe fails

PR #59 moved `Subscribe` after `expirable.NewLRU` in the v2 `NewExpirableCache`, so an event arriving
during subscription no longer hits a nil backend. With a TTL other than 0, `NewLRU` starts a cleanup
goroutine that golang-lru cannot stop, so when a custom `PubSub` returns an error from `Subscribe`, each
failed constructor leaves a goroutine holding the cache, the bus and the callbacks. Retrying during a bus
outage adds more. Before #59 the error returned before the backend existed. v1 calls `backend.Close()` on
this path.

Only a custom bus is affected: Nop and Redis `Subscribe` return nil. Moving `Subscribe` back first would
bring back the nil-backend panic, so the fix is a readiness gate: subscribe first and have `onBusEvent`
ignore events until the backend is set. Surfaced in the PR #59 review.
