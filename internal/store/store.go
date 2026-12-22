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

	"grad/internal/framework"
	"grad/internal/protocol"

	_ "modernc.org/sqlite"
)

const walletSchema = `
CREATE TABLE IF NOT EXISTS account_salts (domain TEXT NOT NULL, account TEXT NOT NULL, salt BLOB NOT NULL, PRIMARY KEY(domain, account));
CREATE TABLE IF NOT EXISTS wallet_materials (id TEXT PRIMARY KEY, material BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS wallet_grants_by_task ON wallet_materials(json_extract(CAST(material AS TEXT), '$.claims.taskId'), id) WHERE id GLOB 'grant/*';
`

const gatewaySchema = `
CREATE TABLE IF NOT EXISTS access_receipts (actor TEXT, task TEXT, action TEXT, idem TEXT, request_hash TEXT NOT NULL, receipt BLOB, facts BLOB NOT NULL, PRIMARY KEY(actor,task,action,idem));
CREATE TABLE IF NOT EXISTS challenges (id TEXT PRIMARY KEY, challenge BLOB NOT NULL, expires INTEGER NOT NULL, consumed INTEGER);
CREATE INDEX IF NOT EXISTS challenges_by_expiry ON challenges(expires);
CREATE INDEX IF NOT EXISTS pending_by_actor ON challenges(json_extract(CAST(challenge AS TEXT), '$.actor')) WHERE consumed IS NULL;
CREATE TABLE IF NOT EXISTS risk_contexts (task_id TEXT PRIMARY KEY, risk TEXT NOT NULL CHECK(risk <> ''));
CREATE TABLE IF NOT EXISTS decisions (id TEXT PRIMARY KEY, actor TEXT NOT NULL, created INTEGER NOT NULL, decision BLOB NOT NULL);
`

type DB struct {
	conn *sql.DB
}

// Open initializes a C-domain database with wallet and gateway tables.
func Open(path string) (*DB, error) {
	return open(path, walletSchema+gatewaySchema)
}

// OpenWallet initializes only the wallet tables for a T, A or B domain.
func OpenWallet(path string) (*DB, error) {
	return open(path, walletSchema)
}

func open(path, schema string) (*DB, error) {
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
	return &DB{conn: conn}, nil
}

// WithTx owns one SQLite connection and its immediate write transaction through commit.
func (d *DB) WithTx(ctx context.Context, run func(*sql.Tx) error) error {
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := run(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// QueryContext runs a single read statement without reserving the SQLite write lock.
func (d *DB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return d.conn.QueryContext(ctx, query, args...)
}

func (d *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return d.conn.QueryRowContext(ctx, query, args...)
}

// AccountCommitment creates the private opening once, including on concurrent retries.
func (d *DB) AccountCommitment(ctx context.Context, domain, account string) (string, error) {
	var commitment string
	err := d.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO account_salts VALUES(?,?,?) ON CONFLICT(domain,account) DO NOTHING", domain, account, []byte(protocol.GenerateNonce())); err != nil {
			return err
		}
		var err error
		commitment, err = openedCommitment(ctx, tx, domain, account)
		return err
	})
	return commitment, err
}

func openedCommitment(ctx context.Context, q querier, domain, account string) (string, error) {
	var salt []byte
	if err := q.QueryRowContext(ctx, "SELECT salt FROM account_salts WHERE domain=? AND account=?", domain, account).Scan(&salt); err != nil {
		return "", missing(err, protocol.PathInvalid, account)
	}
	return protocol.AccountCommitment(domain, account, salt)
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

func (d *DB) PutChallenge(ctx context.Context, challenge protocol.Challenge) error {
	raw, err := protocol.MarshalCanonical(challenge)
	if err != nil {
		return err
	}
	return d.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM challenges WHERE expires<=?", challenge.NotBefore); err != nil {
			return err
		}
		// Replay markers live until expiry without reserving an outstanding slot.
		var outstanding, personal int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*),
            (SELECT COUNT(*) FROM challenges WHERE consumed IS NULL AND json_extract(CAST(challenge AS TEXT), '$.actor')=?)
            FROM challenges WHERE consumed IS NULL`, challenge.Actor).Scan(&outstanding, &personal); err != nil {
			return err
		}
		if outstanding >= 1024 || personal >= 64 {
			return protocol.Reject(protocol.StateConflict, "challenges")
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO challenges(id,challenge,expires) VALUES(?,?,?)", challenge.ID, raw, challenge.Expires)
		return err
	})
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
	if !protocol.ValidRecordID(task) || !protocol.ValidRecordID(risk) {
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
		return "", nil
	}
	return risk, err
}

// Risk returns an empty string if the task has no explicit risk.
func (d *DB) Risk(ctx context.Context, task string) (string, error) {
	return riskOf(ctx, d.conn, task)
}

type writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func putDecision(ctx context.Context, w writer, decision framework.Decision) error {
	raw, err := protocol.MarshalCanonical(decision)
	if err != nil {
		return err
	}
	_, err = w.ExecContext(ctx, `INSERT INTO decisions VALUES(?,?,?,?)`, decision.ID, decision.Actor, decision.CreatedAt, raw)
	return err
}

func (d *DB) RecordDecision(ctx context.Context, decision framework.Decision) error {
	return putDecision(ctx, d.conn, decision)
}

// DecisionByID returns the original record, without display redaction or truncation.
func (d *DB) DecisionByID(ctx context.Context, id string) (framework.Decision, error) {
	if !protocol.ValidRecordID(id) {
		return framework.Decision{}, protocol.Reject(protocol.InvalidSchema, id)
	}
	var raw []byte
	if err := d.conn.QueryRowContext(ctx, "SELECT decision FROM decisions WHERE id=?", id).Scan(&raw); err != nil {
		return framework.Decision{}, err
	}
	var decision framework.Decision
	if protocol.Decode(raw, &decision) != nil || decision.ID != id {
		return framework.Decision{}, protocol.Reject(protocol.StateUnavailable, id)
	}
	return decision, nil
}

// TaskDecisions filters before applying the UI budget so other tasks cannot displace this one.
func (d *DB) TaskDecisions(ctx context.Context, task string) ([]framework.Decision, error) {
	if !protocol.ValidRecordID(task) {
		return nil, protocol.Reject(protocol.InvalidSchema, task)
	}
	rows, err := d.conn.QueryContext(ctx, `SELECT decision FROM decisions
        WHERE json_extract(CAST(decision AS TEXT),'$.taskId')=? ORDER BY rowid DESC LIMIT 200`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// Leave room for the response envelope and other task evidence.
	const auditBytes = protocol.MaxJSONBytes / 2
	decisions := []framework.Decision{}
	bytes := 2
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var decision framework.Decision
		if err := protocol.Decode(raw, &decision); err != nil {
			return nil, err
		}
		// Older denials could contain the unverified challenge actor.
		if !decision.Allow && decision.RequestHash == "" {
			decision.Actor = ""
		}
		decision.BoundAuditFields()
		wire, err := json.Marshal(decision)
		if err != nil {
			return nil, err
		}
		if len(wire)+3 > auditBytes {
			// Preserve the decision and its provenance when older optional facts exceed a page.
			decision.Business, decision.VerifiedDisclosures = nil, nil
			wire, err = json.Marshal(decision)
			if err != nil {
				return nil, err
			}
		}
		bytes += len(wire) + 1
		if bytes > auditBytes {
			break
		}
		decisions = append(decisions, decision)
	}
	return decisions, rows.Err()
}

func missing(err error, code, id string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Reject(code, id)
	}
	return err
}

func (d *DB) GrantKeys(ctx context.Context, task string) ([]string, error) {
	if !protocol.ValidRecordID(task) {
		return nil, protocol.Reject(protocol.InvalidSchema, task)
	}
	rows, err := d.conn.QueryContext(ctx, `SELECT id FROM wallet_materials WHERE id GLOB 'grant/*'
 AND json_extract(CAST(material AS TEXT), '$.claims.taskId')=? ORDER BY id`, task)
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
