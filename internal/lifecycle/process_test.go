package lifecycle

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCommandStreamsAndCancellation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	for _, code := range []string{"0", "7"} {
		raw, err := m.run(t.Context(), "sh", []string{"-c", "echo diagnostic >&2; echo payload; exit " + code})
		if string(raw) != "payload\n" || (err == nil) != (code == "0") || err != nil && !strings.Contains(err.Error(), "diagnostic") {
			t.Fatalf("exit %s: %q %v", code, raw, err)
		}
	}

	for _, script := range []string{
		`sh -c 'sleep 1; touch completed; echo child'; echo parent`,
		`(sleep 1; touch completed; echo child) & exit 0`,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		raw, err := m.run(ctx, "sh", []string{"-c", script})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || len(raw) != 0 {
			t.Fatalf("cancelled script: %q %v", raw, err)
		}
	}
	_, err := m.run(t.Context(), "sh", []string{"-c", `(sleep 1; touch completed; echo child) & exit 0`})
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("inherited output pipe: %v", err)
	}
	// Cmd.Wait reports the wrapper failure instead of ErrWaitDelay in this case.
	_, err = m.run(t.Context(), "sh", []string{"-c", `(sleep 1; touch completed; echo child) & exit 7`})
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("lost wrapper failure: %v", err)
	}
	// A command that only closes the pipes can still modify files later.
	time.Sleep(time.Second)
	if _, err := os.Stat(filepath.Join(m.Root, "completed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("child survived cancellation: %v", err)
	}
}

func TestServiceStartupTracksExit(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "startup", true)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.Dir(i.Name), "serve.pid")
	for _, tc := range []struct {
		command string
		timeout time.Duration
		want    string
	}{
		{"echo failed; exit 27", 3 * time.Second, "exit status 27"},
		{"exec sleep 5", 150 * time.Millisecond, "deadline exceeded"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
		err := m.launchService(ctx, i, exec.Command("sh", "-c", tc.command))
		cancel()
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "serve.log") {
			t.Fatalf("startup: %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failed startup left a PID file: %v", err)
		}
	}
}

func TestReusedServiceExitsBeforeReadiness(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "reuse", true)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.Dir(i.Name), "serve.pid")
	if err := writeFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", m.Root+string(os.PathListSeparator)+os.Getenv("PATH"))
	putScript(t, filepath.Join(m.Root, "ps"), "#!/bin/sh\n[ ! -e queried ] || exit 1\n: > queried\necho grad serve --name "+i.Name+" --allocation "+i.AllocationID()+"\n")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err = m.startService(ctx, i)
	if err == nil || !strings.Contains(err.Error(), "exited") || !strings.Contains(err.Error(), "serve.log") {
		t.Fatalf("lost reused service: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("left stale PID: %v", err)
	}
}

func TestHTTPInventorySeparatesSlowAndPartialServices(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "partial", true)
	if err != nil {
		t.Fatal(err)
	}
	listen := healthListener(t, i)
	for domain, port := range i.Ports() {
		if domain != "C" {
			listen(port, i.AllocationID())
		}
	}
	if state := httpState(t.Context(), i, false, time.Second); state != "partial" {
		t.Fatalf("missing C: %s", state)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(i.Ports()["C"]))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(550 * time.Millisecond):
			w.Header().Set("X-Grad-Allocation", i.AllocationID())
		}
	})}
	defer server.Close()
	go server.Serve(ln)
	if state := httpState(t.Context(), i, false, 50*time.Millisecond); state != "timeout" {
		t.Fatalf("slow C: %s", state)
	}
	if !m.ready(t.Context(), i) {
		t.Fatal("startup rejected a slow but ready allocation")
	}
}
