# Cover letter

Hi, and thanks for the time to review this.

## What I built

`coinkeep` is a small wallet/economy service in **Go + MySQL (InnoDB)** covering the
full slice: earn currency, spend it in a shop, and claim a one-time reward. I
optimised for the two things the brief ranks highest — **exactly-once correctness
under retries** and **durability across a hard `kill -9`** — and treated everything
else as secondary.

The core of it is one decision: every mutation claims its idempotency key **in the
same transaction as the effect** (the ledger write, the debit/grant, and the dedup
record all commit or roll back together). That single property is what makes a
duplicate request a no-op replay, a crash mid-purchase all-or-nothing, and a
post-crash retry exactly-once. The concurrency guard for spending is a conditional
`UPDATE … WHERE balance >= price`, so racing purchases can never double-spend or go
negative. There's an append-only ledger with the invariant `SUM(delta) == balance`,
which the crash test asserts directly. I also added a small bonus on top — a CORS
layer and a separate Vite UI — but kept those strictly out of the money paths.

## What I learned

Honestly, most of the building blocks here — Go services, InnoDB transactions, row
locking, idempotency keys — are things I already work with, so a lot of this was
reinforcing what I know rather than learning it fresh. What the exercise *did*
sharpen for me:

- Framing idempotency as "claim the key inside the same transaction as the effect"
  is cleaner than the pending/committed state-machine I'd reached for before — it
  makes the crash-safety argument almost trivial, because there's no orphaned state
  to reconcile.
- Designing a crash test that actually *proves* exactly-once (unique keys + replay
  every key after a mid-flight `kill -9`, then assert `balance == count`) forced me
  to be precise about what "no loss, no duplication" really means operationally,
  not just in prose.
- Thinking through the split inventory-service case (RESILIENCE.md) reminded me how
  much the outbox pattern buys you simply by making the *intent* durable before the
  remote call.

## What I think the test is about

I don't think it's about features. It's about whether I can make a hard guarantee —
"never lose or duplicate money" — and then *defend why* it holds under crashes,
retries, and concurrency, down to the isolation level and the fsync. The
under-specified choices (datastore, key retention, isolation, error codes) read as a
deliberate filter: it rewards making a clear, justified decision over hedging. And
the emphasis on git history and AI disclosure tells me integrity is being tested as
much as skill — a doc that claims behaviour the code doesn't have would be worse
than a missing feature.

## What I think the role + level requires

For a senior backend role, I read the responsibility as **owning correctness of
systems where being wrong costs real money or trust** — choosing durable primitives
deliberately, reasoning explicitly about partial-failure windows and recovery, and
building the audit trails and reconciliation paths that let you *detect and correct*
a bug in production without downtime. Just as much, it's about being accountable and
legible: writing code and docs a teammate can trust, being honest about trade-offs
and limits, and being able to explain every decision rather than hand-wave it.

I'd be glad to walk through any part of this live.
