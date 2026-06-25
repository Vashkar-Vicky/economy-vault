# RESILIENCE

## Scenario

The item grant moves to a separate **inventory service**, reached over an API that
can time out, fail, or process a request twice, and that **cannot share a
transaction** with the currency store. A purchase is now: debit coins here, grant
the item there. We must keep the purchase exactly-once end-to-end.

## The partial-failure window

The danger is between the two systems:

1. We debit coins, then call inventory — the call times out. Did the item get
   granted or not? **Money gone, item maybe missing.**
2. We grant the item first, then fail to debit — **free item.**
3. The inventory call succeeds but our acknowledgement is lost and we retry — the
   inventory service processes it **twice** (double-grant).

A distributed transaction (2PC) would technically close this, but it couples
availability (a stalled inventory service blocks money) and most HTTP services
don't speak XA. So I would not use 2PC.

## Approach: transactional outbox + idempotent consumer (a saga)

Keep the money transaction local and atomic, and make the cross-service grant a
**reliable, retried, idempotent** step driven off an outbox.

**1. Debit + outbox in one local transaction (atomic, as today).**

```
BEGIN
  UPDATE wallets SET balance = balance - :price WHERE … AND balance >= :price
  INSERT INTO ledger_entries (…)
  INSERT INTO outbox (purchase_id, player_id, item_id, status='PENDING')
  UPDATE idempotency_keys SET …
COMMIT
```

The debit and the *intent* to grant commit together. If we crash here, recovery
leaves either both or neither. The HTTP response can be `202 Accepted` (grant
pending) or we can wait briefly for step 2.

**2. A relay/worker delivers the outbox to the inventory service**, retrying with
backoff until it gets a definitive success. Each grant carries a **stable
idempotency key** = `purchase_id`. The inventory service must dedupe on it
(`UNIQUE(grant_key)`), so retries — including its own double-processing — collapse
to one grant. On success the worker marks the outbox row `DONE`.

This makes each hop idempotent and the whole flow **eventually exactly-once**:
- Lost ack / timeout → worker retries with the same `purchase_id` → inventory
  dedupes → one grant.
- We crash after COMMIT but before delivery → outbox row is durable → worker
  delivers on restart.

**3. Compensation for unrecoverable failures.** If a grant is permanently
rejected (item no longer exists, validation fails), the saga compensates: a local
transaction **refunds** the coins (a positive ledger entry referencing the
purchase) and marks the outbox row `FAILED`. The refund is itself keyed by
`purchase_id` so it, too, applies once. Net effect: either the player has the item,
or has their coins back — never a silent loss.

Why outbox over calling inventory inside the request and "just retrying": the
outbox makes the intent **durable before** we attempt the remote call, so a crash
in the partial-failure window can't lose the obligation. The remote call is never
in the same transaction as the debit, which is the constraint.

## Sub-question: a bug double-granted currency last week

**Detect (without downtime).** The `ledger_entries` table is the audit trail and
the invariant is `wallets.balance == SUM(ledger.delta)` per player. A double-grant
shows up as either duplicate ledger rows for one logical event or a balance that
exceeds the legitimate ledger sum. Run, online and read-only:

```sql
-- balances that disagree with their own ledger
SELECT w.player_id, w.balance, COALESCE(SUM(l.delta),0) AS ledger_sum
FROM wallets w LEFT JOIN ledger_entries l USING (player_id)
GROUP BY w.player_id, w.balance
HAVING w.balance <> ledger_sum;

-- two ledger rows for the same logical event (same idempotency key / ref)
SELECT idem_key, COUNT(*) FROM ledger_entries
GROUP BY idem_key HAVING COUNT(*) > 1;
```

**Correct (without downtime).** For each over-credited player, compute the excess
from the ledger and post a **single compensating ledger entry** (negative delta,
`kind='correction'`, referencing the incident) inside the same kind of atomic
transaction used everywhere else. Because corrections are themselves keyed and
idempotent, the repair job is safe to re-run and clamps the balance to the
ledger-true value. No downtime: it's just more authoritative writes.

**What would have caught it sooner.** Two things:
1. The **per-event idempotency key on every ledger entry** (already present) plus a
   `UNIQUE` index on `(idem_key, kind)` would have made the duplicate grant
   *impossible to commit* in the first place — the second insert would fail.
2. A **continuous reconciliation check** (the `balance <> ledger_sum` query above)
   run on a schedule with an alert turns a silent drift into a page within minutes,
   instead of a player noticing free coins a week later.
