---
worth: yes
where: scache.go:Key.String
added: 2026-11-09
---
# release notes must warn that Redis-backed Scache keys can alias after the escaping change

PR #55 (17cc803) escapes `%`, `@` and `$` inside each Scache key part, in v1 and v2. A key written by an
older version for a part with a literal `%40`, `%24` or `%25` is byte-identical to the new key for the
decoded part: the old key for id `/a%40b` equals the new key for `/a@b`. `RedisCache.Get` returns it as a
hit and skips the loader, so the new request gets the old value until the entry expires. Default TTL is
5m; with `TTL(0)` it never expires, and old instances in a rolling deploy keep writing legacy keys.

Affects only Scache over `RedisCache` (v1 bytes, v2 `Scache[string]`). In-memory backends start empty
after an upgrade. remark42 uses LRU plus Redis pub/sub, not `RedisCache`, so it is not exposed. Other
pre-upgrade keys for parts containing `%`, `@` or `$` become cold misses, which is harmless.

A key-format marker in `Key.String` would avoid the alias, but it changes every key string, including
keys with none of these characters. That is wider than the defect, so the fix is a release-note line for
both v1 and v2: "Scache keys whose parts contain %, @ or $ change their string form. Redis-backed Scache
users should purge the Redis db or change RedisKeyPrefix when upgrading." Delete this item in the release
that ships the note.
