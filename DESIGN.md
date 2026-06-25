# DESIGN

## 1. Architecture

Three thin layers, one authoritative store:

```
HTTP (chi router)  ──►  store (database/sql)  ──►  MySQL 8 / InnoDB
 validate at           one transaction per          ACID + row locks
 the boundary          mutation; ledger + dedup      + crash recovery
```

- `internal/api` — chi routing (+ panic-recovery middleware), strict input
  validation, error rendering. It owns no state and makes no money decisions.
- `internal/store` — every mutation (`Credit`, `Purchase`, `Claim`) runs in a
  single transaction that applies the effect, writes an audit ledger row, and
  records the idempotency result **together**.
- MySQL is the single source of truth. The server is stateless and can be killed
  and restarted freely.

The economy is **authoritative**: the client never sends a balance or asserts a
price. It sends an `amount`/`price` to apply; the server computes and owns the
resulting balance, inventory, and claim set.

## 2. Datastore choice: MySQL 8 / InnoDB — and why

I picked MySQL/InnoDB because this problem is *exactly* what a transactional
relational engine is for, and because I can reason about its guarantees concretely
rather than hand-wave:

- **Durability across `kill -9`.** With `innodb_flush_log_at_trx_commit = 1`
  (set explicitly in `docker-compose.yml`), InnoDB fsyncs the redo log before
  `COMMIT` returns. On restart, crash recovery replays the redo log: every
  committed transaction is intact, every in-flight transaction is rolled back.
  The doublewrite buffer protects against torn page writes. Data lives on a named
  volume, so the container dying does not erase it.
- **Atomicity.** A purchase's debit, item grant, ledger entry, and idempotency
  record are one transaction — they all commit or none do. There is no window
  where a debit exists without its grant.
- **Concurrency.** InnoDB gives row-level locking, so two requests on the *same*
  wallet serialize on that row while requests on *different* wallets run in
  parallel.
- **Deduplication.** A `UNIQUE`/`PRIMARY KEY` constraint is a clean, race-proof
  dedup primitive: the database itself rejects the second writer.

SQLite would give the same correctness with a simpler crash demo (one file); I
chose MySQL because it is what I would actually run for a multi-instance game
backend, and the crash test proves durability against a *real* server restart, not
just a process restart. The trade-off — a second container and a slightly heavier
crash harness — is worth the realistic durability story.

## 3. Non-duplicate (exactly-once) strategy

### Mechanism

Clients send an `Idempotency-Key` header on `credit` and `purchase`. The key is
the `PRIMARY KEY` of the `idempotency_keys` table. The critical detail is that the
key is claimed **in the same transaction as the effect**:

```
BEGIN
  INSERT INTO idempotency_keys (id_key, …)   -- claim the key
  …apply the effect (debit/credit, grant, ledger)…
  UPDATE idempotency_keys SET response = …    -- store the first response
COMMIT
```

- **First request:** the INSERT succeeds, the effect is applied, the response is
  stored, all atomically.
- **Concurrent duplicate:** the second INSERT of the same key *blocks* on InnoDB's
  unique index until the first transaction finishes. If the first **commits**, the
  second gets a duplicate-key error (MySQL 1062), rolls back, reads the committed
  response, and **replays** it — no second effect. If the first **rolls back**, the
  second proceeds normally.
- **Retry after a crash:** the stored idempotency row is durable, so a retry after
  restart replays the original response. Exactly once across restarts.

Because the dedup record and the effect share a transaction, a `kill -9` mid-purchase
can never leave a "key consumed but effect not applied" (or vice-versa) state.

### Rejections do not consume the key

A business rejection (insufficient funds) rolls the **whole** transaction back,
including the key claim. So the key is *not* burned, and a later retry — e.g. after
the player earns more — is re-evaluated against current state. Only committed
*effects* are memoized.

### Key reuse detection

Each record stores a SHA-256 fingerprint of `(method, path, body)`. If a key is
replayed with a *different* body (a client bug), we return `422 idempotency_key_reuse`
instead of silently returning the wrong response.

### Claim is idempotent without a key

`claim` deduplicates structurally on the `(reward_id, player_id)` PRIMARY KEY and
stores its first response, so it is exactly-once **even without** an
`Idempotency-Key` header. The header, if present, is recorded for provenance only.

### Retention

Idempotency keys and claim records are retained **indefinitely** in this
implementation — they are the durable proof of "already applied," and money
correctness must not depend on a key still being present. In production I would add
a TTL (e.g. 30 days) matched to the client's maximum retry window, purged by a
background job; keys older than any possible retry can be dropped without risking a
re-apply. This is called out as a deliberate, documented choice.

## 4. Atomicity, durability & isolation

- **What is atomic:** for a purchase, the conditional debit + inventory grant +
  ledger entry + idempotency record are one transaction. For a credit, the balance
  upsert + ledger entry + idempotency record. For a claim, the claim row + reward
  credit + ledger entry. Each is all-or-nothing.
- **`kill -9` mid-purchase:** the transaction was either committed (redo log
  fsynced → fully present after recovery) or not (rolled back on recovery →
  nothing applied). There is never a debit without its grant or a grant without
  its debit. A retry with the same key then produces exactly one effect.
- **Isolation level:** InnoDB default **REPEATABLE READ**. The concurrency-critical
  operations do not rely on the snapshot, though: the purchase debit is a single
  **conditional UPDATE**

  ```sql
  UPDATE wallets SET balance = balance - :price
  WHERE player_id = :p AND balance >= :price
  ```

  which takes an exclusive row lock and is evaluated atomically. Racing purchases
  serialize on the wallet row; `RowsAffected = 0` means "couldn't afford it" →
  clean `409`, no negative balance, no lost update. Credits use
  `INSERT … ON DUPLICATE KEY UPDATE balance = balance + :amount`, also a locked
  atomic read-modify-write. A `CHECK (balance >= 0)` constraint is defence-in-depth.

## 5. Data model

| Table | Purpose | Key guarantee |
|---|---|---|
| `wallets` | authoritative balance | `CHECK (balance >= 0)` |
| `inventory` | one row per granted item | ties grant to its idempotency key |
| `claimed_rewards` | claim-once + stored response | `PK (reward_id, player_id)` |
| `ledger_entries` | append-only audit trail | `SUM(delta) == balance` invariant |
| `idempotency_keys` | dedup + stored first response | `PK (id_key)`, body fingerprint |

The **ledger** records every balance change with the resulting `balance_after`.
It is what makes a double-grant *detectable and correctable* after the fact (see
RESILIENCE.md), and the crash test asserts `SUM(delta) == balance` directly.

## 6. API contract details

- **Currency unit:** integer **coins**, no fractional values.
- **Status codes:** `200` success (and idempotent replay, with header
  `Idempotent-Replay: true`); `400 invalid_request` (malformed/oversized/negative/
  overflow input, missing key); `409 insufficient_funds`; `422 idempotency_key_reuse`;
  `500 internal_error`; `503` when the DB is unreachable (`/healthz`).
- **Error body:** `{"error":"<code>","message":"<text>", ...context}` — e.g.
  insufficient funds includes `balance` and `price`.
- **Unknown player on GET:** returns `200` with `balance:0` and empty lists
  (wallets are created lazily), not `404`.

## 7. Limits (deliberate)

- Request body ≤ **16 KiB**; over-limit → `400`.
- `amount`/`price` ∈ **[1, 1_000_000_000_000]**; non-integer, negative, zero, or
  overflowing values → `400`. The cap keeps balances far below int64/BIGINT limits.
- `playerId` ≤ 64 chars, `itemId`/`rewardId` ≤ 128 chars, `Idempotency-Key` ≤ 255;
  identifiers restricted to `[A-Za-z0-9_.:-]`.
- A reward grants a fixed configurable bonus (`ECONOMY_REWARD_AMOUNT`, default 100
  coins). The reward catalog is intentionally trivial — the focus is claim-once.
- Single-node MySQL. Horizontal scale and the cross-service inventory case are
  discussed in RESILIENCE.md.
