---
worth: yes
where: v2/expirable_cache.go:NewExpirableCache
added: 2026-12-26
---
# v2 ExpirableCache panics with a TTL under 100 nanoseconds

golang-lru v2.0.7 divides the TTL by 100 for the interval of its cleanup ticker. A TTL from 1 to 99 ns gives
zero, and `time.NewTicker` panics with "non-positive interval for NewTicker". It happens in the goroutine that
`expirable.NewLRU` starts, so the caller cannot recover and the process ends.

Repro: `NewExpirableCache(NewOpts[string]().TTL(30))`, an easy slip for `30*time.Second`. The URL
`mem://expirable?ttl=1ns` takes the same path.

The fix is to return an error for a TTL from 1 to 99 ns before the backend is made. `TTL(0)` stays valid. Surfaced
in the PR #68 review.
