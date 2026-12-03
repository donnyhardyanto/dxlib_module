# Open bugs

One `BUG-NNN` entry per bug; a fixed entry moves to [BUG_HISTORY.md](BUG_HISTORY.md) with the fixing
commit, which says `Fixes BUG-NNN`. The repository's GitHub issues are disabled.

## BUG-014: the endpoint rate limit keys on a client-sent X-Forwarded-For, so a client can step around it

- **Reported**: 2026-12-03, by the line-by-line audit of module/self.
- **Cause**: `module/self/self.go` `MiddlewareRequestRateLimitCheck` uses the whole `X-Forwarded-For` header as the
  rate-limit key whenever the request has one, and `aepr.Request.RemoteAddr` only otherwise. The header comes from
  the client (on E2EE endpoints from the decrypted payload's header), so a client that sends a new value on every
  request gets a new bucket every time and the limit of each rate-limited endpoint (login, pre-login, captcha)
  never applies: password guessing is not slowed by it. Behind a proxy that appends to the header, the key is the
  whole list, which the client's own first entry still changes.
- **Fix** (not made yet; the owner is asked which way, as it changes which key a deployment is limited by): read
  `X-Forwarded-For` only when the TCP peer is a trusted proxy, and then take the right-most address that is not a
  trusted proxy. A test sends requests with a new `X-Forwarded-For` each and expects them to share one bucket.

## BUG-003: TestValkeyRefusedCredentialReconnectsOnce fails now and then with "redis: client is closed"

- **Reported**: 2026-11-16, while adding the OpenBao provider. Seen in 2 of 5 runs of the whole credentials
  package after the OpenBao and PostgreSQL tests: `redis_connection_test.go:131: call after the rotation: ping on
  Valkey x at 127.0.0.1:26379/0: redis: client is closed`. On the tree before that change it passed 10 of 10 runs
  alone (`tools/test-valkey.sh -run TestValkeyRefusedCredentialReconnectsOnce -count=10`).
- **Likely cause** (not confirmed): the test sets `CloseGrace` to 10 ms. After `CLIENT KILL`, a call that took the
  old client gets a network error (not `WRONGPASS`), and go-redis retries it after a back-off of 8 ms or more.
  Meanwhile another call reconnects, and the old client is closed 10 ms later, so the retry finds it closed. That
  error is not an authentication error, so `RedisConnection.do` does not reconnect. The default `CloseGrace` of
  30 s does not hit this; a longer grace in the test, or treating `redis: client is closed` as a reason to take the
  new client, would.
- **Meanwhile**: `tools/test-credentials.sh` runs only the OpenBao and PostgreSQL tests; the Valkey tests run
  under `tools/test-valkey.sh`.
