---
worth: maybe
where: scache.go:Scache.flush
added: 2026-12-26
---
# A Scache flush received from the bus is published again key by key

`Scache.onFlushEvent` (v1 and v2) removes the matching keys with `Delete`, which publishes each one, although the flush
came from another instance. `endLoad` does the same for a load the flush marked. Each instance that removed the key this
way sends its own event. An instance that has loaded the key again by then drops the fresh value. With `LruCache` and
v1 `ExpirableCache` it stops after one round, as they do not publish a key they received. v2 `ExpirableCache` does.

A fix needs a removal that does not publish, used only for a flush from the bus, and `endLoad` has to know which kind of
flush marked the load. It has to be decided first whether subscribers that understand only plain keys, and not the flush
event, rely on these messages. Surfaced in the review of PR #72.
