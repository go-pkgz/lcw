---
worth: later
where: eventbus/redis.go:NewRedisPubSub
added: 2026-12-29
---
# NewRedisPubSub waits without end for the confirmation of its subscription

`NewRedisPubSub` reads the confirmation with `Receive`, which has no time limit. If Redis answers the handshake but never
confirms the subscription, the call blocks, and the caller has no bus to close yet. `v2/eventbus/redis.go` is the same.

Reproduced with a fake Redis that answers `HELLO` and ignores `SUBSCRIBE`: still blocked after 25 seconds. It takes a
Redis or a proxy that stalls at that moment, so it is rare.

A likely fix is a time limit on this one read, so the constructor returns its usual "problem subscribing" error. The
limit has to be chosen, as a Redis slower than that would now fail at startup. Surfaced in the PR #76 review.
