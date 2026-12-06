package lifecycle

import (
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

	"grad/internal/protocol"
	"grad/internal/service"
)

func TestAllocationAndIdempotentMetadata(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	first, err := manager.reserve("demo", false)
	if err != nil {
		t.Fatal(err)
	}
	again, err := manager.reserve("demo", false)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("reopen = %+v %v", again, err)
	}
	second, err := manager.reserve("verify-demo", true)
	if err != nil || !second.Ephemeral || first.FabricBase == second.FabricBase || first.HTTPBase == second.HTTPBase {
		t.Fatalf("second = %+v %v", second, err)
	}
	third, err := manager.reserve("verify-other", true)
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
		resolver := service.LocalDIDs{Ports: instance.Ports()}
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
	for _, value := range []string{"COMPOSE_PROJECT_NAME=grad-verify-demo\n", "GRAD_INSTANCE=verify-demo\n", "GRAD_EPHEMERAL=true\n", "GRAD_PACKAGE_ID=shared:abc\n"} {
		if !strings.Contains(string(raw), value) {
			t.Errorf("missing %q from network configuration", value)
		}
	}
}
func TestReadinessChecksConsoleOnlyForPersistentInstances(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve("readiness", false)
	if err != nil {
		t.Fatal(err)
	}
	listen := func(port int, name string) {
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
			w.Header().Set("X-Grad-Instance", name)
			w.WriteHeader(http.StatusOK)
		})}
		t.Cleanup(func() {
			server.Close()
			ln.Close()
		})
		go server.Serve(ln)
	}
	for _, port := range instance.Ports() {
		listen(port, instance.Name)
	}
	if manager.ready(t.Context(), instance) {
		t.Fatal("persistent instance ready without its console")
	}
	temporary := instance
	temporary.Ephemeral = true
	if !manager.ready(t.Context(), temporary) {
		t.Fatal("temporary instance requires a console")
	}
	listen(instance.ConsolePort(), "another-instance")
	if manager.ready(t.Context(), instance) {
		t.Fatal("persistent instance accepted another instance's console")
	}
}

func TestExternalPortAndClientRendering(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	free, err := freeRange(port, 1, nil)
	if err != nil || free == port {
		t.Fatalf("assigned port = %d %v", free, err)
	}
	app := App{Instance: Instance{HTTPBase: 18100}}
	mcp := app.mcpConfig(tokens{"A1": "one", "B1": "two", "B2": "three"})
	if mcp.Servers["grad-b2"].URL != "http://127.0.0.1:18102/mcp" ||
		mcp.Servers["grad-b2"].Headers["Authorization"] != "Bearer three" {
		t.Fatal("B2 client configuration is incorrect")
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
	old, err := manager.lockInstance("rebuild")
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
	current, err := manager.lockInstance("rebuild")
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if matched, err := lockCurrentFile(waiter); err != nil || matched {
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
			lock, err := manager.lockInstance("rebuild")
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
	if _, err := manager.reserve("demo", false); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.reserve("verify-live", true); err != nil {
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
	seed("containers", "c-demo demo false running\nc-live verify-live true exited\nc-orphan verify-orphan true exited\n")
	seed("networks", "n-demo demo false network\nn-live verify-live true network\n")
	seed("volumes", "v-demo demo false volume\nv-live verify-live true volume\nv-orphan verify-orphan true volume\n")

	binDir := t.TempDir()
	script := `#!/bin/sh
set -eu
state="$FAKE_DOCKER_STATE"
log="$state/calls.log"
printf '%s\n' "$*" >> "$log"

filter_instance=""
for arg in "$@"; do
  case "$arg" in
    label=io.grad.instance=*) filter_instance="${arg#label=io.grad.instance=}" ;;
  esac
done

list_file() {
  file="$state/$1"
  mode="$2"
  while IFS=' ' read -r id inst eph st; do
    [ -n "$id" ] || continue
    if [ -n "$filter_instance" ] && [ "$inst" != "$filter_instance" ]; then
      continue
    fi
    if [ "$mode" = "id" ]; then
      printf '%s\n' "$id"
    else
      printf '%s %s %s\n' "$inst" "$eph" "$st"
    fi
  done < "$file"
}

remove_ids() {
  file="$state/$1"
  shift
  tmp="$file.tmp"
  : > "$tmp"
  while IFS=' ' read -r id inst eph st; do
    [ -n "$id" ] || continue
    drop=0
    for target in "$@"; do
      if [ "$id" = "$target" ]; then
        drop=1
        break
      fi
    done
    if [ "$drop" -eq 0 ]; then
      printf '%s %s %s %s\n' "$id" "$inst" "$eph" "$st" >> "$tmp"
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

	ctx := t.Context()
	rows, err := manager.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantBefore := []Status{
		{Name: "demo", Ephemeral: false, State: "stopped", Containers: 1},
		{Name: "verify-live", Ephemeral: true, State: "stopped", Containers: 1},
		{Name: "verify-orphan", Ephemeral: true, State: "orphaned", Containers: 1},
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
	wantAfterEphemeral := []Status{{Name: "demo", Ephemeral: false, State: "stopped", Containers: 1}}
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
	if _, err := os.Stat(manager.Dir("demo")); !os.IsNotExist(err) {
		t.Fatalf("demo directory remained after full clean: %v", err)
	}
}
