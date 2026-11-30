package dao

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Querier abstracts *pgxpool.Pool and pgx.Tx for shared SQL queries.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Tx wraps pgx.Tx to expose explicit transaction control and row-lock helpers
// while preserving PostgreSQL lock ordering across domain operations.
type Tx struct {
	pgx.Tx
}

type transactionContextKey struct{}

// TransactionContext binds an active transaction to a callback context.
// The caller must discard the context when the transaction ends.
func TransactionContext(ctx context.Context, tx Tx) context.Context {
	return context.WithValue(ctx, transactionContextKey{}, tx)
}

// Transaction returns the active database transaction carried by ctx.
func Transaction(ctx context.Context) (Tx, bool) {
	tx, ok := ctx.Value(transactionContextKey{}).(Tx)
	return tx, ok
}

// AdvisoryXactLock acquires a transaction-scoped advisory lock keyed by a
// deterministic string hash.
func (t Tx) AdvisoryXactLock(ctx context.Context, key string) error {
	_, err := t.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	return err
}

// ClockEpochSeconds reads PostgreSQL clock_timestamp() as Unix seconds inside tx.
func (t Tx) ClockEpochSeconds(ctx context.Context) (int64, error) {
	var ts int64
	if err := t.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM clock_timestamp())::bigint`).Scan(&ts); err != nil {
		return 0, err
	}
	return ts, nil
}

// ClockTimestamp reads PostgreSQL clock_timestamp() in UTC inside tx.
func (t Tx) ClockTimestamp(ctx context.Context) (time.Time, error) {
	var ts time.Time
	if err := t.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&ts); err != nil {
		return time.Time{}, err
	}
	return ts.UTC(), nil
}

// advisoryUnlockTimeout bounds the cleanup query and raw connection close when
// releasing or discarding a session advisory lock connection.
const advisoryUnlockTimeout = 5 * time.Second

// RunInTx executes fn inside a ReadCommitted transaction on pool.
func RunInTx(ctx context.Context, pool *pgxpool.Pool, fn func(Tx) error) error {
	return RunTx(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

// RunRepeatableReadTx executes fn inside a RepeatableRead read-only transaction on pool.
func RunRepeatableReadTx(ctx context.Context, pool *pgxpool.Pool, fn func(Tx) error) error {
	return RunTx(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

// RunTx executes fn inside a transaction with opts and commits when fn returns nil.
func RunTx(ctx context.Context, pool *pgxpool.Pool, opts pgx.TxOptions, fn func(Tx) error) error {
	if pool == nil {
		return fmt.Errorf("dao: database pool is required")
	}
	raw, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		// An expired operation still needs a rollback, but an unavailable
		// PostgreSQL session must not hold the pool open indefinitely.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = raw.Rollback(cleanup)
	}()
	if err := fn(Tx{Tx: raw}); err != nil {
		return err
	}
	err = raw.Commit(ctx)
	finished = true
	return err
}

// WithSessionAdvisoryLock acquires a PostgreSQL session-scoped advisory lock on a
// dedicated pool connection for the duration of fn.
//
// Precondition: pool and fn must be non-nil.
// Concurrency and failure safety:
//   - If pg_advisory_lock fails (for example due to context timeout/cancellation where
//     the backend session may still hold or acquire the lock), the connection is
//     hijacked from the pool and closed rather than released.
//   - On exit (including panic), pg_advisory_unlock is verified to return true; if the
//     unlock fails or reports false, the connection is hijacked and closed so a locked
//     or corrupted session is never returned to pgxpool.
func WithSessionAdvisoryLock(ctx context.Context, pool *pgxpool.Pool, key string, fn func(context.Context, *pgxpool.Conn) error) error {
	if pool == nil {
		return fmt.Errorf("dao: database pool is required")
	}
	if fn == nil {
		return fmt.Errorf("dao: advisory lock callback is required")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		discardPoolConn(conn)
		return err
	}
	defer releaseOrDiscardAdvisoryConn(conn, key)
	return fn(ctx, conn)
}

// TryWithSessionAdvisoryLock attempts to acquire a PostgreSQL session-scoped
// advisory lock without blocking. Returns acquired=false without calling fn if
// another session holds the lock.
//
// Failure safety matches WithSessionAdvisoryLock: any error during lock acquisition
// or unlock (including unlocked=false) hijacks and closes the underlying connection
// rather than returning it to pgxpool.
func TryWithSessionAdvisoryLock(ctx context.Context, pool *pgxpool.Pool, key string, fn func(context.Context, *pgxpool.Conn) error) (bool, error) {
	if pool == nil {
		return false, fmt.Errorf("dao: database pool is required")
	}
	if fn == nil {
		return false, fmt.Errorf("dao: advisory lock callback is required")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&acquired); err != nil {
		discardPoolConn(conn)
		return false, err
	}
	if !acquired {
		conn.Release()
		return false, nil
	}
	defer releaseOrDiscardAdvisoryConn(conn, key)
	return true, fn(ctx, conn)
}

func releaseOrDiscardAdvisoryConn(conn *pgxpool.Conn, key string) {
	if conn == nil {
		return
	}
	unlockCtx, cancel := context.WithTimeout(context.Background(), advisoryUnlockTimeout)
	defer cancel()
	var unlocked bool
	err := conn.QueryRow(unlockCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key).Scan(&unlocked)
	if err != nil || !unlocked {
		discardPoolConn(conn)
		return
	}
	conn.Release()
}

func discardPoolConn(conn *pgxpool.Conn) {
	if conn == nil {
		return
	}
	raw := conn.Hijack()
	if raw == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), advisoryUnlockTimeout)
	defer cancel()
	_ = raw.Close(closeCtx)
}
