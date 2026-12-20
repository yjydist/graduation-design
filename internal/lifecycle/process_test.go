package lifecycle

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCommandStreamsAndCancellation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	for _, code := range []string{"0", "7"} {
		raw, err := m.home().Run(t.Context(), "sh", []string{"-c", "echo diagnostic >&2; echo payload; exit " + code})
		if string(raw) != "payload\n" || (err == nil) != (code == "0") || err != nil && !strings.Contains(err.Error(), "diagnostic") {
			t.Fatalf("exit %s: %q %v", code, raw, err)
		}
	}

	for _, script := range []string{
		`sh -c 'sleep 1; touch completed; echo child'; echo parent`,
		`(sleep 1; touch completed; echo child) & exit 0`,
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		raw, err := m.home().Run(ctx, "sh", []string{"-c", script})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || len(raw) != 0 {
			t.Fatalf("cancelled script: %q %v", raw, err)
		}
	}
	_, err := m.home().Run(t.Context(), "sh", []string{"-c", `(sleep 1; touch completed; echo child) & exit 0`})
	if !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("inherited output pipe: %v", err)
	}
	// Cmd.Wait reports the wrapper failure instead of ErrWaitDelay in this case.
	_, err = m.home().Run(t.Context(), "sh", []string{"-c", `(sleep 1; touch completed; echo child) & exit 7`})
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
	pid := managedChild(t, m, i)
	if err := writeFile(path, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	timer := time.AfterFunc(400*time.Millisecond, func() { os.WriteFile(filepath.Join(m.Root, "exit"), nil, 0600) })
	defer timer.Stop()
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

// Run a real disposable child with the same path and arguments as grad.
// Delay its receipt so that returning immediately after SIGTERM fails the test.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "serve" && os.Getenv("GRAD_TEST_CHILD") == "1" {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM)
		if os.WriteFile("ready", nil, 0600) != nil {
			os.Exit(1)
		}
		for {
			select {
			case <-sig:
				time.Sleep(125 * time.Millisecond)
				if os.WriteFile("receipt", nil, 0600) != nil {
					os.Exit(1)
				}
				os.Exit(0)
			case <-time.After(20 * time.Millisecond):
				if _, err := os.Stat("exit"); err == nil {
					os.Exit(0)
				}
			}
		}
	}
	os.Exit(m.Run())
}

func managedChild(t *testing.T, m Manager, i Instance) int {
	t.Helper()
	return serveChild(t, m, m.home().ServiceCommand(i.Name, i.AllocationID()))
}

func serveChild(t *testing.T, m Manager, cmd *exec.Cmd) int {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cmd.Path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cmd.Path, data, 0700); err != nil {
		t.Fatal(err)
	}
	cmd.Dir = m.Root
	cmd.Env = append(os.Environ(), "GRAD_TEST_CHILD=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() { cmd.Process.Kill(); <-done })
	deadline := time.After(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(m.Root, "ready")); err == nil {
			return cmd.Process.Pid
		}
		select {
		case <-done:
			t.Fatal("child exited before ready")
		case <-deadline:
			t.Fatal("child did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestResetVerifiesLegacyServiceIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, binary                      string
		foreign, conflict, extra, blocked bool
		temporary, differentAllocation    bool
		useOwnerID                        bool
	}{
		{name: "verified", binary: "build/grad"},
		{name: "temporary", binary: "build/grad", temporary: true},
		{name: "temporary conflicting flags", binary: "build/grad", temporary: true, conflict: true, blocked: true},
		{name: "alternate path conflicting flags", binary: "other build/grad", temporary: true, conflict: true, blocked: true},
		{name: "alternate path matches conflicting network ID", binary: "other build/grad", conflict: true, blocked: true},
		{name: "alternate path matches conflicting owner ID", binary: "other build/grad", conflict: true, useOwnerID: true, blocked: true},
		{name: "alternate path verified temporary", binary: "other build/grad", temporary: true},
		{name: "foreign service with local flag conflict", binary: "other build/grad", temporary: true, conflict: true, foreign: true},
		{name: "temporary different allocation", binary: "build/grad", temporary: true, differentAllocation: true, blocked: true},
		{name: "unconfirmed path", binary: "other build/grad", blocked: true},
		{name: "conflicting records", binary: "build/grad", conflict: true, blocked: true},
		{name: "another workspace", binary: "other build/grad", foreign: true},
		{name: "different arguments", binary: "other build/grad", extra: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Manager{Root: filepath.Join(t.TempDir(), "local checkout")}
			legacy := filepath.Join(m.Dir(""), "demo")
			if err := os.MkdirAll(legacy, 0700); err != nil {
				t.Fatal(err)
			}
			i := Instance{Name: "demo", Workspace: m.home().ID(), Ephemeral: tc.temporary, CreatedAt: time.Now().UTC()}
			ownerID := i.AllocationID()
			record := filepath.Join(legacy, "instance.json")
			if err := writeJSON(record, i); err != nil {
				t.Fatal(err)
			}
			if tc.conflict && tc.temporary {
				i.Ephemeral = false
			} else if tc.conflict {
				i.CreatedAt = i.CreatedAt.Add(time.Minute)
			}
			if err := os.WriteFile(filepath.Join(legacy, "network.env"), []byte(i.networkConfig("")), 0600); err != nil {
				t.Fatal(err)
			}
			owner := m
			if tc.foreign {
				owner = Manager{Root: t.TempDir()}
				i.Workspace = owner.home().ID()
			}
			if tc.differentAllocation {
				i.CreatedAt = i.CreatedAt.Add(time.Minute)
			}
			path := filepath.Join(owner.Root, tc.binary)
			id := i.AllocationID()
			if tc.useOwnerID {
				id = ownerID
			}
			cmd := exec.Command(path, "serve", "--name", "demo", "--allocation", id)
			if tc.extra {
				cmd.Args = append(cmd.Args, "--domain", "A")
			}
			pid := serveChild(t, owner, cmd)
			state := emptyDocker(t)
			if err := os.MkdirAll(m.Dir("demo"), 0700); err != nil {
				t.Fatal(err)
			}
			err := m.home().Reset(t.Context())
			if tc.blocked {
				if err == nil || !strings.Contains(err.Error(), "PID "+strconv.Itoa(pid)) || !strings.Contains(err.Error(), "stop") {
					t.Fatalf("expected a blocking process and recovery instructions, got %v", err)
				}
				if _, err := os.Stat(m.Dir("demo")); err != nil {
					t.Fatalf("lost current demo: %v", err)
				}
				if _, err := os.Stat(filepath.Join(state, "calls.log")); !os.IsNotExist(err) {
					t.Fatalf("reached Docker despite service conflict: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if _, err := os.Stat(m.Dir("demo")); !os.IsNotExist(err) {
				t.Fatalf("current demo not removed: %v", err)
			}
			if tc.blocked || tc.temporary {
				for _, name := range []string{"instance.json", "network.env"} {
					if _, err := os.Stat(filepath.Join(legacy, name)); err != nil {
						t.Fatalf("lost legacy data: %v", err)
					}
				}
			}
			if tc.blocked || tc.foreign || tc.extra || tc.temporary {
				if err := syscall.Kill(pid, 0); err != nil {
					t.Fatalf("stopped unverified process: %v", err)
				}
			} else if _, err := os.Stat(filepath.Join(m.Root, "receipt")); err != nil {
				t.Fatalf("verified legacy process did not stop: %v", err)
			}
		})
	}
}

func TestResetChecksLegacyServiceAgainstDocker(t *testing.T) {
	for _, tc := range []struct {
		resource, kind string
		damaged        bool
	}{
		{"containers", "running", false},
		{"networks", "network", true},
		{"volumes", "volume", false},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			i := Instance{Name: "demo", Workspace: m.home().ID(), CreatedAt: time.Now().UTC()}
			if tc.damaged {
				dir := filepath.Join(m.Dir(""), "demo")
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "instance.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(filepath.Join(m.Root, "other build", "grad"), "serve", "--name", "demo", "--allocation", i.AllocationID())
			pid := serveChild(t, m, cmd)
			state := emptyDocker(t)
			path := filepath.Join(state, tc.resource)
			row := "old demo false " + tc.kind + " " + i.Workspace + " " + i.AllocationID() + "\n"
			if err := os.WriteFile(path, []byte(row), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(m.Dir("demo"), 0700); err != nil {
				t.Fatal(err)
			}
			err := m.home().Reset(t.Context())
			if err == nil || !strings.Contains(err.Error(), "PID "+strconv.Itoa(pid)) || !strings.Contains(err.Error(), "stop") {
				t.Fatalf("expected a blocking legacy service and recovery instructions, got %v", err)
			}
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatal("stopped an unverified legacy service", err)
			}
			if _, err := os.Stat(m.Dir("demo")); err != nil {
				t.Fatal("lost current demo", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != row {
				t.Fatalf("lost Docker resource: %q, %v", data, err)
			}
			// Neither a temporary label nor another workspace's label ties
			// this process to the persistent demo, even with the same ID.
			keep := "temp demo true " + tc.kind + " " + i.Workspace + " " + i.AllocationID() + "\n" +
				"foreign demo false " + tc.kind + " other " + i.AllocationID() + "\n"
			if err := os.WriteFile(path, []byte(keep), 0600); err != nil {
				t.Fatal(err)
			}
			if err := m.home().Reset(t.Context()); err != nil {
				t.Fatal("unrelated labels blocked reset", err)
			}
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatal("stopped an unrelated service", err)
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != keep {
				t.Fatalf("lost unrelated resources: %q, %v", data, err)
			}
		})
	}
}

func TestTemporaryCleanupChecksLegacyServiceFromAnotherBinary(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset time.Duration
	}{
		{"same allocation", 0},
		{"different allocation", -time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			i, err := m.reserve(t.Context(), "trial", true)
			if err != nil {
				t.Fatal(err)
			}
			i = markDeployed(t, m, i)
			legacy := i
			legacy.CreatedAt = legacy.CreatedAt.Add(tc.offset)
			// The old child has no HTTP listeners and no workspace flag.
			cmd := exec.Command(filepath.Join(m.Root, "other build", "grad"), "serve", "--name", i.Name, "--allocation", legacy.AllocationID())
			pid := serveChild(t, m, cmd)
			volume := filepath.Join(emptyDocker(t), "volumes")
			row := "ledger trial true volume " + i.Workspace + " " + i.AllocationID() + "\n"
			if err := os.WriteFile(volume, []byte(row), 0600); err != nil {
				t.Fatal(err)
			}
			putScript(t, filepath.Join(m.Root, "infra/fabric/network.sh"), "touch stopped")
			down := m.Down(t.Context(), i.Name)
			destroy := m.Destroy(t.Context(), i.Name)
			if err := syscall.Kill(pid, 0); err != nil {
				t.Fatal("stopped an unverified process", err)
			}
			if tc.offset != 0 {
				if down != nil || destroy != nil {
					t.Fatalf("unrelated allocation blocked cleanup: down=%v destroy=%v", down, destroy)
				}
				if _, err := os.Stat(m.Dir(i.Name)); !os.IsNotExist(err) {
					t.Fatalf("temporary directory remained: %v", err)
				}
				return
			}
			for op, err := range map[string]error{"down": down, "destroy": destroy} {
				if err == nil || !strings.Contains(err.Error(), "PID "+strconv.Itoa(pid)) || !strings.Contains(err.Error(), "stop") {
					t.Errorf("%s did not report the blocking service: %v", op, err)
				}
			}
			if _, err := os.Stat(filepath.Join(m.Root, "stopped")); !os.IsNotExist(err) {
				t.Errorf("stopped Fabric despite a running service: %v", err)
			}
			if got, err := m.Load(i.Name); err != nil || got != i {
				t.Errorf("lost temporary allocation: %+v, %v", got, err)
			}
			if data, err := os.ReadFile(volume); err != nil || string(data) != row {
				t.Errorf("lost volume: %q, %v", data, err)
			}
		})
	}
}

func TestManagedServiceRequiresWorkspaceBinary(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i := Instance{Name: "demo", Workspace: m.home().ID(), CreatedAt: time.Now().UTC()}
	cmd := m.home().ServiceCommand(i.Name, i.AllocationID())
	cmd.Path = filepath.Join(m.Root, "alternate build", "grad")
	cmd.Args[0] = cmd.Path
	pid := serveChild(t, m, cmd)
	if _, err := m.home().ServicePID(t.Context(), i.Name, ""); err == nil || !strings.Contains(err.Error(), "PID "+strconv.Itoa(pid)) {
		t.Fatalf("unverified executable for this workspace: %v", err)
	}
}

func TestServiceOwnershipInCLocale(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	for _, tc := range []struct {
		name                              string
		reset, otherPath, otherAllocation bool
	}{
		{name: "down"},
		{name: "reset", reset: true},
		{name: "reset with different path", reset: true, otherPath: true},
		{name: "down with different allocation", otherAllocation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Manager{Root: filepath.Join(t.TempDir(), "中文 工作区")}
			i, err := m.reserve(t.Context(), "demo", false)
			if err != nil {
				t.Fatal(err)
			}
			i = markDeployed(t, m, i)
			emptyDocker(t)
			putScript(t, filepath.Join(m.Root, "infra/fabric/network.sh"), "exit 0")
			child := i
			if tc.otherAllocation {
				child.CreatedAt = child.CreatedAt.Add(time.Minute)
			}
			cmd := m.home().ServiceCommand(child.Name, child.AllocationID())
			if tc.otherPath {
				cmd.Path = filepath.Join(m.Root, "其他", "grad")
				cmd.Args[0] = cmd.Path
			}
			pid := serveChild(t, m, cmd)
			if tc.reset {
				err = m.home().Reset(t.Context())
			} else {
				err = m.Down(t.Context(), i.Name)
			}
			if tc.otherPath {
				if err == nil || !strings.Contains(err.Error(), "PID "+strconv.Itoa(pid)) {
					t.Fatalf("expected executable mismatch, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tc.otherPath || tc.otherAllocation {
				if err := syscall.Kill(pid, 0); err != nil {
					t.Fatalf("stopped unrelated child: %v", err)
				}
				if got, err := m.Load(i.Name); err != nil || got != i {
					t.Fatalf("changed allocation: %+v, %v", got, err)
				}
			} else if _, err := os.Stat(filepath.Join(m.Root, "receipt")); err != nil {
				t.Fatalf("did not await managed service exit: %v", err)
			}
		})
	}
}

func TestResetDiscoversManagedServiceAndIgnoresReusedPID(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	pid := managedChild(t, m, i)
	if got, err := m.servicePID(t.Context(), i); err != nil || got != pid {
		t.Fatalf("missing PID file: %d %v", got, err)
	}
	other := exec.Command("sleep", "30")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { other.Process.Kill(); other.Wait() }()
	if err := os.WriteFile(filepath.Join(m.Dir(i.Name), "serve.pid"), []byte(strconv.Itoa(other.Process.Pid)), 0600); err != nil {
		t.Fatal(err)
	}
	emptyDocker(t)
	if err := m.home().Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "receipt")); err != nil {
		t.Fatal("did not await service exit", err)
	}
	if err := other.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatal("unrelated process stopped", err)
	}
}
