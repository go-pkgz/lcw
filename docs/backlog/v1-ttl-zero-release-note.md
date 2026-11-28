---
worth: yes
where: internal/cache/options.go:TTL
added: 2026-11-28
---
# v1 release notes must warn that TTL(0) now means no expiry

PR #56 maps `TTL(0)` in the v1 `ExpirableCache` (and `mem://expirable?ttl=0`) to no expiry, matching v2 and
`RedisCache`. Before it, the internal cache set `expiresAt = now` for TTL 0, so every `Get` missed and ran
the loader. A v1 user who relied on that to load on every read gets the first result served until
`Delete`, `Invalidate` or `Purge`, for up to `MaxKeys` keys (1000 by default).

README and godoc describe the new behaviour correctly and must not carry history, so the warning belongs
in the next v1 release notes, in the "Before, ..." form used for v2.1.2: "v1 `TTL(0)` now keeps entries
without expiry; before, every entry expired as it was stored. Use `nop://` or `lcw.NewNopCache()` to load
on every read." Ship it in the same release as the Scache key escaping note
(`redis-scache-keys-alias-after-escaping.md`). Delete this item in the release that ships the note.
