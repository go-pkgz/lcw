---
worth: yes
where: url.go:New
added: 2026-12-26
---
# a semicolon in a cache URL silently drops options, Purge can then flush the Redis database

`New` reads the options with `u.Query()`, which discards a query pair holding an unescaped semicolon and
ignores the parsing error. `redis://host:6379?db=1&max_keys=50;redis_key_prefix=lcw:` makes a cache with no key
limit and no prefix. Without a prefix `Purge` runs `FlushDB`, which removes the keys of every application in
that database. `v2/url.go:New` is the same.

Repro with v2 and miniredis: set a foreign key in db 1, make the cache from that URL and call `Purge`. The
foreign key is gone, while with `&` in place of `;` it stays.

The fix is to parse `u.RawQuery` with `url.ParseQuery` and return its error through `uriError`, which keeps the
password out of the text. A URL accepted today is then refused, so it goes in the release notes. Surfaced in
the PR #68 review.
