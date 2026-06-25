// Package store is the durable, authoritative core of the economy service.
// Every money mutation runs in a single MySQL/InnoDB transaction so the effect,
// the audit ledger entry, and the dedup record commit or roll back together.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
)

//go:embed schema.sql
var schemaSQL string

// MySQL error number for a duplicate key / unique violation.
const mysqlErrDupEntry = 1062

type Store struct {
	db           *sql.DB
	dsn          string
	rewardAmount int64 // coins granted by a successful reward claim
}

// Open dials the database, tunes the pool, and waits (with backoff) for MySQL to
// accept connections, since the app boots alongside the DB in compose.
func Open(ctx context.Context, dsn string, rewardAmount int64) (*Store, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(25)
	db.SetConnMaxLifetime(5 * time.Minute)

	deadline := time.Now().Add(60 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = db.PingContext(pingCtx)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("db not reachable within deadline: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}

	return &Store{db: db, dsn: dsn, rewardAmount: rewardAmount}, nil
}

// Migrate applies schema.sql. CREATE TABLE IF NOT EXISTS is idempotent, so this
// is safe on every boot. A multi-statement connection lets the whole file run at once.
func (s *Store) Migrate(ctx context.Context) error {
	cfg, err := mysql.ParseDSN(s.dsn)
	if err != nil {
		return fmt.Errorf("parse dsn: %w", err)
	}
	cfg.MultiStatements = true
	mdb, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return fmt.Errorf("open migrate conn: %w", err)
	}
	defer mdb.Close()

	if _, err := mdb.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	return nil
}

func (s *Store) Close() error                   { return s.db.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// BizError is a well-defined client-facing rejection carrying the HTTP status and
// a stable machine code, so the API renders consistent errors without leaking internals.
type BizError struct {
	HTTPStatus int
	Code       string
	Message    string
	Fields     map[string]any
}

func (e *BizError) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

func newBiz(status int, code, msg string, fields map[string]any) *BizError {
	return &BizError{HTTPStatus: status, Code: code, Message: msg, Fields: fields}
}

func isDuplicateKey(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == mysqlErrDupEntry
}
