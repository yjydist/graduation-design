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
CREATE TABLE IF NOT EXISTS mcp_tokens (hash TEXT PRIMARY KEY, domain TEXT NOT NULL, actor TEXT NOT NULL, did TEXT NOT NULL, role TEXT NOT NULL, expires INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS tasks_local (id TEXT PRIMARY KEY, task BLOB NOT NULL);
`

const gatewaySchema = `
CREATE TABLE IF NOT EXISTS access_receipts (actor TEXT, task TEXT, action TEXT, idem TEXT, request_hash TEXT NOT NULL, receipt BLOB, facts BLOB NOT NULL, PRIMARY KEY(actor,task,action,idem));
CREATE TABLE IF NOT EXISTS challenges (id TEXT PRIMARY KEY, challenge BLOB NOT NULL, expires INTEGER NOT NULL, consumed INTEGER);
CREATE INDEX IF NOT EXISTS challenges_by_expiry ON challenges(expires);
CREATE INDEX IF NOT EXISTS pending_by_actor ON challenges(json_extract(CAST(challenge AS TEXT), '$.actor')) WHERE consumed IS NULL;
CREATE TABLE IF NOT EXISTS risk_contexts (task_id TEXT PRIMARY KEY, risk TEXT NOT NULL CHECK(risk IN ('NORMAL', 'ELEVATED', 'BLOCKED')));
CREATE TABLE IF NOT EXISTS decisions (id TEXT PRIMARY KEY, actor TEXT NOT NULL, created INTEGER NOT NULL, decision BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS decisions_by_time ON decisions(created);
CREATE INDEX IF NOT EXISTS decisions_by_actor ON decisions(actor, created DESC);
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

// OpenWalletReadOnly inspects a live wallet without creating a database or
// running schema initialization. SQLite still reads committed WAL entries.
func OpenWalletReadOnly(path string) (*DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := &url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro&_pragma=busy_timeout%3d5000"}
	conn, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	return &DB{conn: conn}, nil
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

// VerifyAccountCommitment opens an existing local account without creating any new state.
func (d *DB) VerifyAccountCommitment(ctx context.Context, domain, account, digest string) (bool, error) {
	commitment, err := openedCommitment(ctx, d.conn, domain, account)
	return err == nil && commitment == digest, err
}

func (d *DB) Close() error { return d.conn.Close() }

func (d *DB) PutMaterial(ctx context.Context, id string, material json.RawMessage) error {
	_, err := d.conn.ExecContext(ctx, `INSERT INTO wallet_materials VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET material=excluded.material`, id, []byte(material))
	return err
}

func (d *DB) ReplaceMaterial(ctx context.Context, id string, expected, replacement json.RawMessage) error {
	updated, err := d.conn.ExecContext(ctx, "UPDATE wallet_materials SET material=? WHERE id=? AND material IN (?,?)", []byte(replacement), id, []byte(expected), []byte(replacement))
	if err != nil {
		return err
	}
	n, err := updated.RowsAffected()
	if err == nil && n == 0 {
		return protocol.Reject(protocol.StateConflict, id)
	}
	return err
}

// KeepMaterial stores a newly issued value once and returns the winning bytes on concurrent retries.
func (d *DB) KeepMaterial(ctx context.Context, id string, material json.RawMessage) (json.RawMessage, error) {
	var kept []byte
	err := d.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO wallet_materials VALUES(?,?) ON CONFLICT(id) DO NOTHING", id, []byte(material)); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "SELECT material FROM wallet_materials WHERE id=?", id).Scan(&kept)
	})
	return kept, err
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

// Task loads one wallet record without decoding unrelated tasks.
func (d *DB) Task(ctx context.Context, id string) (protocol.Task, error) {
	var task protocol.Task
	var raw []byte
	if err := d.conn.QueryRowContext(ctx, "SELECT task FROM tasks_local WHERE id=?", id).Scan(&raw); err != nil {
		return task, missing(err, protocol.PathInvalid, id)
	}
	err := protocol.Decode(raw, &task)
	return task, err
}

func (d *DB) TaskPage(ctx context.Context, before int64, limit int) (framework.TaskPage, error) {
	var page framework.TaskPage
	rows, err := d.conn.QueryContext(ctx, `SELECT rowid,task FROM tasks_local WHERE rowid<=? ORDER BY rowid DESC LIMIT ?`, before, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var row int64
		var raw []byte
		if err := rows.Scan(&row, &raw); err != nil {
			return page, err
		}
		if len(page.Tasks) == limit {
			page.Before = row
			break
		}
		var task protocol.Task
		if err := protocol.Decode(raw, &task); err != nil {
			return page, err
		}
		page.Tasks = append(page.Tasks, framework.WalletTask{Task: task, Cursor: row})
	}
	return page, rows.Err()
}

func (d *DB) PutToken(ctx context.Context, token string, scope framework.TokenScope, expires int64) error {
	if protocol.ValidateNonce(token) != nil || scope.Actor == "" || scope.Role == "" || scope.Domain == "" {
		return protocol.Reject(protocol.InvalidSchema, "")
	}
	_, err := d.conn.ExecContext(ctx, `INSERT INTO mcp_tokens(hash,domain,actor,did,role,expires) VALUES(?,?,?,?,?,?)
		ON CONFLICT(hash) DO NOTHING`, protocol.DigestBytes([]byte(token)), scope.Domain, scope.Actor, scope.DID, scope.Role, expires)
	return err
}

// TokenExpired distinguishes rotation from an explicit revocation or first issue.
func (d *DB) TokenExpired(ctx context.Context, token string, now int64) (bool, error) {
	var expired bool
	err := d.conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mcp_tokens WHERE hash=? AND revoked=0 AND expires<=?)`,
		protocol.DigestBytes([]byte(token)), now).Scan(&expired)
	return expired, err
}

func (d *DB) Token(ctx context.Context, token string, now int64) (framework.TokenScope, error) {
	var scope framework.TokenScope
	err := d.conn.QueryRowContext(ctx, `SELECT domain,actor,did,role FROM mcp_tokens WHERE hash=? AND revoked=0 AND expires>?`,
		protocol.DigestBytes([]byte(token)), now).Scan(&scope.Domain, &scope.Actor, &scope.DID, &scope.Role)
	return scope, missing(err, protocol.Unauthorized, "")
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
	if task == "" || (risk != framework.Normal && risk != framework.Elevated && risk != framework.Blocked) {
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
		return framework.Normal, nil
	}
	return risk, err
}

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

// Older denials could contain the unverified challenge actor. Only verified
// requests reached the point where the gateway recorded a request hash.
const actorDecisions = `SELECT rowid,decision FROM decisions WHERE actor=?
    AND (json_extract(CAST(decision AS TEXT),'$.requestHash') <> '' OR json_extract(CAST(decision AS TEXT),'$.allow')=1)
    ORDER BY created DESC,rowid DESC LIMIT 200`

func (d *DB) Decisions(ctx context.Context, actor string) ([]framework.Decision, error) {
	if actor == "" {
		decisions, _, err := d.readDecisions(ctx, 200, `SELECT rowid,decision FROM decisions ORDER BY created DESC,rowid DESC LIMIT 200`)
		return decisions, err
	}
	decisions, _, err := d.readDecisions(ctx, 200, actorDecisions, actor)
	return decisions, err
}

// DecisionHistory reads the console's audit in reverse commit order. The cursor
// is the first unread row, so inserts do not shift older pages.
func (d *DB) DecisionHistory(ctx context.Context, before int64, limit int) ([]framework.Decision, int64, error) {
	return d.readDecisions(ctx, limit,
		`SELECT rowid,decision FROM decisions WHERE rowid<=? ORDER BY rowid DESC LIMIT ?`, before, limit+1)
}

func (d *DB) readDecisions(ctx context.Context, limit int, query string, args ...any) ([]framework.Decision, int64, error) {
	rows, err := d.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	// The console also includes tasks and orders in the same bounded response.
	const auditBytes = protocol.MaxJSONBytes / 2
	decisions := make([]framework.Decision, 0, limit)
	bytes := 2
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, 0, err
		}
		if len(decisions) == limit {
			return decisions, id, nil
		}
		var decision framework.Decision
		if err := protocol.Decode(raw, &decision); err != nil {
			return nil, 0, err
		}
		if !decision.Allow && decision.RequestHash == "" {
			decision.Actor = ""
		}
		decision.BoundAuditFields()
		wire, err := json.Marshal(decision)
		if err != nil {
			return nil, 0, err
		}
		if len(wire)+3 > auditBytes {
			// Preserve the decision and its provenance when older optional facts exceed a page.
			decision.Business, decision.VerifiedDisclosures = nil, nil
			wire, err = json.Marshal(decision)
			if err != nil {
				return nil, 0, err
			}
		}
		bytes += len(wire) + 1
		if bytes > auditBytes {
			return decisions, id, nil
		}
		decisions = append(decisions, decision)
	}
	return decisions, 0, rows.Err()
}

func missing(err error, code, id string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.Reject(code, id)
	}
	return err
}

func (d *DB) GrantKeys(ctx context.Context, task, after string, limit int) ([]string, error) {
	query := `SELECT id FROM wallet_materials WHERE id GLOB 'grant/*'`
	query += " AND id>?"
	args := []any{"grant/" + after}
	if task != "" {
		query += ` AND json_extract(CAST(material AS TEXT), '$.claims.taskId')=?`
		args = append(args, task)
	}
	query += " ORDER BY id"
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := d.conn.QueryContext(ctx, query, args...)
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
