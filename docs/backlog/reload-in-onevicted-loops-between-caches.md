---
worth: maybe
where: lru_cache.go:init
added: 2026-12-27
---
# Caches on one event bus invalidate each other without end when OnEvicted reloads the key

A cache that removes a key because of an event from another cache publishes that removal too. If two caches on one
event bus hold the same key and both `OnEvicted` handlers load it again, one `Delete` starts a loop: the second cache
removes, reloads and publishes, then the first one does the same. `LruCache` in v1 and v2 and v1 `ExpirableCache` do
it. With a bus in memory, one `Delete` led to about 150,000 removals in 0.3 seconds.

A fix is to publish no removal that came from the bus. That changes what the other caches get, and the tests expect
the second event today.
