---
worth: later
where: redis_cache.go:RedisCache.Get
added: 2026-11-28
---
# v1 RedisCache refuses named string types

v1 `RedisCache.Get` passes the loaded value straight to go-redis, which refuses a named string type that
does not implement `encoding.BinaryMarshaler` (`type ID string`). Every `Get` returns
`redis: can't marshal ... (implement encoding.BinaryMarshaler)` and the value is never cached (reproduced
with miniredis: errors=2, keys=0). PR #56 fixes the same bug in v2 with `RedisCache.toRedis`.

Fix: mirror v2's `toRedis` in v1. Values are `any` there, so convert when `reflect.ValueOf(data).Kind()` is
`reflect.String` and the value is neither `string` nor `encoding.BinaryMarshaler`, and add a miniredis test
like v2's `TestRedisCache_NamedStringType`. The README line "store strings, byte slices or numbers only" is
true as written but does not mention named string types.
