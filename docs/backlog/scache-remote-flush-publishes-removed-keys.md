---
worth: later
where: scache.go:Scache.flush
added: 2026-12-26
---
# A Scache flush received from the bus is published again key by key

`Scache.onFlushEvent` (v1 and v2) removes the matching keys with `Delete`, which publishes each one, although the flush
came from another instance. `endLoad` does the same for a load the flush marked. Each instance that removed the key this
way sends its own event. An instance that has loaded the key again by then drops the fresh value. With `LruCache` and
v1 `ExpirableCache` it stops after one round, as they do not publish a key they received. v2 `ExpirableCache` does.

The instance that flushed pays for it too. If such an event arrives while its first `Get` after the `Flush` is loading the
key, that `Get` returns the value without keeping it, and the next `Get` loads the key again. Measured with 2 and 5
instances that all held the key and a loader of 50 ms: two loads in every run, with all four caches, and no wrong value.
A `Delete` on a v2 `ExpirableCache` has the same effect.

A fix needs a removal that does not publish, used only for a flush from the bus, and `endLoad` has to know which kind of
flush marked the load. It has to be decided first what happens to instances older than v1.2.4 and v2.1.4: they understand
only plain keys and not the flush event, so they need these messages for a key the flushing instance did not hold.
Surfaced in the review of PR #72.
