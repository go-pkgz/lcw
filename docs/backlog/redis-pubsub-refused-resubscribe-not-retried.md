---
worth: later
where: eventbus/redis.go:Subscribe
added: 2026-12-29
---
# Redis event bus never subscribes again after a refused resubscription

After a lost connection go-redis reconnects and sends `SUBSCRIBE` without waiting for the answer. If Redis refuses it with
`NOPERM`, `ReceiveTimeout` returns that error and go-redis keeps the connection, so the loop goes on reading a connection
with no subscription. The instance then keeps stale values until the connection drops again or the application restarts,
even after the permission is back. `v2/eventbus/redis.go` is the same.

Reproduced with a fake Redis that confirms the first subscription and refuses the next one: one `SUBSCRIBE` after the
reconnect, none in the 23 seconds after it would be accepted again. It takes a change of access rules and a reconnect
together, so it is rare.

A likely fix is to subscribe again, after the pause, when the read returns an error from Redis itself. Surfaced in the
PR #76 review.
