# Open bugs

One `BUG-NNN` entry per bug; a fixed entry moves to [BUG_HISTORY.md](BUG_HISTORY.md) with the fixing
commit, which says `Fixes BUG-NNN`. The repository's GitHub issues are disabled.

## BUG-004: passkey DBStore.Add can store more passkeys than maxPerUser under concurrent adds

- **Reported**: 2026-12-03, found while writing the device registry's limit check (`module/device`). Present since
  the passkey module came in (985b23a, 2026-11-15; v2.0.0 and later).
- **Cause**: `module/passkey/store_db.go` `Add` counts the user's passkeys with `SELECT ... FOR UPDATE` and inserts
  when the count is under the limit. `FOR UPDATE` locks only the rows that exist when it runs. For a user with no
  passkeys there is no row to lock, so two concurrent adds both count 0 and both insert. With rows present, the
  second add waits for the first to commit, then re-reads only the rows it had locked, not the row the first
  inserted, so both pass at a count of `maxPerUser - 1` as well. Each add then holds one more than the limit
  allows. `MemoryStore` takes a mutex and is not affected.
- **Fix** (not made yet): take a transaction-level advisory lock on the user before counting, as
  `module/device` `DBStore.Add` does (`pg_advisory_xact_lock(hashtextextended('<text>:' || user uuid, seed))`),
  so adds of one user run one after another whether or not the user has rows. A test runs concurrent adds for a
  user with none and for one at `maxPerUser - 1`, and expects exactly `maxPerUser` rows.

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
