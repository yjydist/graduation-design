//go:build db

package postgres_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/storage/postgres"
	"grad/framework/testkit"
)

func backendPID(ctx context.Context, q postgres.Querier) (int32, error) {
	var pid int32
	err := q.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid)
	return pid, err
}

func TestRunTxRollsBackAfterCallerCancellation(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenMigratedPool(t)
	_, err := pool.Exec(ctx, `CREATE TABLE rollback_probe (id integer PRIMARY KEY)`)
	require.NoError(t, err)
	transactionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	callbackErr := errors.New("transaction canceled after writing")
	err = postgres.RunInTx(transactionCtx, pool, func(tx postgres.Tx) error {
		if _, err := tx.Exec(transactionCtx, `INSERT INTO rollback_probe VALUES (1)`); err != nil {
			return err
		}
		cancel()
		return callbackErr
	})
	require.ErrorIs(t, err, callbackErr)
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM rollback_probe`).Scan(&count))
	require.Zero(t, count)
}

func TestSessionAdvisoryLockDiscardsConnOnAcquireTimeout(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenMigratedPool(t)

	// Hold the lock on an independent connection outside the pool under test.
	holder, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer holder.Release()

	const lockKey = "dao-test/acquire-timeout"
	_, err = holder.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, lockKey)
	require.NoError(t, err)
	unlockedHolder := false
	defer func() {
		if !unlockedHolder {
			_, _ = holder.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, lockKey)
		}
	}()

	// Create a single-connection pool so any returned connection would be immediately reused
	// with the exact same PostgreSQL backend PID.
	cfg := pool.Config().Copy()
	cfg.MaxConns = 1
	singlePool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer singlePool.Close()

	// Warm up the single pooled connection and capture its backend PID.
	pidBefore, err := backendPID(ctx, singlePool)
	require.NoError(t, err)

	// Attempt to acquire the already-held lock with a short timeout; lock acquisition fails
	// and must hijack + close the connection instead of returning it to singlePool.
	waitCtx, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	err = postgres.WithSessionAdvisoryLock(waitCtx, singlePool, lockKey, func(context.Context, *pgxpool.Conn) error {
		t.Fatal("callback must not execute when lock acquisition times out")
		return nil
	})
	require.Error(t, err)

	// Next query on singlePool must open a brand-new PostgreSQL backend session.
	pidAfter, err := backendPID(ctx, singlePool)
	require.NoError(t, err)
	assert.NotEqual(t, pidBefore, pidAfter, "failed lock acquisition must discard the connection instead of releasing it back to the pool")

	// Release holder lock and confirm the lock is immediately acquirable without leakage.
	_, err = holder.Exec(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, lockKey)
	require.NoError(t, err)
	unlockedHolder = true

	acquired, err := postgres.TryWithSessionAdvisoryLock(ctx, singlePool, lockKey, func(context.Context, *pgxpool.Conn) error {
		return nil
	})
	require.NoError(t, err)
	assert.True(t, acquired)
}

func TestSessionAdvisoryLockDiscardsHeldConnOnCancellation(t *testing.T) {
	ctx := t.Context()
	cfg := testkit.OpenMigratedPool(t).Config().Copy()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	for _, method := range []string{"blocking", "try"} {
		t.Run(method, func(t *testing.T) {
			const key = "dao-test/cancel-after-acquisition"
			lockedCtx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var lockedPID int32
			cancelAfterLock := func(ctx context.Context, conn *pgxpool.Conn) error {
				var err error
				lockedPID, err = backendPID(ctx, conn)
				require.NoError(t, err)
				cancel()
				return ctx.Err()
			}
			if method == "blocking" {
				err := postgres.WithSessionAdvisoryLock(lockedCtx, pool, key, cancelAfterLock)
				require.ErrorIs(t, err, context.Canceled)
			} else {
				acquired, err := postgres.TryWithSessionAdvisoryLock(lockedCtx, pool, key, cancelAfterLock)
				require.ErrorIs(t, err, context.Canceled)
				require.True(t, acquired)
			}

			reacquireCtx, stop := context.WithTimeout(t.Context(), 3*time.Second)
			defer stop()
			require.NoError(t, postgres.WithSessionAdvisoryLock(reacquireCtx, pool, key, func(ctx context.Context, conn *pgxpool.Conn) error {
				nextPID, err := backendPID(ctx, conn)
				require.NoError(t, err)
				assert.NotEqual(t, lockedPID, nextPID, "cancellation must discard the locked session")
				return nil
			}))
		})
	}
}

func TestSessionAdvisoryLockDiscardsConnOnUnlockFailureOrFalse(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenMigratedPool(t)

	cfg := pool.Config().Copy()
	cfg.MaxConns = 1
	singlePool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer singlePool.Close()

	t.Run("aborted transaction makes unlock fail and discards conn", func(t *testing.T) {
		const lockKey = "dao-test/unlock-error"
		var pidDuring int32
		err := postgres.WithSessionAdvisoryLock(ctx, singlePool, lockKey, func(fnCtx context.Context, conn *pgxpool.Conn) error {
			var pidErr error
			pidDuring, pidErr = backendPID(fnCtx, conn)
			require.NoError(t, pidErr)
			// Deliberately leave the session in an aborted transaction state so the
			// deferred pg_advisory_unlock fails with SQLSTATE 25P02.
			_, err := conn.Exec(fnCtx, `BEGIN`)
			require.NoError(t, err)
			_, err = conn.Exec(fnCtx, `SELECT 1 / 0`)
			require.Error(t, err)
			return nil
		})
		require.NoError(t, err)

		// The poisoned connection must have been hijacked & closed, so the next query gets a fresh PID.
		pidAfter, err := backendPID(ctx, singlePool)
		require.NoError(t, err)
		assert.NotEqual(t, pidDuring, pidAfter, "connection whose unlock failed must not be returned to pgxpool")

		// Closing the raw session must have released the advisory lock on PostgreSQL.
		acquired, err := postgres.TryWithSessionAdvisoryLock(ctx, singlePool, lockKey, func(context.Context, *pgxpool.Conn) error {
			return nil
		})
		require.NoError(t, err)
		assert.True(t, acquired)
	})

	t.Run("unlock returning false discards conn", func(t *testing.T) {
		const lockKey = "dao-test/unlock-false"
		var pidDuring int32
		err := postgres.WithSessionAdvisoryLock(ctx, singlePool, lockKey, func(fnCtx context.Context, conn *pgxpool.Conn) error {
			var pidErr error
			pidDuring, pidErr = backendPID(fnCtx, conn)
			require.NoError(t, pidErr)
			// Prematurely unlock inside fn so deferred pg_advisory_unlock returns false.
			var unlocked bool
			require.NoError(t, conn.QueryRow(fnCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, lockKey).Scan(&unlocked))
			require.True(t, unlocked)
			return nil
		})
		require.NoError(t, err)

		pidAfter, err := backendPID(ctx, singlePool)
		require.NoError(t, err)
		assert.NotEqual(t, pidDuring, pidAfter, "connection whose pg_advisory_unlock returned false must be discarded")
	})

	t.Run("closed underlying conn discards conn without panic", func(t *testing.T) {
		const lockKey = "dao-test/closed-conn"
		var pidDuring int32
		err := postgres.WithSessionAdvisoryLock(ctx, singlePool, lockKey, func(fnCtx context.Context, conn *pgxpool.Conn) error {
			var pidErr error
			pidDuring, pidErr = backendPID(fnCtx, conn)
			require.NoError(t, pidErr)
			require.NoError(t, conn.Conn().Close(fnCtx))
			return nil
		})
		require.NoError(t, err)

		pidAfter, err := backendPID(ctx, singlePool)
		require.NoError(t, err)
		assert.NotEqual(t, pidDuring, pidAfter)

		acquired, err := postgres.TryWithSessionAdvisoryLock(ctx, singlePool, lockKey, func(context.Context, *pgxpool.Conn) error {
			return nil
		})
		require.NoError(t, err)
		assert.True(t, acquired)
	})
}

func TestSessionAdvisoryLockConcurrencyTryAndPanicCleanup(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenMigratedPool(t)
	const lockKey = "dao-test/concurrent-serialization"

	// Verify TryWithSessionAdvisoryLock returns acquired=false while held, and
	// concurrent WithSessionAdvisoryLock callers never overlap.
	var active atomic.Int32
	var maxOverlap atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		err := postgres.WithSessionAdvisoryLock(ctx, pool, lockKey, func(context.Context, *pgxpool.Conn) error {
			cur := active.Add(1)
			if cur > maxOverlap.Load() {
				maxOverlap.Store(cur)
			}
			close(entered)
			<-release
			active.Add(-1)
			return nil
		})
		assert.NoError(t, err)
	}()

	<-entered

	// Non-blocking try must report false without running callback.
	called := false
	acquired, err := postgres.TryWithSessionAdvisoryLock(ctx, pool, lockKey, func(context.Context, *pgxpool.Conn) error {
		called = true
		return nil
	})
	require.NoError(t, err)
	assert.False(t, acquired)
	assert.False(t, called)

	// Start 3 blocking waiters concurrently, then release the first holder.
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := postgres.WithSessionAdvisoryLock(ctx, pool, lockKey, func(context.Context, *pgxpool.Conn) error {
				cur := active.Add(1)
				if cur > maxOverlap.Load() {
					maxOverlap.Store(cur)
				}
				time.Sleep(15 * time.Millisecond)
				active.Add(-1)
				return nil
			})
			assert.NoError(t, err)
		}()
	}
	close(release)
	wg.Wait()
	assert.Equal(t, int32(1), maxOverlap.Load(), "critical section must never overlap across sessions")

	// Verify panic inside callback still unlocks the session cleanly.
	assert.Panics(t, func() {
		_ = postgres.WithSessionAdvisoryLock(ctx, pool, lockKey, func(context.Context, *pgxpool.Conn) error {
			panic("boom")
		})
	})
	acquired, err = postgres.TryWithSessionAdvisoryLock(ctx, pool, lockKey, func(context.Context, *pgxpool.Conn) error {
		return nil
	})
	require.NoError(t, err)
	assert.True(t, acquired, "advisory lock must be unlocked even when callback panics")
}
