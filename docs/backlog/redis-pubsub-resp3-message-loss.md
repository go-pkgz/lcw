---
worth: later
where: eventbus/redis.go:NewRedisPubSub
added: 2026-11-29
---
# Redis event bus can drop RESP3 pub/sub messages on go-redis v9.18

`NewRedisPubSub` (v1 and v2) builds its client with `redis.Options{Addr: addr}`, so it uses go-redis's
default RESP3 protocol. go-redis v9.18.0's `proto.Reader.PeekPushNotificationName` peeks at most 36 bytes
of buffered data. When a push frame header straddles a buffer fill, it returns a truncated name ("messa"),
the push processor misroutes the frame and the message is dropped. Upstream fixed this in v9.20.1
(redis/go-redis#3839, #3842). For lcw, a dropped message means a node misses an invalidation and serves a
stale entry until TTL or eviction. Not reproduced against lcw; exposure follows from the default protocol.

Surfaced reviewing PR #58. The fix that review asked for keeps go-redis at v9.18.0, because v9.19 to v9.22
leak the socket after a failed AUTH and v9.23+ (the leak fix) needs go 1.26.

Fix: move to go-redis v9.23+ when lcw raises its go directive to 1.26, or set `Protocol: 2` on the event
bus client so pub/sub messages do not go through the push-notification path.
