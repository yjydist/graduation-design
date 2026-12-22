package lifecycle

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"grad/internal/workspace"
)

func TestCommandStreamsAndCancellation(t *testing.T) {
	root := workspace.Root(t.TempDir())
	for _, code := range []string{"0", "7"} {
		raw, err := root.Run(t.Context(), "sh", []string{"-c", "echo diagnostic >&2; echo payload; exit " + code})
		if string(raw) != "payload\n" || (err == nil) != (code == "0") || err != nil && !strings.Contains(err.Error(), "diagnostic") {
			t.Fatalf("exit %s: %q %v", code, raw, err)
		}
	}

	for _, script := range []string{
		`sh -c 'sleep 1; touch completed; echo child'; echo parent`,
		`(sleep 1; touch completed; echo child) & exit 0`,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		raw, err := root.Run(ctx, "sh", []string{"-c", script})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || len(raw) != 0 {
			t.Fatalf("cancelled script: %q %v", raw, err)
		}
	}
	_, err := root.Run(t.Context(), "sh", []string{"-c", `(sleep 1; touch completed; echo child) & exit 0`})
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("inherited output pipe: %v", err)
	}
	// Cmd.Wait reports the wrapper failure instead of ErrWaitDelay in this case.
	_, err = root.Run(t.Context(), "sh", []string{"-c", `(sleep 1; touch completed; echo child) & exit 7`})
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("lost wrapper failure: %v", err)
	}
	// A command that only closes the pipes can still modify files later.
	time.Sleep(time.Second)
	if _, err := os.Stat(filepath.Join(string(root), "completed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("child survived cancellation: %v", err)
	}
}

func testListener(t *testing.T) httpListener {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return httpListener{Listener: ln, server: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })}}
}

func TestStopWaitsForBuyerBeforeClosingPeers(t *testing.T) {
	c, b := testListener(t), testListener(t)
	drained := false
	b.stop = func() {
		client := http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://" + c.Addr().String())
		if err != nil {
			t.Errorf("C shut down before B drained: %v", err)
			return
		}
		resp.Body.Close()
		drained = resp.StatusCode == http.StatusOK
	}
	failure := errors.New("experiment failed")
	err := serveHTTP(t.Context(), []httpListener{c, b}, func(context.Context) error { return failure })
	if !errors.Is(err, failure) || !drained {
		t.Fatalf("buyer drained %t, session error %v", drained, err)
	}
}

func TestDomainFailureCancelsSession(t *testing.T) {
	c, b := testListener(t), testListener(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := serveHTTP(ctx, []httpListener{c, b}, func(ctx context.Context) error {
		c.Close()
		<-ctx.Done()
		return ctx.Err()
	})
	if !errors.Is(err, net.ErrClosed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("serving failed: %v", err)
	}
	if conn, err := net.DialTimeout("tcp", b.Addr().String(), time.Second); err == nil {
		conn.Close()
		t.Fatal("B is still serving after C failed")
	}
}
