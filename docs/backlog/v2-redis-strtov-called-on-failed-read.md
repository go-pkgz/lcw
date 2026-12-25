---
worth: later
where: v2/redis_cache.go:Get
added: 2026-12-25
---
# v2 RedisCache.Get calls StrToV when the first Redis read fails

For a named string type, when the first read returns an error other than `redis.Nil`, `Get` passes the empty
string to `StrToV` and returns the result beside the error. A converter that does not expect an empty string
can panic while Redis is down. The second read, inside the load, returns the zero value without calling the
converter. A plain `string` cache never calls `StrToV`.

The fix is to return the zero value for an error of the first read too, with a test on a named string type
whose converter fails the test when called. It changes the value returned beside the error, so it goes in
the release notes. Surfaced in the PR #62 review.
