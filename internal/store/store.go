// Package store persists domain-local wallet and gateway state in embedded SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"grad/internal/protocol"
	"grad/internal/service"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS wallet_materials (id TEXT PRIMARY KEY, material BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS mcp_tokens (hash TEXT PRIMARY KEY, domain TEXT NOT NULL, actor TEXT NOT NULL, did TEXT NOT NULL, role TEXT NOT NULL, expires INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS tasks_local (id TEXT PRIMARY KEY, task BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS challenges (id TEXT PRIMARY KEY, challenge BLOB NOT NULL, expires INTEGER NOT NULL, consumed INTEGER);
CREATE TABLE IF NOT EXISTS quotes (id TEXT PRIMARY KEY, actor TEXT NOT NULL, task_id TEXT NOT NULL, product TEXT NOT NULL, quantity INTEGER NOT NULL, total INTEGER NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS orders (
  id TEXT PRIMARY KEY, actor TEXT NOT NULL, task_id TEXT NOT NULL, action TEXT NOT NULL,
  idem TEXT NOT NULL, request_hash TEXT NOT NULL, quote TEXT NOT NULL REFERENCES quotes(id),
  total INTEGER NOT NULL, created INTEGER NOT NULL, UNIQUE(actor, task_id, action, idem)
);
CREATE TABLE IF NOT EXISTS risk_contexts (task_id TEXT PRIMARY KEY, risk TEXT NOT NULL CHECK(risk IN ('NORMAL', 'ELEVATED', 'BLOCKED')));
CREATE TABLE IF NOT EXISTS decisions (id TEXT PRIMARY KEY, actor TEXT NOT NULL, created INTEGER NOT NULL, decision BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS decisions_by_actor ON decisions(actor, created DESC);
CREATE TABLE IF NOT EXISTS baseline_registry (key TEXT PRIMARY KEY, record BLOB NOT NULL);
`

type DB struct {
	conn *sql.DB
	now  func() time.Time
}

func Open(path string) (*DB, error) {
	dsn := ":memory:"
	if path != ":memory:" {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}
		dsn = (&url.URL{Scheme: "file", Path: absolute}).String()
	}
	dsn += "?_pragma=busy_timeout%3d5000&_pragma=foreign_keys%3dON&_pragma=journal_mode%3dWAL&_txlock=immediate"
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		conn.SetMaxOpenConns(1)
	}
	if _, err := conn.Exec(schema); err != nil {
		conn.Close()
		return nil, err
	}
	return &DB{conn: conn, now: time.Now}, nil
}

func (d *DB) Close() error { return d.conn.Close() }

func (d *DB) PutMaterial(ctx context.Context, id string, material json.RawMessage) error {
	_, err := d.conn.ExecContext(ctx, `INSERT INTO wallet_materials VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET material=excluded.material`, id, []byte(material))
	return err
}

func (d *DB) Material(ctx context.Context, id string) (json.RawMessage, error) {
	var raw []byte
	err := d.conn.QueryRowContext(ctx, `SELECT material FROM wallet_materials WHERE id=?`, id).Scan(&raw)
	return raw, missing(err, protocol.PathInvalid, id)
}

func (d *DB) PutTask(ctx context.Context, task protocol.Task) error {
	raw, err := protocol.MarshalCanonical(task)
	if err != nil {
		return err
	}
	_, err = d.conn.ExecContext(ctx, `INSERT INTO tasks_local VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET task=excluded.task`, task.ID, raw)
	return err
}

func (d *DB) Tasks(ctx context.Context) ([]protocol.Task, error) {
	return listJSON[protocol.Task](ctx, d.conn, `SELECT task FROM tasks_local ORDER BY id`)
}

func (d *DB) PutToken(ctx context.Context, token string, scope service.TokenScope, expires int64) error {
	if protocol.ValidateNonce(token) != nil || scope.Actor == "" || scope.Role == "" || scope.Domain == "" {
		return protocol.Reject(protocol.InvalidSchema, "")
	}
	_, err := d.conn.ExecContext(ctx, `INSERT INTO mcp_tokens(hash,domain,actor,did,role,expires) VALUES(?,?,?,?,?,?)
		ON CONFLICT(hash) DO NOTHING`, protocol.DigestBytes([]byte(token)), scope.Domain, scope.Actor, scope.DID, scope.Role, expires)
	return err
}

func (d *DB) Token(ctx context.Context, token string, now int64) (service.TokenScope, error) {
	var scope service.TokenScope
	err := d.conn.QueryRowContext(ctx, `SELECT domain,actor,did,role FROM mcp_tokens WHERE hash=? AND revoked=0 AND expires>?`,
		protocol.DigestBytes([]byte(token)), now).Scan(&scope.Domain, &scope.Actor, &scope.DID, &scope.Role)
	return scope, missing(err, protocol.Unauthorized, "")
}

func (d *DB) PutChallenge(ctx context.Context, challenge protocol.Challenge) error {
	raw, err := protocol.MarshalCanonical(challenge)
	if err != nil {
		return err
	}
	_, err = d.conn.ExecContext(ctx, `INSERT INTO challenges(id,challenge,expires) VALUES(?,?,?)`, challenge.ID, raw, challenge.Expires)
	return err
}

func (d *DB) Challenge(ctx context.Context, id string) (protocol.Challenge, error) {
	var raw []byte
	var used sql.NullInt64
	err := d.conn.QueryRowContext(ctx, `SELECT challenge,consumed FROM challenges WHERE id=?`, id).Scan(&raw, &used)
	var challenge protocol.Challenge
	if err != nil {
		return challenge, missing(err, protocol.Unauthorized, id)
	}
	if used.Valid {
		return challenge, protocol.Reject(protocol.ChallengeReplay, id)
	}
	err = protocol.Decode(raw, &challenge)
	return challenge, err
}

func (d *DB) SetRisk(ctx context.Context, task, risk string) error {
	if task == "" || (risk != service.Normal && risk != service.Elevated && risk != service.Blocked) {
		return protocol.Reject(protocol.InvalidSchema, task)
	}
	_, err := d.conn.ExecContext(ctx, `INSERT INTO risk_contexts VALUES(?,?) ON CONFLICT(task_id) DO UPDATE SET risk=excluded.risk`, task, risk)
	return err
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func riskOf(ctx context.Context, q querier, task string) (string, error) {
	var risk string
	err := q.QueryRowContext(ctx, `SELECT risk FROM risk_contexts WHERE task_id=?`, task).Scan(&risk)
	if errors.Is(err, sql.ErrNoRows) {
		return service.Normal, nil
	}
	return risk, err
}

func (d *DB) Risk(ctx context.Context, task string) (string, error) {
	return riskOf(ctx, d.conn, task)
}

type writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func putDecision(ctx context.Context, w writer, decision service.Decision) error {
	raw, err := protocol.MarshalCanonical(decision)
	if err != nil {
		return err
	}
	_, err = w.ExecContext(ctx, `INSERT INTO decisions VALUES(?,?,?,?)`, decision.ID, decision.Actor, decision.CreatedAt, raw)
	return err
}

func (d *DB) RecordDecision(ctx context.Context, decision service.Decision) error {
	return putDecision(ctx, d.conn, decision)
}

func (d *DB) Decisions(ctx context.Context, actor string) ([]service.Decision, error) {
	return listJSON[service.Decision](ctx, d.conn,
		`SELECT decision FROM decisions WHERE actor=? OR ?='' ORDER BY created DESC,rowid DESC LIMIT 200`, actor, actor)
}

func (d *DB) Orders(ctx context.Context, actor string) ([]service.Order, error) {
	rows, err := d.conn.QueryContext(ctx, `SELECT id,actor,task_id,quote,total,created FROM orders
		WHERE actor=? OR ?='' ORDER BY created DESC,rowid DESC LIMIT 200`, actor, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	orders := make([]service.Order, 0)
	for rows.Next() {
		var order service.Order
		if err := rows.Scan(&order.ID, &order.Actor, &order.TaskID, &order.QuoteID, &order.Total, &order.CreatedAt); err != nil {
			return nil, err
		}
		orders = append(orders, order)
	}
	return orders, rows.Err()
}

func listJSON[T any](ctx context.Context, db *sql.DB, query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make([]T, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var value T
		if err := protocol.Decode(raw, &value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func missing(err error, code, id string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Reject(code, id)
	}
	return err
}

// SeedBaseline replaces the centralized registration snapshot atomically.
func (d *DB) SeedBaseline(ctx context.Context, records map[string][]byte) error {
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM baseline_registry"); err != nil {
		return err
	}
	for key, raw := range records {
		if _, err := tx.ExecContext(ctx, "INSERT INTO baseline_registry VALUES(?,?)", key, raw); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) BaselineSnapshot(ctx context.Context, leaf string, now int64) (protocol.VerifiedChainSnapshot, error) {
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return protocol.VerifiedChainSnapshot{}, err
	}
	defer tx.Rollback()
	snapshot, err := protocol.ReadChainSnapshot(func(key string) ([]byte, error) {
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT record FROM baseline_registry WHERE key=?`, key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return raw, err
	}, leaf, now)
	if err != nil {
		return snapshot, err
	}
	return snapshot, tx.Commit()
}

func (d *DB) MaterialKeys(ctx context.Context, prefix string) ([]string, error) {
	rows, err := d.conn.QueryContext(ctx, "SELECT id FROM wallet_materials WHERE substr(id,1,length(?))=? ORDER BY id", prefix, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := make([]string, 0)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}
