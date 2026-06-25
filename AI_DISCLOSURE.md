# AI_DISCLOSURE

This declaration is honest and intended to match what the code and git history show.

## Tools used

- **Claude (Anthropic), via the Claude Code CLI** — used as a pair-programming
  assistant throughout this assessment.

## Where, and how much

AI assistance was **substantial** and spans the whole repository:

- **Decisions (human-led):** I chose the stack (Go + MySQL/InnoDB) based on my own
  experience, chose the `Idempotency-Key` header approach, and chose the
  single-transaction dedup strategy. The AI laid out the trade-offs; the calls were
  mine.
- **Implementation (AI-assisted, human-reviewed):** the Go service
  (`internal/store`, `internal/api`, `cmd/server`), the SQL schema, the Dockerfile
  and compose file were drafted with the AI and then reviewed, run, and adjusted by
  me.
- **Tests (AI-assisted):** the unit tests, the concurrent/duplicate integration
  suite, and the `kill -9` crash/durability script were written with the AI. I ran
  them against the live stack and confirmed they pass and actually assert the
  properties claimed.
- **Documentation (AI-assisted):** `README.md`, `DESIGN.md`, and `RESILIENCE.md`
  were drafted with the AI and edited by me for accuracy. Every behavior described
  in the docs is implemented in the code and exercised by a test.
- **Bonus web console (AI-assisted):** the configurable CORS layer in this service
  and the companion frontend (separate repo `economy-vault-ui`, Vite + vanilla JS)
  were built with the AI. These are extras and not part of the graded correctness
  core; the money paths were untouched by this work.

## What I verified myself

- Brought the stack up and exercised the full contract by hand (`curl`).
- Ran the unit, integration, and crash tests and confirmed the assertions pass,
  including the hard `kill -9` of both the app and MySQL and the
  `SUM(ledger.delta) == balance` invariant.
- Read through the idempotency and transaction logic to confirm I understand *why*
  it is exactly-once and crash-safe, not just that the tests are green.

## Integrity note

I can explain and defend every design decision and line of behavior in this repo.
If anything here reads as something I couldn't account for in an interview, treat
this disclosure — not the polish — as the source of truth about how it was built.
