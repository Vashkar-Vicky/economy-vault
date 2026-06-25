# coinkeep — durable game-economy service

A small wallet/economy service that sits behind a game: a player earns currency,
spends it in a shop, and claims one-time rewards. It is built so it **never loses
or duplicates** a player's money or items — even under retries, concurrency, and a
hard `kill -9`.

- **Language/runtime:** Go (chi router + `database/sql`, minimal deps)
- **Datastore:** MySQL 8 / InnoDB (ACID, row locking, crash recovery)
- **Exactly-once:** client-supplied `Idempotency-Key`, deduplicated in the same
  transaction as the effect (see [DESIGN.md](DESIGN.md))

## Quick start

```bash
docker compose up -d --build      # starts MySQL 8 (host :3307) and the app (host :8088)
curl -s localhost:8088/healthz    # {"status":"ok"}
```

The app waits for MySQL, creates its schema on boot, and is ready when `/healthz`
returns 200. MySQL data lives on a named volume, so it survives restarts/crashes.

## API contract

All money is an integer number of **coins** (no decimals). Mutating requests
(`credit`, `purchase`) require an `Idempotency-Key` header; sending the same key
again replays the first response and applies the effect **once**.

| Method & path | Body | Success | Notable errors |
|---|---|---|---|
| `POST /v1/wallets/{playerId}/credit` | `{"amount": int>0, "reason": str}` | `200` `{playerId,balance,reason}` | `400` invalid input / missing key, `422` key reuse |
| `POST /v1/wallets/{playerId}/purchase` | `{"itemId": str, "price": int>0}` | `200` `{playerId,itemId,price,balance}` | `409` `insufficient_funds`, `400`, `422` |
| `POST /v1/rewards/{rewardId}/claim` | `{"playerId": str}` | `200` `{playerId,rewardId,granted,balance,alreadyClaimed}` | `400` |
| `GET /v1/wallets/{playerId}` | — | `200` `{balance,inventory,claimedRewards}` | — |

Replayed (deduplicated) responses also carry the header `Idempotent-Replay: true`.
Error bodies are `{"error":"<code>","message":"<text>", ...context}`.
Full contract rationale, status codes, and limits are in [DESIGN.md](DESIGN.md).

## Exercise it

```bash
B=http://localhost:8088

# Earn 100 coins (idempotent on the key)
curl -s -H 'Idempotency-Key: k1' -d '{"amount":100,"reason":"battle"}' $B/v1/wallets/p1/credit

# Sending the SAME key again does NOT double-credit — replays the first response
curl -si -H 'Idempotency-Key: k1' -d '{"amount":100,"reason":"battle"}' $B/v1/wallets/p1/credit | grep -i replay

# Buy an item (atomic debit + grant)
curl -s -H 'Idempotency-Key: b1' -d '{"itemId":"sword","price":30}' $B/v1/wallets/p1/purchase

# Overspending is rejected cleanly with no partial effect
curl -s -H 'Idempotency-Key: b2' -d '{"itemId":"castle","price":999999}' $B/v1/wallets/p1/purchase

# Claim a one-time reward (claim-once per player)
curl -s -d '{"playerId":"p1"}' $B/v1/rewards/welcome/claim

# Read authoritative state
curl -s $B/v1/wallets/p1
```

## Tests

```bash
# 1) Unit tests (boundary validation) — no DB needed
go test ./internal/...

# 2) Integration: concurrency + duplicates against the running stack
docker compose up -d --build
BASE_URL=http://localhost:8088 go test -tags=integration ./test/...

# 3) Crash / durability: SIGKILL (kill -9) app + MySQL mid-flight, then prove
#    no money/items were lost or duplicated, and SUM(ledger.delta)==balance
./test/crash_test.sh
```

What the tests assert:

- **Duplicate same-key credit (64x concurrent)** → applied exactly once.
- **Distinct-key purchases racing one affordable balance (40x)** → exactly one
  success, no negative balance, no double-spend.
- **Same-key purchase (32x concurrent)** → one debit, one grant.
- **Concurrent claim (24x)** → granted once per player.
- **Crash test** → committed state survives `kill -9`; a request retried after the
  crash applies once; with unique keys, replaying all keys yields `balance == count`.

## Configuration

The app assembles its MySQL DSN from discrete env vars (so host/user/password/name
are all configurable), or you can supply a full `ECONOMY_DSN` which takes precedence.

| Env var | Default | Meaning |
|---|---|---|
| `ECONOMY_DB_HOST` | `127.0.0.1` (`db` in compose) | MySQL host |
| `ECONOMY_DB_PORT` | `3306` | MySQL port |
| `ECONOMY_DB_USER` | `coin` | MySQL user |
| `ECONOMY_DB_PASSWORD` | `coinpw` | MySQL password |
| `ECONOMY_DB_NAME` | `coinkeep` | database name |
| `ECONOMY_DSN` | — | full DSN; **overrides** the discrete vars above (e.g. a managed DB) |
| `ECONOMY_ADDR` | `:8080` | listen address (falls back to `:$PORT` if set, for PaaS hosts) |
| `ECONOMY_REWARD_AMOUNT` | `100` | coins granted by a reward claim |
| `ECONOMY_CORS_ORIGINS` | `*` | comma-separated allowed browser origins; set to your frontend URL to lock it down |

For `docker compose`, the MySQL container and the app read the same credentials from
`DB_USER` / `DB_PASSWORD` / `DB_NAME` / `MYSQL_ROOT_PASSWORD` (see `.env.example`);
copy it to `.env` to override the dev defaults.

## Web console (bonus)

A separate, optional browser UI lives in its own repo (**economy-vault-ui**, Vite +
vanilla JS). It calls this API cross-origin using `VITE_API_BASE_URL` and renders a
live wallet with credit/purchase/claim actions and a visible idempotency-replay
indicator. To allow it, set `ECONOMY_CORS_ORIGINS` to the UI's origin (or leave the
`*` default for a demo). The UI is an extra — it is **not** part of the graded
correctness core, and the API has **no authentication** (anyone with the link can
mutate wallets), which is acceptable only for a demo.

## Docs

- [DESIGN.md](DESIGN.md) — architecture, datastore choice, dedup strategy &
  retention, atomicity/durability, isolation, contract details, limits.
- [RESILIENCE.md](RESILIENCE.md) — exactly-once across a separate inventory
  service; detecting & correcting a past double-grant bug.
- [AI_DISCLOSURE.md](AI_DISCLOSURE.md) — honest declaration of AI-tool use.
