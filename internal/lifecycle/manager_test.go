package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"

	"golang.org/x/sys/unix"
)

func TestAllocationAndIdempotentMetadata(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	first, err := manager.reserve(t.Context(), "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	again, err := manager.Load("demo")
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("reopen = %+v %v", again, err)
	}
	second, err := manager.reserve(t.Context(), "verify-demo", true)
	if err != nil || !second.Ephemeral || first.FabricBase == second.FabricBase || first.HTTPBase == second.HTTPBase {
		t.Fatalf("second = %+v %v", second, err)
	}
	third, err := manager.reserve(t.Context(), "verify-other", true)
	if err != nil || second.FabricBase == third.FabricBase || second.HTTPBase == third.HTTPBase {
		t.Fatalf("third = %+v %v", third, err)
	}
	for _, instances := range [][2]Instance{{first, second}, {first, third}, {second, third}} {
		left, right := instances[0], instances[1]
		if left.HTTPBase <= right.ConsolePort() && right.HTTPBase <= left.ConsolePort() {
			t.Fatalf("reserved HTTP ranges overlap: %+v, %+v", left, right)
		}
	}
	for _, instance := range []Instance{first, second, third} {
		if len(instance.Ports()) != 4 || instance.ConsolePort() != instance.HTTPBase+4 {
			t.Fatalf("incorrect protocol or console ports: %+v", instance)
		}
		resolver := procurement.LocalDIDs{Ports: instance.Ports()}
		did := "did:web:127.0.0.1%3A" + strconv.Itoa(instance.ConsolePort())
		if _, err := resolver.ResolveDID(t.Context(), did); protocol.CodeOf(err) != protocol.Unauthorized {
			t.Fatalf("LocalDIDs accepted a console port: %v", err)
		}
	}
	if err := manager.networkEnv(second, "shared:abc"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(manager.Dir(second.Name), "network.env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{
		"COMPOSE_PROJECT_NAME=grad-" + second.Workspace + "-" + second.AllocationID()[:12] + "-verify-demo\n",
		"GRAD_WORKSPACE=" + second.Workspace + "\n", "GRAD_ALLOCATION=" + second.AllocationID() + "\n",
		"GRAD_INSTANCE=verify-demo\n", "GRAD_EPHEMERAL=true\n", "GRAD_PACKAGE_ID=shared:abc\n",
	} {
		if !strings.Contains(string(raw), value) {
			t.Errorf("missing %q from network configuration", value)
		}
	}
}
func TestMissingMetadataNeverClaimsExistingDirectory(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	wallet := filepath.Join(manager.Dir("interrupted"), "data", "b.db")
	if err := os.MkdirAll(filepath.Dir(wallet), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wallet, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, temporary := range []bool{true, false} {
		if _, created, err := manager.Up(t.Context(), "interrupted", temporary, false); created || !errors.Is(err, os.ErrExist) {
			t.Fatalf("created=%t, err=%v", created, err)
		}
		if _, err := manager.Load("interrupted"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected metadata: %v", err)
		}
		if raw, err := os.ReadFile(wallet); err != nil || string(raw) != "existing" {
			t.Fatalf("existing wallet changed: %v", err)
		}
	}
}

func TestFailedRestartKeepsExistingAllocation(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	original, err := manager.reserve(t.Context(), "retained", true)
	if err != nil {
		t.Fatal(err)
	}
	emptyDocker(t)
	// This temporary root has no Fabric scripts, so Up fails after loading the instance.
	reopened, created, err := manager.Up(t.Context(), original.Name, false, false)
	if err == nil || created || !reopened.CreatedAt.Equal(original.CreatedAt) {
		t.Fatalf("restart ownership: created=%t err=%v", created, err)
	}
	stale := original
	stale.CreatedAt = original.CreatedAt.Add(-time.Minute)
	if err := manager.DestroyCreated(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	if kept, err := manager.Load(original.Name); err != nil || !kept.CreatedAt.Equal(original.CreatedAt) {
		t.Fatalf("stale cleanup affected the current allocation: %v", err)
	}
}

func TestCleanupRechecksAllocationUnderLock(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	current, err := manager.reserve(t.Context(), "retained", false)
	if err != nil {
		t.Fatal(err)
	}
	emptyDocker(t)
	for _, seen := range []Status{{}, {allocation: protocol.DigestBytes([]byte("old"))}, {allocation: current.AllocationID()}} {
		if err := manager.destroy(t.Context(), current.Name, &seen, true); err != nil {
			t.Fatal(err)
		}
		if kept, err := manager.Load(current.Name); err != nil || kept.Ephemeral || !kept.CreatedAt.Equal(current.CreatedAt) {
			t.Fatalf("persistent allocation changed: %+v, %v", kept, err)
		}
	}
}

func TestUnownedInstanceMetadataIsPreserved(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "legacy", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.issueTokens(t.Context(), instance); err != nil {
		t.Fatal(err)
	}
	instance.Workspace = ""
	if err := writeJSON(filepath.Join(manager.Dir(instance.Name), "instance.json"), instance); err != nil {
		t.Fatal(err)
	}
	if app, err := manager.Open(t.Context(), instance); err == nil {
		app.Close()
		t.Fatal("opened unowned instance")
	}
	if err := manager.issueTokens(t.Context(), instance); err == nil {
		t.Fatal("published unowned tokens")
	}
	if _, _, err := manager.Up(t.Context(), instance.Name, false, false); err == nil {
		t.Fatal("started an instance without workspace ownership")
	}
	if err := manager.Down(t.Context(), instance.Name); err == nil {
		t.Fatal("stopped an instance without workspace ownership")
	}
	if err := manager.Destroy(t.Context(), instance.Name); err == nil {
		t.Fatal("destroyed an instance without workspace ownership")
	}
	if saved, err := manager.Load(instance.Name); err != nil || saved.Workspace != "" {
		t.Fatalf("unowned metadata changed: %+v, %v", saved, err)
	}
}

func TestFaultProbeRejectsStaleAllocation(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "replacement", true)
	if err != nil {
		t.Fatal(err)
	}
	instance.CreatedAt = instance.CreatedAt.Add(-time.Minute)
	err = manager.WithFaultProbe(t.Context(), instance, nil)
	if err == nil || !strings.Contains(err.Error(), "allocation changed") {
		t.Fatalf("stale fault probe: %v", err)
	}
}

func TestStopWaitsForOrderAndHTTPDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		receipt := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- (Instance{}).serveDomains(ctx, func(ctx context.Context, domain string) error {
				<-ctx.Done()
				if domain == "B" {
					time.Sleep(12 * time.Second)
					close(receipt)
				} else {
					select {
					case <-receipt:
					default:
						t.Errorf("%s stopped before B got its order receipt", domain)
					}
				}
				time.Sleep(5 * time.Second) // Active HTTP requests drain after the runner.
				return nil
			})
		}()
		synctest.Wait()
		stop()
		err := waitServiceExit(t.Context(), func(context.Context) (bool, error) {
			select {
			case err := <-done:
				return false, err
			default:
				return true, nil
			}
		})
		if err != nil {
			t.Errorf("manager abandoned the draining service: %v", err)
			<-done
		}
	})
}

func TestDomainFailureStopsPeers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("gateway unavailable")
		err := (Instance{}).serveDomains(t.Context(), func(ctx context.Context, domain string) error {
			if domain == "C" {
				return failure
			}
			<-ctx.Done()
			return nil
		})
		if !errors.Is(err, failure) {
			t.Fatalf("domain failure: %v", err)
		}
	})
}

func TestStopPreservesPIDWhenInspectionFails(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "retained", false)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(manager.Dir(instance.Name), "serve.pid")
	pid := []byte(strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(path, pid, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := manager.stopService(ctx, instance); !errors.Is(err, context.Canceled) {
		t.Fatalf("stop returned %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if err := manager.stopService(t.Context(), instance); err == nil {
		t.Fatal("stop accepted a missing ps binary")
	}
	if saved, err := os.ReadFile(path); err != nil || string(saved) != string(pid) {
		t.Fatalf("PID file changed: %q, %v", saved, err)
	}
}

func TestLifecycleRejectsActiveForegroundDomains(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "foreground", false)
	if err != nil {
		t.Fatal(err)
	}
	foreground, err := manager.foregroundLock(instance, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { foreground.Close() })
	other, err := manager.foregroundLock(instance, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
	_, _, upgradeErr := manager.Up(t.Context(), instance.Name, false, true)
	for _, err := range []error{upgradeErr, manager.Down(t.Context(), instance.Name), manager.Destroy(t.Context(), instance.Name)} {
		if err == nil || !strings.Contains(err.Error(), "stop foreground domain processes") {
			t.Fatalf("lifecycle action passed foreground guard: %v", err)
		}
	}
	if _, err := manager.Load(instance.Name); err != nil {
		t.Fatalf("active instance metadata disappeared: %v", err)
	}
	if err := foreground.Close(); err != nil {
		t.Fatal(err)
	}
	if err := manager.requireNoForeground(instance); err != nil {
		t.Fatalf("foreground guard remained after process exit: %v", err)
	}
}

func TestChaincodeChangeRequiresExplicitUpdate(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "retained", false)
	if err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(manager.Root, "build")
	if err := os.Mkdir(build, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		binary  string
		upgrade bool
		want    string
	}{{"old", false, "old"}, {"new", false, "old"}, {"new", true, "new"}} {
		if err := os.WriteFile(filepath.Join(build, "authregistry"), []byte(step.binary), 0o700); err != nil {
			t.Fatal(err)
		}
		err := manager.stageChaincodeBinary(instance, step.upgrade)
		if (err != nil) != (step.binary != step.want) {
			t.Fatalf("unexpected staging result for %+v: %v", step, err)
		}
		saved, err := os.ReadFile(filepath.Join(manager.Dir(instance.Name), "registry", "authregistry"))
		if err != nil || string(saved) != step.want {
			t.Fatalf("deployed binary = %q, %v", saved, err)
		}
	}
	instance.RootPending = false
	path := filepath.Join(manager.Dir(instance.Name), "registry", "authregistry")
	for _, damage := range []func() error{
		func() error { return os.Chmod(path, 0o644) },
		func() error { return os.Remove(path) },
	} {
		if err := damage(); err != nil {
			t.Fatal(err)
		}
		if err := manager.stageChaincodeBinary(instance, false); err == nil || !strings.Contains(err.Error(), "--upgrade-chaincode") {
			t.Fatalf("silently replaced damaged binary: %v", err)
		}
		if err := manager.stageChaincodeBinary(instance, true); err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("unusable binary after upgrade: %v %v", info, err)
		}
	}
}

func healthListener(t *testing.T, instance Instance) func(int, string) {
	return func(port int, allocation string) {
		t.Helper()
		ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/health" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Grad-Instance", instance.Name)
			w.Header().Set("X-Grad-Allocation", allocation)
			w.WriteHeader(http.StatusOK)
		})}
		t.Cleanup(func() {
			server.Close()
			ln.Close()
		})
		go server.Serve(ln)
	}
}

func TestReadinessChecksConsoleOnlyForPersistentInstances(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "readiness", false)
	if err != nil {
		t.Fatal(err)
	}
	listen := healthListener(t, instance)
	for _, port := range instance.Ports() {
		listen(port, instance.AllocationID())
	}
	if manager.ready(t.Context(), instance) {
		t.Fatal("persistent instance ready without its console")
	}
	temporary := instance
	temporary.Ephemeral = true
	if !manager.ready(t.Context(), temporary) {
		t.Fatal("temporary instance requires a console")
	}
	t.Run("recover existing service without overwriting its PID", func(t *testing.T) {
		bin := t.TempDir()
		ps := "#!/bin/sh\necho grad serve --name " + temporary.Name + " --allocation " + temporary.AllocationID() + "\n"
		if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(ps), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		path := filepath.Join(manager.Dir(instance.Name), "serve.pid")
		if err := os.WriteFile(path, []byte("12345"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := manager.startService(t.Context(), temporary); err != nil {
			t.Fatal(err)
		}
		if saved, err := os.ReadFile(path); err != nil || string(saved) != "12345" {
			t.Fatalf("PID changed: %q %v", saved, err)
		}
	})
	foreign := instance
	foreign.Workspace = "other-workspace"
	listen(instance.ConsolePort(), foreign.AllocationID())
	if manager.ready(t.Context(), instance) {
		t.Fatal("persistent instance accepted another instance's console")
	}
}

func TestOpenRequiresReadyPersistentAllocation(t *testing.T) {
	var log bytes.Buffer
	m := Manager{Root: t.TempDir(), Progress: &log}
	ctx := t.Context()
	i, err := m.reserve(t.Context(), "demo-review", false)
	if err != nil {
		t.Fatal(err)
	}
	i, app := provisionTestRoot(t, m, i)
	if err := m.issueTokens(t.Context(), i); err != nil {
		t.Fatal(err)
	}
	expected, err := app.ConsoleURL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the same root and service reuse checks as a real second up.
	bin := filepath.Join(m.Root, "build")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for file, content := range map[string]string{
		"authregistry": "test",
		"docker":       "#!/bin/sh\necho peer-a peer-b peer-c orderer-a orderer-b orderer-c orderer-d chaincode\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, file), []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.stageChaincodeBinary(i, true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	listen := healthListener(t, i)
	for _, port := range i.Ports() {
		listen(port, i.AllocationID())
	}
	calls := 0
	open := func(_ context.Context, address string) error {
		calls++
		if address != expected {
			t.Fatal("unexpected browser target")
		}
		if calls == 2 {
			return errors.New(address)
		}
		return nil
	}
	m.OpenBrowser = open
	if err := m.openConsole(ctx, i); err == nil || calls != 0 {
		t.Fatal("handed off an unready console")
	}
	listen(i.ConsolePort(), i.AllocationID())
	for attempt := range 3 {
		m.OpenBrowser = nil
		if attempt != 0 {
			m.OpenBrowser = open
		}
		current, created, err := m.Up(ctx, i.Name, false, false)
		if err != nil || created || current != i || calls != attempt {
			t.Fatalf("up %d: created=%v calls=%d err=%v", attempt, created, calls, err)
		}
	}
	if strings.Contains(log.String(), "#operator=") || !strings.Contains(log.String(), "grad console --name "+i.Name) {
		t.Fatal("browser failure should provide only a manual command")
	}
	stale := i
	stale.CreatedAt = i.CreatedAt.Add(time.Second)
	if err := writeJSON(filepath.Join(m.Dir(i.Name), "instance.json"), stale); err != nil {
		t.Fatal(err)
	}
	if err := m.openConsole(ctx, i); err == nil || calls != 2 {
		t.Fatal("handed off a session after reallocation")
	}
	temp, err := m.reserve(t.Context(), "existing-temp", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, created, err := m.Up(ctx, temp.Name, false, false); err == nil || !strings.Contains(err.Error(), "--open") || created || calls != 2 {
		t.Fatalf("existing temporary allocation: created=%v err=%v", created, err)
	}
}

func TestExternalPortAndChaincodePackage(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	free, err := freeRange(t.Context(), port, 1, nil)
	if err != nil || free == port {
		t.Fatalf("assigned port = %d %v", free, err)
	}
	id, _, err := chaincodePackage()
	if err != nil {
		t.Fatal(err)
	}
	repeated, _, err := chaincodePackage()
	if err != nil || id != repeated {
		t.Fatalf("non-deterministic package %s %s %v", id, repeated, err)
	}
}

func TestInstanceLockRejectsRetiredInode(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	old, err := manager.lockInstance(t.Context(), "rebuild")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	waiter, err := os.OpenFile(old.Name(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	if err := os.Remove(old.Name()); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := manager.lockInstance(t.Context(), "rebuild")
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if matched, err := lockCurrentFile(t.Context(), waiter); err != nil || matched {
		t.Fatalf("retired inode check = %v, %v", matched, err)
	}
}

func TestInstanceLockSerializesConcurrentRebuild(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	var active atomic.Int32
	var workers sync.WaitGroup
	start := make(chan struct{})
	for range 20 {
		workers.Go(func() {
			<-start
			lock, err := manager.lockInstance(t.Context(), "rebuild")
			if err != nil {
				t.Error(err)
				return
			}
			defer lock.Close()
			if active.Add(1) != 1 {
				t.Error("concurrent critical sections for the same instance")
			}
			runtime.Gosched()
			active.Add(-1)
			// Mirror Destroy's final step to exercise waiters across inode changes.
			if err := os.Remove(lock.Name()); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	workers.Wait()
	if _, err := os.Stat(filepath.Join(manager.Root, ".local", "locks", "instance-rebuild")); !os.IsNotExist(err) {
		t.Fatalf("instance lock remained after concurrent cleanup: %v", err)
	}
}

func TestListAndCleanEphemeralResources(t *testing.T) {
	root := t.TempDir()
	manager := Manager{Root: root}
	demo, err := manager.reserve(t.Context(), "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	live, err := manager.reserve(t.Context(), "verify-live", true)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate Docker resources across persistent, ephemeral and orphaned instances.
	stateDir := t.TempDir()
	seed := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	demoOwner := demo.Workspace + " " + demo.AllocationID()
	liveOwner := live.Workspace + " " + live.AllocationID()
	orphanID := strings.Repeat("f", 64)
	orphanOwner := manager.workspace() + " " + orphanID
	seed("containers", "c-demo demo false running "+demoOwner+"\nc-live verify-live true exited "+liveOwner+"\nc-stale demo true exited "+orphanOwner+"\nc-orphan verify-orphan true exited "+orphanOwner+"\nc-foreign demo true running foreign foreign-allocation\n")
	seed("networks", "n-demo demo false network "+demoOwner+"\nn-live verify-live true network "+liveOwner+"\n")
	seed("volumes", "v-demo demo false volume "+demoOwner+"\nv-live verify-live true volume "+liveOwner+"\nv-orphan verify-orphan true volume "+orphanOwner+"\nv-foreign verify-orphan true volume foreign foreign-allocation\n")

	fakeDocker(t, stateDir)
	// Even when a diagnostic happens to name another resource it must
	// never be passed to rm, including when the actual result is empty.
	t.Setenv("DOCKER_DIAGNOSTIC", "warning c-foreign v-foreign")

	ctx := t.Context()
	rows, err := manager.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantBefore := []Status{
		{Name: "demo", Ephemeral: false, State: "stopped", Containers: 1, RunningContainers: 1, allocation: demo.AllocationID()},
		{Name: "demo", Ephemeral: true, State: "orphaned", Containers: 1, allocation: orphanID},
		{Name: "verify-live", Ephemeral: true, State: "stopped", Containers: 1, allocation: live.AllocationID()},
		{Name: "verify-orphan", Ephemeral: true, State: "orphaned", Containers: 1, allocation: orphanID},
	}
	if !reflect.DeepEqual(rows, wantBefore) {
		t.Fatalf("list before clean = %+v, want %+v", rows, wantBefore)
	}

	if err := manager.Clean(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(manager.Dir("demo")); err != nil {
		t.Fatalf("persistent demo directory removed: %v", err)
	}
	if _, err := os.Stat(manager.Dir("verify-live")); !os.IsNotExist(err) {
		t.Fatalf("ephemeral directory remained: %v", err)
	}
	for _, name := range []string{"verify-live", "verify-orphan"} {
		if _, err := os.Stat(filepath.Join(root, ".local", "locks", "instance-"+name)); !os.IsNotExist(err) {
			t.Fatalf("%s lock remained after cleanup: %v", name, err)
		}
	}
	rows, err = manager.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantAfterEphemeral := []Status{{Name: "demo", Ephemeral: false, State: "stopped", Containers: 1, RunningContainers: 1, allocation: demo.AllocationID()}}
	if !reflect.DeepEqual(rows, wantAfterEphemeral) {
		t.Fatalf("list after ephemeral clean = %+v, want %+v", rows, wantAfterEphemeral)
	}

	if err := manager.Clean(ctx, true); err != nil {
		t.Fatal(err)
	}
	rows, err = manager.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("list after full clean = %+v", rows)
	}
	if data, err := os.ReadFile(filepath.Join(stateDir, "calls.log")); err != nil || strings.Contains(string(data), "warning") {
		t.Fatalf("diagnostic leaked into command: %q %v", data, err)
	}
	if _, err := os.Stat(manager.Dir("demo")); !os.IsNotExist(err) {
		t.Fatalf("demo directory remained after full clean: %v", err)
	}
	for _, file := range []string{"containers", "volumes"} {
		raw, err := os.ReadFile(filepath.Join(stateDir, file))
		if err != nil || !strings.Contains(string(raw), "foreign") {
			t.Fatalf("foreign %s removed: %q, %v", file, raw, err)
		}
	}
}

func emptyDocker(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	for _, file := range []string{"containers", "networks", "volumes"} {
		if err := os.WriteFile(filepath.Join(state, file), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fakeDocker(t, state)
	return state
}

func fakeDocker(t *testing.T, stateDir string) {
	t.Helper()
	binDir := t.TempDir()
	script := `#!/bin/sh
set -eu
state="$FAKE_DOCKER_STATE"
log="$state/calls.log"
printf '%s\n' "$*" >> "$log"
echo "${DOCKER_DIAGNOSTIC:-}" >&2

filter_instance=""
filter_workspace=""
filter_temporary=""
filter_allocation=""
for arg in "$@"; do
  case "$arg" in
    label=io.grad.instance=*) filter_instance="${arg#label=io.grad.instance=}" ;;
    label=io.grad.workspace=*) filter_workspace="${arg#label=io.grad.workspace=}" ;;
    label=io.grad.ephemeral=*) filter_temporary="${arg#label=io.grad.ephemeral=}" ;;
    label=io.grad.allocation=*) filter_allocation="${arg#label=io.grad.allocation=}" ;;
  esac
done

list_file() {
  file="$state/$1"
  mode="$2"
  while IFS=' ' read -r id inst eph st workspace allocation; do
    [ -n "$id" ] || continue
    if [ -n "$filter_instance" ] && [ "$inst" != "$filter_instance" ]; then
      continue
    fi
    [ -z "$filter_workspace" ] || [ "$workspace" = "$filter_workspace" ] || continue
    [ -z "$filter_temporary" ] || [ "$eph" = "$filter_temporary" ] || continue
    [ -z "$filter_allocation" ] || [ "$allocation" = "$filter_allocation" ] || continue
    if [ "$mode" = "id" ]; then
      printf '%s\n' "$id"
    else
      printf '%s %s %s %s\n' "$inst" "$eph" "$st" "$allocation"
    fi
  done < "$file"
}

remove_ids() {
  file="$state/$1"
  shift
  tmp="$file.tmp"
  : > "$tmp"
  while IFS=' ' read -r id inst eph st workspace allocation; do
    [ -n "$id" ] || continue
    drop=0
    for target in "$@"; do
      if [ "$id" = "$target" ]; then
        drop=1
        break
      fi
    done
    if [ "$drop" -eq 0 ]; then
      printf '%s %s %s %s %s %s\n' "$id" "$inst" "$eph" "$st" "$workspace" "$allocation" >> "$tmp"
    fi
  done < "$file"
  mv "$tmp" "$file"
}

case "$1" in
  ps)
    case "$*" in
      *-aq*) list_file containers id ;;
      *) list_file containers format ;;
    esac
    ;;
  rm)
    shift
    [ "${1:-}" = "-f" ] && shift
    remove_ids containers "$@"
    ;;
  network)
    shift
    case "$1" in
      ls)
        case "$*" in
          *-q*) list_file networks id ;;
          *) list_file networks format ;;
        esac
        ;;
      rm)
        shift
        remove_ids networks "$@"
        ;;
    esac
    ;;
  volume)
    shift
    case "$1" in
      ls)
        case "$*" in
          *-q*) list_file volumes id ;;
          *) list_file volumes format ;;
        esac
        ;;
      rm)
        shift
        remove_ids volumes "$@"
        ;;
    esac
    ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_DOCKER_STATE", stateDir)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestDestroyRequiresAnIdentifiableAllocation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "lost", true)
	if err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	fakeDocker(t, state)
	seed := func(file, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(state, file), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	seed("containers", "")
	seed("networks", "")
	first := "ledger lost true volume " + i.Workspace + " " + i.AllocationID() + "\n"
	both := first + "older lost true volume " + i.Workspace + " " + protocol.DigestBytes([]byte("other")) + "\n"
	seed("volumes", both)
	check := func(want string) {
		t.Helper()
		if data, err := os.ReadFile(filepath.Join(state, "volumes")); err != nil || string(data) != want {
			t.Fatalf("volumes = %q, want %q, err=%v", data, want, err)
		}
	}
	if err := os.Remove(filepath.Join(m.Dir(i.Name), "instance.json")); err != nil {
		t.Fatal(err)
	}
	guard, err := m.foregroundLock(i, unix.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Close()
	ctx := t.Context()
	if err := m.Destroy(ctx, i.Name); err == nil {
		t.Fatal("destroy accepted a damaged directory with a foreground process")
	}
	check(both)
	guard.Close()
	if err := m.Clean(ctx, false); err == nil {
		t.Fatal("clean treated a damaged directory as an orphan")
	}
	check(both)
	// An interrupted first deployment may have no Docker resources at all.
	seed("volumes", "")
	rows, err := m.List(ctx)
	if err != nil || len(rows) != 1 || rows[0].Name != i.Name || rows[0].State != "missing-metadata" {
		t.Fatalf("damaged directory inventory = %+v, err=%v", rows, err)
	}
	for _, all := range []bool{false, true} {
		if err := m.Clean(ctx, all); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "metadata") {
			t.Fatalf("clean(all=%t) missed a damaged directory: %v", all, err)
		}
		if _, err := os.Stat(m.Dir(i.Name)); err != nil {
			t.Fatalf("clean removed the damaged directory: %v", err)
		}
	}
	// A repair between discovery and locking must not turn into a deletion.
	if err := writeJSON(filepath.Join(m.Dir(i.Name), "instance.json"), i); err != nil {
		t.Fatal(err)
	}
	if err := m.destroy(ctx, i.Name, &rows[0], false); err != nil {
		t.Fatal(err)
	}
	if restored, err := m.Load(i.Name); err != nil || restored.AllocationID() != i.AllocationID() {
		t.Fatalf("lost restored allocation: %+v, %v", restored, err)
	}
	seed("volumes", both)
	if err := os.Rename(m.Dir(i.Name), filepath.Join(m.Root, "saved")); err != nil {
		t.Fatal(err)
	}
	if err := m.Destroy(ctx, i.Name); err == nil {
		t.Fatal("ambiguous detached allocations were accepted")
	}
	check(both)
	seed("volumes", first)
	if err := m.Destroy(ctx, i.Name); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := m.Destroy(ctx, i.Name); err != nil {
		t.Fatalf("repeated destroy: %v", err)
	}
}

func TestRosterIsBoundToTheAllocation(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name              string
		temporary, second bool
		want              procurement.Roster
	}{
		{"demo", false, true, procurement.SingleBuyer},
		{"temporary", true, false, procurement.SingleBuyer},
		{"pair", true, true, procurement.TwoBuyers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Manager{Root: root, SecondBuyer: tc.second}
			i, err := m.reserve(t.Context(), tc.name, tc.temporary)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.issueTokens(t.Context(), i); err != nil {
				t.Fatal(err)
			}
			restart := Manager{Root: root}
			loaded, err := restart.Load(tc.name)
			if err != nil || loaded.Roster != tc.want {
				t.Fatalf("roster = %v, err = %v", loaded.Roster, err)
			}
			client, err := restart.Open(t.Context(), loaded)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			for _, domain := range []string{"T", "A", "B", "C"} {
				for _, actor := range client.Scene.Actors(domain) {
					if fabricUsers[actor] == "" {
						t.Fatalf("missing signing identity for %s", actor)
					}
				}
			}
			_, err = client.Scene.WalletView(t.Context(), "B2")
			if (err == nil) != (tc.want == procurement.TwoBuyers) {
				t.Fatalf("operator roster differs for %s: %v", tc.name, err)
			}
		})
	}
}

func TestOldServiceAndWalletAreNotAdopted(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "old", false)
	if err != nil {
		t.Fatal(err)
	}
	i.Roster = 0
	i.RootPending = false
	if err := writeJSON(filepath.Join(m.Dir(i.Name), "instance.json"), i); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.Dir(i.Name), "tokens.env")
	if err := os.WriteFile(path, []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	listen := healthListener(t, i)
	for _, port := range i.Ports() {
		listen(port, i.AllocationID())
	}
	listen(i.ConsolePort(), i.AllocationID())
	if _, created, err := m.Up(t.Context(), i.Name, false, false); created || err == nil || !strings.Contains(err.Error(), "另选新实例名") {
		t.Fatalf("reused legacy allocation: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "legacy" {
		t.Fatalf("legacy credentials changed: %v", err)
	}
}

func TestCancelledOperationsDoNotClaimOrPublish(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "existing", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"instance-other", "allocation", "tokens-existing"} {
		t.Run(key, func(t *testing.T) {
			lock, err := m.lock(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			// Release even if a blocking implementation ignores cancellation.
			guard := time.AfterFunc(2*time.Second, func() { lock.Close() })
			defer guard.Stop()
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			if key == "tokens-existing" {
				err = m.issueTokens(ctx, i)
			} else {
				_, _, err = m.Up(ctx, "other", false, false)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("lock cancellation: %v", err)
			}
			if err := m.Down(ctx, "other"); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("already cancelled: %v", err)
			}
			for _, path := range []string{m.Dir("other"), filepath.Join(m.Dir(i.Name), "tokens.env")} {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected side effect: %s, %v", path, err)
				}
			}
		})
	}
}

func TestFreeRangeIncludesLastPort(t *testing.T) {
	for _, size := range []int{1, instanceFabricPorts} {
		start := 65536 - size
		// Do not require a well-known local port to be unused on this host.
		for p := start; p <= 65535; p++ {
			l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(p))
			if err != nil {
				t.Skipf("port %d unavailable: %v", p, err)
			}
			l.Close()
		}
		if got, err := freeRange(t.Context(), start, size, nil); err != nil || got != start {
			t.Fatalf("last range: %d %v", got, err)
		}
		if _, err := freeRange(t.Context(), start, size, map[int]bool{65535: true}); err == nil {
			t.Fatal("accepted an occupied or out-of-bounds range")
		}
	}
}
