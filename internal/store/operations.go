package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// WalletView is the read model returned by GET /v1/wallets/{playerId}.
type WalletView struct {
	Balance        int64    `json:"balance"`
	Inventory      []string `json:"inventory"`
	ClaimedRewards []string `json:"claimedRewards"`
}

type creditResp struct {
	PlayerID string `json:"playerId"`
	Balance  int64  `json:"balance"`
	Reason   string `json:"reason"`
}

type purchaseResp struct {
	PlayerID string `json:"playerId"`
	ItemID   string `json:"itemId"`
	Price    int64  `json:"price"`
	Balance  int64  `json:"balance"`
}

type claimResp struct {
	PlayerID       string `json:"playerId"`
	RewardID       string `json:"rewardId"`
	Granted        int64  `json:"granted"`
	Balance        int64  `json:"balance"`
	AlreadyClaimed bool   `json:"alreadyClaimed"`
}

// effectFn applies the business effect inside an open transaction and returns the
// response to persist. Returning a *BizError (or any error) rolls the whole
// transaction back — including the idempotency record — so a rejected request does
// not consume its key and a later retry is re-evaluated against fresh state.
type effectFn func(tx *sql.Tx) (status int, body []byte, err error)

// runIdempotent is the heart of exactly-once. It claims the idempotency key by
// INSERTing it in the same transaction as the effect. A concurrent duplicate
// blocks on the unique index; once the first request commits, the duplicate sees
// a unique violation and replays the stored response instead of re-applying.
func (s *Store) runIdempotent(ctx context.Context, idemKey, endpoint, fingerprint string, effect effectFn) (status int, body []byte, replay bool, err error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, nil, false, err
	}
	done := false
	defer func() {
		if !done {
			_ = tx.Rollback()
		}
	}()

	_, err = tx.ExecContext(ctx,
		`INSERT INTO idempotency_keys (id_key, endpoint, request_fingerprint, response_status, response_body)
		 VALUES (?, ?, ?, 0, '')`,
		idemKey, endpoint, fingerprint)
	if err != nil {
		if isDuplicateKey(err) {
			_ = tx.Rollback()
			done = true
			return s.replayIdempotent(ctx, idemKey, endpoint, fingerprint)
		}
		return 0, nil, false, err
	}

	status, body, err = effect(tx)
	if err != nil {
		return 0, nil, false, err // rolls back the key + any partial effect
	}

	if _, err = tx.ExecContext(ctx,
		`UPDATE idempotency_keys SET response_status = ?, response_body = ? WHERE id_key = ?`,
		status, string(body), idemKey); err != nil {
		return 0, nil, false, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, false, err
	}
	done = true
	return status, body, false, nil
}

func (s *Store) replayIdempotent(ctx context.Context, idemKey, endpoint, fingerprint string) (int, []byte, bool, error) {
	var (
		ep, fp, body string
		st           int
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT endpoint, request_fingerprint, response_status, response_body
		 FROM idempotency_keys WHERE id_key = ?`, idemKey).Scan(&ep, &fp, &st, &body)
	if err != nil {
		return 0, nil, false, err
	}
	if ep != endpoint || fp != fingerprint {
		return 0, nil, false, newBiz(422, "idempotency_key_reuse",
			"Idempotency-Key was reused with a different request", nil)
	}
	return st, []byte(body), true, nil
}

// Credit adds currency. Idempotent on idemKey.
func (s *Store) Credit(ctx context.Context, playerID string, amount int64, reason, idemKey, fingerprint string) (int, []byte, bool, error) {
	return s.runIdempotent(ctx, idemKey, "credit", fingerprint, func(tx *sql.Tx) (int, []byte, error) {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO wallets (player_id, balance) VALUES (?, ?)
			 ON DUPLICATE KEY UPDATE balance = balance + ?`,
			playerID, amount, amount); err != nil {
			return 0, nil, err
		}
		var bal int64
		if err := tx.QueryRowContext(ctx,
			`SELECT balance FROM wallets WHERE player_id = ?`, playerID).Scan(&bal); err != nil {
			return 0, nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO ledger_entries (player_id, delta, balance_after, kind, reason, idem_key)
			 VALUES (?, ?, ?, 'credit', ?, ?)`,
			playerID, amount, bal, reason, idemKey); err != nil {
			return 0, nil, err
		}
		body, _ := json.Marshal(creditResp{PlayerID: playerID, Balance: bal, Reason: reason})
		return 200, body, nil
	})
}

// Purchase atomically debits price and grants itemId. The conditional UPDATE is
// the concurrency guard: only one of N racing purchases can move the balance below
// the threshold, so there is never a double-spend or a negative balance.
func (s *Store) Purchase(ctx context.Context, playerID, itemID string, price int64, idemKey, fingerprint string) (int, []byte, bool, error) {
	return s.runIdempotent(ctx, idemKey, "purchase", fingerprint, func(tx *sql.Tx) (int, []byte, error) {
		res, err := tx.ExecContext(ctx,
			`UPDATE wallets SET balance = balance - ? WHERE player_id = ? AND balance >= ?`,
			price, playerID, price)
		if err != nil {
			return 0, nil, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, nil, err
		}
		if n == 0 {
			var bal int64
			_ = tx.QueryRowContext(ctx, `SELECT balance FROM wallets WHERE player_id = ?`, playerID).Scan(&bal)
			return 0, nil, newBiz(409, "insufficient_funds",
				"wallet balance is too low for this purchase",
				map[string]any{"balance": bal, "price": price})
		}
		var bal int64
		if err := tx.QueryRowContext(ctx,
			`SELECT balance FROM wallets WHERE player_id = ?`, playerID).Scan(&bal); err != nil {
			return 0, nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO inventory (player_id, item_id, idem_key) VALUES (?, ?, ?)`,
			playerID, itemID, idemKey); err != nil {
			return 0, nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO ledger_entries (player_id, delta, balance_after, kind, reason, idem_key)
			 VALUES (?, ?, ?, 'purchase', ?, ?)`,
			playerID, -price, bal, "purchase:"+itemID, idemKey); err != nil {
			return 0, nil, err
		}
		body, _ := json.Marshal(purchaseResp{PlayerID: playerID, ItemID: itemID, Price: price, Balance: bal})
		return 200, body, nil
	})
}

// Claim grants a reward at most once per (rewardId, playerId). Dedup is the
// PRIMARY KEY on claimed_rewards; the stored first response is replayed on retry.
func (s *Store) Claim(ctx context.Context, rewardID, playerID, idemKey string) (int, []byte, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, nil, false, err
	}
	done := false
	defer func() {
		if !done {
			_ = tx.Rollback()
		}
	}()

	_, err = tx.ExecContext(ctx,
		`INSERT INTO claimed_rewards (reward_id, player_id, idem_key, response_status, response_body)
		 VALUES (?, ?, ?, 0, '')`,
		rewardID, playerID, idemKey)
	if err != nil {
		if isDuplicateKey(err) {
			_ = tx.Rollback()
			done = true
			var (
				st   int
				body string
			)
			e := s.db.QueryRowContext(ctx,
				`SELECT response_status, response_body FROM claimed_rewards
				 WHERE reward_id = ? AND player_id = ?`, rewardID, playerID).Scan(&st, &body)
			return st, []byte(body), true, e
		}
		return 0, nil, false, err
	}

	if _, err = tx.ExecContext(ctx,
		`INSERT INTO wallets (player_id, balance) VALUES (?, ?)
		 ON DUPLICATE KEY UPDATE balance = balance + ?`,
		playerID, s.rewardAmount, s.rewardAmount); err != nil {
		return 0, nil, false, err
	}
	var bal int64
	if err = tx.QueryRowContext(ctx,
		`SELECT balance FROM wallets WHERE player_id = ?`, playerID).Scan(&bal); err != nil {
		return 0, nil, false, err
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO ledger_entries (player_id, delta, balance_after, kind, reason, idem_key)
		 VALUES (?, ?, ?, 'reward', ?, ?)`,
		playerID, s.rewardAmount, bal, "reward:"+rewardID, idemKey); err != nil {
		return 0, nil, false, err
	}

	body, _ := json.Marshal(claimResp{
		PlayerID: playerID, RewardID: rewardID,
		Granted: s.rewardAmount, Balance: bal, AlreadyClaimed: false,
	})
	if _, err = tx.ExecContext(ctx,
		`UPDATE claimed_rewards SET response_status = 200, response_body = ?
		 WHERE reward_id = ? AND player_id = ?`, string(body), rewardID, playerID); err != nil {
		return 0, nil, false, err
	}
	if err = tx.Commit(); err != nil {
		return 0, nil, false, err
	}
	done = true
	return 200, body, false, nil
}

// GetWallet returns the authoritative read model. An unknown player reads as an
// empty wallet (balance 0) rather than a 404, since wallets are created lazily.
func (s *Store) GetWallet(ctx context.Context, playerID string) (*WalletView, error) {
	view := &WalletView{Inventory: []string{}, ClaimedRewards: []string{}}

	err := s.db.QueryRowContext(ctx,
		`SELECT balance FROM wallets WHERE player_id = ?`, playerID).Scan(&view.Balance)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	invRows, err := s.db.QueryContext(ctx,
		`SELECT item_id FROM inventory WHERE player_id = ? ORDER BY id`, playerID)
	if err != nil {
		return nil, err
	}
	defer invRows.Close()
	for invRows.Next() {
		var item string
		if err := invRows.Scan(&item); err != nil {
			return nil, err
		}
		view.Inventory = append(view.Inventory, item)
	}
	if err := invRows.Err(); err != nil {
		return nil, err
	}

	rwRows, err := s.db.QueryContext(ctx,
		`SELECT reward_id FROM claimed_rewards WHERE player_id = ? ORDER BY claimed_at, reward_id`, playerID)
	if err != nil {
		return nil, err
	}
	defer rwRows.Close()
	for rwRows.Next() {
		var r string
		if err := rwRows.Scan(&r); err != nil {
			return nil, err
		}
		view.ClaimedRewards = append(view.ClaimedRewards, r)
	}
	return view, rwRows.Err()
}
