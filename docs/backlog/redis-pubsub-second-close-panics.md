---
worth: yes
where: eventbus/redis.go:RedisPubSub.Close
added: 2026-12-26
---
# RedisPubSub.Close godoc does not say that a second call panics

`Close` closes the `done` channel with no guard, so a second call panics with "close of closed channel". A
service that has `defer bus.Close()`, as in the README, and also closes the bus on shutdown hits it. The godoc
says nothing about it, while `Subscribe` on the same type says "Should not be called more than once".
`v2/eventbus/redis.go` is the same.

The fix is one line in both godocs: it must not be called more than once. Surfaced in the PR #68 review.
