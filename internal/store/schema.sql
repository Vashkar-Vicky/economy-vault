-- Schema for the durable game-economy service.
--
-- Design choices (see DESIGN.md for the full rationale):
--   * All money is an integer number of "coins" (BIGINT). No floats, ever.
--   * InnoDB engine on every table => ACID + row-level locking + crash recovery.
--   * The ledger is the source of truth for *why* a balance changed (audit trail);
--     `wallets.balance` is a maintained running total, kept in lock-step with the
--     ledger inside the same transaction. Invariant: SUM(ledger.delta) == balance.
--   * Idempotency is enforced by a UNIQUE key plus a stored first-response.

CREATE TABLE IF NOT EXISTS wallets (
    player_id   VARCHAR(64)  NOT NULL,
    balance     BIGINT       NOT NULL DEFAULT 0,
    created_at  TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at  TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    PRIMARY KEY (player_id),
    -- Defence in depth: the DB itself refuses a negative balance even if app logic slips.
    CONSTRAINT chk_balance_nonneg CHECK (balance >= 0)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Each grant of an item is its own row, so buying the same item twice (with two
-- distinct idempotency keys) yields two inventory rows, which is the correct
-- real-world semantics. `idem_key` ties a grant back to the request that caused it.
CREATE TABLE IF NOT EXISTS inventory (
    id          BIGINT       NOT NULL AUTO_INCREMENT,
    player_id   VARCHAR(64)  NOT NULL,
    item_id     VARCHAR(128) NOT NULL,
    idem_key    VARCHAR(255) NOT NULL,
    acquired_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (id),
    KEY idx_inventory_player (player_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Claim-once is enforced structurally: (reward_id, player_id) is the PRIMARY KEY,
-- so a second claim by the same player simply violates the PK and is deduplicated.
-- We also store the first response so a retried claim REPLAYS it byte-for-byte
-- (same guarantee the idempotency_keys table gives credit/purchase). This means
-- claim is exactly-once even WITHOUT a client Idempotency-Key header.
CREATE TABLE IF NOT EXISTS claimed_rewards (
    reward_id       VARCHAR(128) NOT NULL,
    player_id       VARCHAR(64)  NOT NULL,
    idem_key        VARCHAR(255) NOT NULL,
    response_status INT          NOT NULL,
    response_body   MEDIUMTEXT   NOT NULL,
    claimed_at      TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (reward_id, player_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- Append-only audit trail. Every balance change writes exactly one row here in the
-- SAME transaction that mutates the wallet. This is what lets us *detect* and later
-- *correct* a double-grant bug (see RESILIENCE.md).
CREATE TABLE IF NOT EXISTS ledger_entries (
    id            BIGINT       NOT NULL AUTO_INCREMENT,
    player_id     VARCHAR(64)  NOT NULL,
    delta         BIGINT       NOT NULL,        -- positive = credit, negative = debit
    balance_after BIGINT       NOT NULL,
    kind          VARCHAR(32)  NOT NULL,        -- 'credit' | 'purchase' | 'reward'
    reason        VARCHAR(255) NOT NULL,
    idem_key      VARCHAR(255) NOT NULL,
    created_at    TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (id),
    KEY idx_ledger_player (player_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- The deduplication record. One row per accepted mutating request.
--   * `id_key` is the client-supplied Idempotency-Key (globally unique here).
--   * `request_fingerprint` lets us detect a key being REUSED with a different body
--     (a client bug) and reject it rather than silently returning the wrong response.
--   * `response_status` / `response_body` store the first response so retries replay
--     it byte-for-byte. This row is written in the SAME transaction as the effect, so
--     a crash mid-operation rolls back BOTH together — never a half-applied effect.
CREATE TABLE IF NOT EXISTS idempotency_keys (
    id_key              VARCHAR(255) NOT NULL,
    endpoint            VARCHAR(64)  NOT NULL,
    request_fingerprint CHAR(64)     NOT NULL,
    response_status     INT          NOT NULL,
    response_body       MEDIUMTEXT   NOT NULL,
    created_at          TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (id_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
