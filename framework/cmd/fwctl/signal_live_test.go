//go:build fabriclive

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/storage/fabric"
)

func TestInspectDrainsOnSIGTERM(t *testing.T) {
	const childInstance = "GRAD_TEST_FWCTL_SIGNAL_INSTANCE"
	if dir := os.Getenv(childInstance); dir != "" {
		os.Args = []string{"fwctl", "inspect", "--dir", dir, "--block", "1"}
		main()
		return
	}

	dir := os.Getenv("FABRIC_INSTANCE")
	if dir == "" {
		t.Skip("requires an isolated FABRIC_INSTANCE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	instance, err := fabric.OpenInstance(dir)
	require.NoError(t, err)
	db, err := instance.Database(ctx)
	require.NoError(t, err)
	defer db.Close()
	blocker, err := db.Begin(ctx)
	require.NoError(t, err)
	defer func() {
		rollback, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		_ = blocker.Rollback(rollback)
	}()
	_, err = blocker.Exec(ctx, `LOCK TABLE fabric_head IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	var lockerPID int32
	require.NoError(t, blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&lockerPID))

	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestInspectDrainsOnSIGTERM$")
	child.Env = append(os.Environ(), childInstance+"="+dir)
	var diagnostics bytes.Buffer
	child.Stderr = &diagnostics
	require.NoError(t, child.Start())
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()

	var queryPID int32
	require.Eventually(t, func() bool {
		// Wait for the actual snapshot read to contend on our transaction.
		return db.QueryRow(ctx, `SELECT pid FROM pg_stat_activity
			WHERE $1 = ANY(pg_blocking_pids(pid)) AND query LIKE '%FROM fabric_head%'`, lockerPID).Scan(&queryPID) == nil
	}, 5*time.Second, 20*time.Millisecond)
	require.NoError(t, child.Process.Signal(syscall.SIGTERM))
	var exitErr *exec.ExitError
	require.ErrorAs(t, child.Wait(), &exitErr)
	require.Equal(t, 1, exitErr.ExitCode(), diagnostics.String())
	require.Contains(t, diagnostics.String(), "context canceled")
	require.Eventually(t, func() bool {
		var closed bool
		err := db.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid=$1)`, queryPID).Scan(&closed)
		return err == nil && closed
	}, 3*time.Second, 20*time.Millisecond)
}
