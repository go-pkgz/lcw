---
worth: later
where: eventbus/redis.go:Subscribe
added: 2026-12-26
---
# Redis event bus loses a message that is half read when the read times out

`Subscribe` reads with `ReceiveTimeout` of 10 seconds. If only a part of a message has arrived when the time is up,
go-redis drops that part and keeps the connection, so the message is lost and the instance keeps a stale value.
It does not depend on the protocol, RESP2 and RESP3 both lose it. `v2/eventbus/redis.go` is the same.

Reproduced with a proxy that delivers all but the last 6 bytes of a message 9 seconds after `Subscribe` and the rest
2.5 seconds later: of three messages, the last two arrive. It takes a message split at that moment, so it is rare.

A likely fix is to read with no timeout and let `Close` interrupt the read, with the pause after a failed read kept.
Surfaced in the PR #70 review.
