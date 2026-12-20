package lifecycle

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"grad/internal/protocol"
)

func TestOnlyFreshAllocationCanCreateRoot(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "restore", false)
	if err != nil {
		t.Fatal(err)
	}
	if root, err := m.pinnedRoot(i); err != nil || root.DID != "" {
		t.Fatalf("initial root: %v", err)
	}
	// Closing the first-deployment window must survive losing both root files.
	i.RootPending = false
	if err := writeJSON(filepath.Join(m.Dir(i.Name), "instance.json"), i); err != nil {
		t.Fatal(err)
	}
	current, err := m.Load(i.Name)
	if err != nil || current.AllocationID() != i.AllocationID() {
		t.Fatalf("reload: %v", err)
	}
	if app, err := m.openDomain(t.Context(), current, "T"); err == nil || !strings.Contains(err.Error(), "restore T root from backup") {
		t.Fatalf("unanchored instance opened: %v %v", app, err)
	}
	if _, err := os.Stat(filepath.Join(m.Dir(i.Name), "data", "t.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created a replacement wallet: %v", err)
	}
}

func markDeployed(t *testing.T, m Manager, i Instance) Instance {
	t.Helper()
	i.RootPending = false
	if err := m.networkEnv(i, ""); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(m.Dir(i.Name), "instance.json"), i); err != nil {
		t.Fatal(err)
	}
	return i
}

func provisionTestRoot(t *testing.T, m Manager, i Instance) (Instance, *App) {
	t.Helper()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir := m.Dir(i.Name)
	// The gateway opens lazily. A local MSP fixture is enough to exercise
	// both startup paths against a real SQLite wallet, without a live peer.
	key, err := protocol.GenerateKey()
	check(err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1)}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	check(err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	check(err)
	write := func(path, kind string, der []byte) {
		t.Helper()
		check(os.MkdirAll(filepath.Dir(path), 0o700))
		check(os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600))
	}
	msp := filepath.Join(dir, "crypto/peerOrganizations/t.local/users/User1@t.local/msp")
	write(filepath.Join(msp, "signcerts/cert.pem"), "CERTIFICATE", cert)
	write(filepath.Join(msp, "keystore/key.pem"), "PRIVATE KEY", private)
	write(peerCA(dir, "c"), "CERTIFICATE", cert)
	app, err := m.openDomain(ctx, i, "T")
	check(err)
	t.Cleanup(func() { app.Close() })
	check(os.MkdirAll(filepath.Join(dir, "registry"), 0o700))
	path := filepath.Join(dir, "registry/root.json")
	check(writeJSON(path, app.Root))
	return markDeployed(t, m, i), app
}

func interruptedDemo(t *testing.T, m Manager) (Instance, protocol.Root) {
	t.Helper()
	ctx := t.Context()
	pending, err := m.reserve(ctx, "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	i, app := provisionTestRoot(t, m, pending)
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	dir := m.Dir(i.Name)
	putScript(t, filepath.Join(m.Root, "build/authregistry"), "test")
	putScript(t, filepath.Join(m.Root, "infra/fabric/tools.sh"), "exit 0")
	putScript(t, filepath.Join(m.Root, "infra/fabric/network.sh"), `[ "$1" = init ]`)
	if err := writeJSON(filepath.Join(dir, "instance.json"), pending); err != nil {
		t.Fatal(err)
	}
	return pending, app.Root
}

func TestInterruptedRootPublication(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	pending, root := interruptedDemo(t, m)
	ctx := t.Context()
	emptyDocker(t)
	// A crash between publishing the root and clearing the flag is recoverable.
	// Only Up may complete publication, and must reuse the original key.
	if err := m.ServeForeground(ctx, pending, "B"); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatal("served an incomplete deployment", err)
	}
	if _, _, err := m.Up(ctx, pending.Name, false); err == nil {
		t.Fatal("mock network should stop after init")
	}
	i, err := m.Load(pending.Name)
	if err != nil || i.RootPending || i.AllocationID() != pending.AllocationID() {
		t.Fatalf("did not finish publication: %+v %v", i, err)
	}
	if got, err := m.pinnedRoot(i); err != nil || got.PublicKey != root.PublicKey {
		t.Fatal("did not preserve original root", err)
	}
}

func TestStaleReservationCannotReplaceDemoRoot(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, _ := interruptedDemo(t, m)
	dir := m.Dir(i.Name)
	state := emptyDocker(t)
	volume := "ledger demo false volume " + i.Workspace + " " + i.AllocationID() + "\n"
	if err := os.WriteFile(filepath.Join(state, "volumes"), []byte(volume), 0600); err != nil {
		t.Fatal(err)
	}
	files := []string{"registry/root.json", "data/t.db"}
	for _, path := range files {
		if err := os.Rename(filepath.Join(dir, path), filepath.Join(m.Root, filepath.Base(path))); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := m.Up(t.Context(), i.Name, false); err == nil || !strings.Contains(err.Error(), "ledger") || !strings.Contains(err.Error(), "mise run clean") {
		t.Errorf("stale reservation: %v", err)
	}
	for _, path := range files {
		if _, err := os.Stat(filepath.Join(dir, path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("created replacement %s: %v", path, err)
		}
	}
}

func TestReservationRejectsDeploymentEvidence(t *testing.T) {
	for _, kind := range []string{
		"container", "network", "volume", "registry/package.id", "tokens.env", "network.env",
		"orderer-a.json", "orderer-b.info.log", "orderer-d.join.log", "peer-c.info.log", "peer-a.join.log",
		"data/a.db", "data/a.db-journal", "data/b.db-shm", "data/c.db-wal",
	} {
		t.Run(kind, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			ctx := t.Context()
			i, err := m.reserve(ctx, "retained", true)
			if err != nil {
				t.Fatal(err)
			}
			state := emptyDocker(t)
			path := filepath.Join(m.Dir(i.Name), kind)
			want := "preserve"
			conflict := "conflicts with " + kind
			switch kind {
			case "container", "network", "volume":
				path = filepath.Join(state, kind+"s")
				want = "original retained true " + kind + " " + i.Workspace + " " + i.AllocationID() + "\n"
				conflict = "Docker " + kind + "=original"
			case "network.env":
				want = i.networkConfig(packageLabel + ":" + strings.Repeat("a", 64))
				conflict = "network.env does not match"
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(want), 0600); err != nil {
				t.Fatal(err)
			}
			_, _, upErr := m.Up(ctx, i.Name, true)
			for op, err := range map[string]error{"up": upErr, "down": m.Down(ctx, i.Name), "destroy": m.Destroy(ctx, i.Name), "cleanup": m.DestroyCreated(ctx, i)} {
				if err == nil || !strings.Contains(err.Error(), conflict) {
					t.Errorf("%s failed to detect %s: %v", op, kind, err)
				}
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != want {
				t.Errorf("changed %s: %q %v", kind, data, err)
			}
			if got, err := m.Load(i.Name); err != nil || got != i {
				t.Errorf("reservation changed: %+v %v", got, err)
			}
		})
	}
}

func TestRootVerificationBeforeServiceReuse(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "root-check", true)
	check(err)
	i, app := provisionTestRoot(t, m, i)
	path := filepath.Join(m.Dir(i.Name), "registry/root.json")
	check(m.verifyRunningRoot(ctx, i))

	rejectMismatch := func() {
		t.Helper()
		if err := m.verifyRunningRoot(ctx, i); protocol.CodeOf(err) != protocol.StateConflict {
			t.Fatalf("warm start did not report a root mismatch: %v", err)
		}
		if cold, err := m.openDomain(ctx, i, "T"); protocol.CodeOf(err) != protocol.StateConflict {
			if cold != nil {
				cold.Close()
			}
			t.Fatalf("cold start did not report a root mismatch: %v", err)
		}
	}
	key, err := protocol.GenerateKey()
	check(err)
	other := app.Root
	other.PublicKey, err = protocol.EncodePublicKey(&key.PublicKey)
	check(err)
	check(writeJSON(path, other))
	rejectMismatch()
	check(writeJSON(path, app.Root))

	original, err := app.wallet.Material(ctx, "actor/T")
	check(err)
	var actor map[string]json.RawMessage
	check(json.Unmarshal(original, &actor))
	alternate, err := protocol.EncodePrivateKey(key)
	check(err)
	actor["privateKey"], err = json.Marshal(alternate)
	check(err)
	changed, err := json.Marshal(actor)
	check(err)
	check(app.wallet.PutMaterial(ctx, "actor/T", changed))
	rejectMismatch()
	check(app.wallet.PutMaterial(ctx, "actor/T", original))
	check(m.verifyRunningRoot(ctx, i))
}

func TestFabricRunningRequiresCompleteAllocation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "running", true)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	docker := `#!/bin/sh
case "$*" in
  *"status=running"*"label=io.grad.workspace=` + i.Workspace + `"*"label=io.grad.instance=` + i.Name + `"*"label=io.grad.allocation=` + i.AllocationID() + `"*) echo "$SERVICES" ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(docker), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	const all = "peer-a peer-b peer-c orderer-a orderer-b orderer-c orderer-d chaincode"
	for _, services := range []string{all, strings.ReplaceAll(all, "orderer-c orderer-d", "orderer-a orderer-b"),
		strings.ReplaceAll(all, "peer-b", ""), strings.ReplaceAll(all, "chaincode", "")} {
		t.Setenv("SERVICES", services)
		if ready, err := m.fabricRunning(t.Context(), i); err != nil || ready != (services == all) {
			t.Fatalf("services %q: ready=%t err=%v", services, ready, err)
		}
	}
}

// Exercise the real init wrapper with isolated commands that fail after the
// first file and require a fresh directory for the next attempt.
func TestInterruptedCryptogenDoesNotPublishPartialIdentity(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "crypto", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.networkEnv(i, ""); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(m.Root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script, err := os.ReadFile("../../infra/fabric/network.sh")
	if err != nil {
		t.Fatal(err)
	}
	write("infra/fabric/network.sh", string(script))
	write("infra/fabric/tools.sh", "exit 0")
	write("infra/fabric/channel.sh", "exit 0")
	bin := ".local/fabric-tools/3.1.5-" + runtime.GOOS + "-arm64/bin/"
	write(bin+"cryptogen", `#!/bin/sh
set -eu
dir=${3#--output=}
mkdir -p "$dir"
test ! -e "$dir/partial"
if [ "$FAIL_CRYPTO" = yes ]; then
    touch "$dir/partial"
    exit 1
fi
touch "$dir/complete"
`)
	write(bin+"configtxgen", `#!/bin/sh
set -eu
test -f "$FABRIC_CFG_PATH/crypto/complete"
touch "$FABRIC_CFG_PATH/genesis.tmp"
`)
	t.Setenv("FAIL_CRYPTO", "yes")
	if _, err := m.fabric(t.Context(), i, "init"); err == nil {
		t.Fatal("failed generation reported success")
	}
	if _, err := os.Stat(filepath.Join(m.Dir(i.Name), "crypto")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial crypto directory published: %v", err)
	}
	t.Setenv("FAIL_CRYPTO", "no")
	if _, err := m.fabric(t.Context(), i, "init"); err != nil {
		t.Fatal(err)
	}
}

func TestStopReservedAndDamagedAllocations(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	ctx := t.Context()
	i, _, err := m.Up(ctx, "reserved", true)
	if err == nil || !i.RootPending {
		t.Fatalf("expected initial build failure, got %v", err)
	}
	state := emptyDocker(t)
	if err := m.Down(ctx, i.Name); err != nil {
		t.Fatalf("unused reservation: %v", err)
	}
	i.RootPending = false
	path := filepath.Join(m.Dir(i.Name), "instance.json")
	if err := writeJSON(path, i); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, i.Name); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "network.env") {
		t.Fatalf("missing deployment: %v", err)
	}
	container := "id reserved true running " + i.Workspace + " " + i.AllocationID() + "\n"
	if err := os.WriteFile(filepath.Join(state, "containers"), []byte(container), 0o600); err != nil {
		t.Fatal(err)
	}
	invalid := i
	invalid.FabricBase = 65529
	oversize := i
	oversize.HTTPBase = 65532
	overlap := i
	overlap.HTTPBase = i.FabricBase + 7
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := strings.Replace(string(raw), "{", `{"ephemeral":true,`, 1)
	for _, data := range []any{invalid, oversize, overlap, "{", duplicate} {
		if text, ok := data.(string); ok {
			err = os.WriteFile(path, []byte(text), 0o600)
		} else {
			err = writeJSON(path, data)
		}
		if err != nil {
			t.Fatal(err)
		}
		rows, err := m.List(ctx)
		if err != nil || len(rows) != 1 || rows[0].State != InvalidMetadata || rows[0].RunningContainers != 1 {
			t.Fatalf("damaged allocation: %+v %v", rows, err)
		}
		if err := m.Destroy(ctx, i.Name); err == nil || !strings.Contains(err.Error(), "metadata") {
			t.Fatalf("undetected damage: %v", err)
		}
	}
	if _, err := m.reserve(ctx, "next", true); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, i.Name); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "foreground") {
		t.Fatalf("missing metadata: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(state, "containers")); err != nil || string(data) != container {
		t.Fatalf("damaged instance resources changed: %q %v", data, err)
	}
}

func TestStartupRejectsLinkedWalletDirectory(t *testing.T) {
	ctx := t.Context()
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(ctx, "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	putScript(t, filepath.Join(m.Root, "build/authregistry"), "test")
	if err := m.stageChaincodeBinary(i); err != nil {
		t.Fatal(err)
	}
	i = markDeployed(t, m, i)
	outside := t.TempDir()
	data := filepath.Join(m.Dir(i.Name), "data")
	if err := os.Symlink(outside, data); err != nil {
		t.Fatal(err)
	}

	_, _, upErr := m.Up(ctx, i.Name, false)
	for op, err := range map[string]error{
		"up": upErr, "foreground": m.ServeForeground(ctx, i, "A"), "managed": m.Serve(ctx, i, ""),
	} {
		if err == nil || !strings.Contains(err.Error(), data) {
			t.Errorf("%s did not report the linked wallet directory: %v", op, err)
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("external directory changed: %v %v", entries, err)
	}
}

func TestTemporaryOperationsRejectConflictingOwnership(t *testing.T) {
	for _, tc := range []struct {
		name, want                       string
		pending, noEnv, persistentVolume bool
	}{
		{name: "persistent configuration", want: "network.env"},
		{name: "interrupted deployment", want: "network.env", pending: true},
		{name: "missing configuration", want: "network.env", noEnv: true},
		{name: "persistent volume", want: "original", persistentVolume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			m := Manager{Root: t.TempDir()}
			i, err := m.reserve(ctx, "retained", false)
			if err != nil {
				t.Fatal(err)
			}
			state := emptyDocker(t)
			owner := i.Workspace + " " + i.AllocationID() + "\n"
			// A matching temporary container cannot override a conflicting volume.
			container := "peer retained true running " + owner
			if err := os.WriteFile(filepath.Join(state, "containers"), []byte(container), 0600); err != nil {
				t.Fatal(err)
			}
			i.RootPending = tc.pending
			if tc.persistentVolume {
				i.Ephemeral = true
				if err := os.WriteFile(filepath.Join(state, "volumes"), []byte("original retained false volume "+owner), 0600); err != nil {
					t.Fatal(err)
				}
			}
			original := i.networkConfig("")
			if !tc.noEnv {
				if err := m.networkEnv(i, ""); err != nil {
					t.Fatal(err)
				}
			}
			i.Ephemeral = true // A single damaged flag does not change the allocation ID.
			if err := writeJSON(filepath.Join(m.Dir(i.Name), "instance.json"), i); err != nil {
				t.Fatal(err)
			}
			pidFile := filepath.Join(m.Dir(i.Name), "serve.pid")
			if err := os.WriteFile(pidFile, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			putScript(t, filepath.Join(m.Root, "build/authregistry"), "test")
			bin := filepath.Join(m.Dir(i.Name), "registry/authregistry")
			putScript(t, bin, "test")
			if err := os.Chmod(bin, 0755); err != nil {
				t.Fatal(err)
			}
			_, _, upErr := m.Up(ctx, i.Name, true)
			for op, err := range map[string]error{
				"up": upErr, "foreground": m.ServeForeground(ctx, i, "B"), "down": m.Down(ctx, i.Name),
				"destroy": m.Destroy(ctx, i.Name), "cleanup": m.DestroyCreated(ctx, i),
			} {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s did not report %s: %v", op, tc.want, err)
				}
			}
			for _, name := range []string{"data/b.db", "foreground.lock"} {
				if _, err := os.Stat(filepath.Join(m.Dir(i.Name), name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("created %s: %v", name, err)
				}
			}
			if data, err := os.ReadFile(pidFile); err != nil || string(data) != "preserve" {
				t.Errorf("entered service shutdown: %q %v", data, err)
			}
			data, err := os.ReadFile(filepath.Join(m.Dir(i.Name), "network.env"))
			if tc.noEnv {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected deployment file: %v", err)
				}
			} else if err != nil || string(data) != original {
				t.Errorf("deployment evidence changed: %v", err)
			}
			if data, err := os.ReadFile(filepath.Join(state, "containers")); err != nil || string(data) != container {
				t.Errorf("Docker state changed: %q %v", data, err)
			}
		})
	}
}

func TestDestroyReservationIgnoresOtherPersistentAllocation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "reused", true)
	if err != nil {
		t.Fatal(err)
	}
	state := emptyDocker(t)
	old := "old reused false volume " + i.Workspace + " " + strings.Repeat("b", 64) + "\n"
	path := filepath.Join(state, "volumes")
	if err := os.WriteFile(path, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.DestroyCreated(t.Context(), i); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.Dir(i.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reservation remained", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != old {
		t.Fatal("older allocation changed", err)
	}
}

func TestDownWithoutDirectoryRequiresNoResidualResources(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	state := emptyDocker(t)
	path := filepath.Join(state, "volumes")
	raw := "orphan demo false volume " + m.home().ID() + " " + strings.Repeat("a", 64) + "\n"
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(t.Context(), "demo"); err == nil || !strings.Contains(err.Error(), "orphan") {
		t.Errorf("missing deployment was not reported: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != raw {
		t.Fatal("down changed the orphaned volume", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(t.Context(), "demo"); err == nil || !strings.Contains(err.Error(), "volume") {
		t.Errorf("ignored failed volume query: %v", err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := m.Down(t.Context(), "demo"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUpCannotHideRunningDemoAfterDirectoryLoss(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	ctx := t.Context()
	i, err := m.reserve(ctx, "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	i = markDeployed(t, m, i)
	emptyDocker(t)
	pid := managedChild(t, m, i)
	if err := os.Rename(m.Dir(i.Name), filepath.Join(m.Root, "saved")); err != nil {
		t.Fatal(err)
	}
	checkPID := func(operation string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "PID "+strconv.Itoa(pid)) {
			t.Errorf("%s did not report running demo PID %d: %v", operation, pid, err)
		}
	}
	checkPID("down before up", m.Down(ctx, i.Name))
	_, created, err := m.Up(ctx, "", false)
	checkPID("up", err)
	if _, statErr := os.Lstat(m.Dir(i.Name)); created || !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("up reserved a replacement: created=%t, directory error=%v", created, statErr)
	}
	checkPID("down after up", m.Down(ctx, i.Name))
	if got, err := m.home().ServicePID(ctx, i.Name, i.AllocationID()); err != nil || got != pid {
		t.Fatalf("original service changed: PID %d, %v", got, err)
	}
}

func TestUpCannotHideForegroundDemoAfterDirectoryLoss(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	ctx := t.Context()
	i, err := m.reserve(ctx, "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	i = markDeployed(t, m, i)
	containers := filepath.Join(emptyDocker(t), "containers")
	original := "old-running demo false running " + i.Workspace + " " + i.AllocationID() + "\n"
	if err := os.WriteFile(containers, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}

	// A foreground domain keeps its shared lock outside the missing directory.
	foreground, err := m.home().ForegroundLock(i.Name, syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer foreground.Close()
	if err := os.Rename(m.Dir(i.Name), filepath.Join(m.Root, "saved")); err != nil {
		t.Fatal(err)
	}
	_, created, err := m.Up(ctx, "", false)
	if err == nil || !strings.Contains(err.Error(), "foreground") {
		t.Errorf("up did not report the foreground domain: %v", err)
	}
	if _, err := os.Lstat(m.Dir(i.Name)); created || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("up reserved a replacement: created=%t, directory error=%v", created, err)
	}
	if err := foreground.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.Down(ctx, i.Name); err == nil || !strings.Contains(err.Error(), "old-running") {
		t.Errorf("down missed original container after foreground exit: %v", err)
	}
	if data, err := os.ReadFile(containers); err != nil || string(data) != original {
		t.Fatalf("original container changed: %q, %v", data, err)
	}
}

func TestDemoReservationIgnoresLegacyAndForeignServices(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	other := Manager{Root: t.TempDir()}
	foreign := Instance{Name: "demo", Workspace: other.home().ID(), CreatedAt: time.Now().UTC()}
	managedChild(t, other, foreign)
	legacy := Instance{Name: "demo", Workspace: m.home().ID(), CreatedAt: time.Now().UTC()}
	dir := filepath.Join(m.Dir(""), "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "instance.json"), legacy); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "network.env"), []byte(legacy.networkConfig("")), 0600); err != nil {
		t.Fatal(err)
	}
	serveChild(t, m, exec.Command(filepath.Join(m.Root, "build/grad"), "serve", "--name", "demo", "--allocation", legacy.AllocationID()))
	// Only the missing test binary should block startup, after the reservation.
	i, created, err := m.Up(t.Context(), "demo", false)
	if !created || i.Name != "demo" || !i.RootPending || err == nil || !strings.Contains(err.Error(), "build/authregistry") {
		t.Fatalf("unrelated services blocked reservation: created=%t, %+v, %v", created, i, err)
	}
}

func TestDownChecksManagedServiceBeforeAndAfterDirectoryRestore(t *testing.T) {
	for _, name := range []string{"detached", "serve"} {
		t.Run(name, func(t *testing.T) {
			m := Manager{Root: filepath.Join(t.TempDir(), "local serve checkout")}
			i, err := m.reserve(t.Context(), name, true)
			if err != nil {
				t.Fatal(err)
			}
			i = markDeployed(t, m, i)
			emptyDocker(t)
			putScript(t, filepath.Join(m.Root, "infra/fabric/network.sh"), `test "$*" = "compose --profile registry stop" && test -f receipt`)
			pid := managedChild(t, m, i)
			saved := filepath.Join(m.Root, "saved")
			if err := os.Rename(m.Dir(i.Name), saved); err != nil {
				t.Fatal(err)
			}
			if err := m.Down(t.Context(), i.Name); err == nil || !strings.Contains(err.Error(), "PID "+strconv.Itoa(pid)) {
				t.Errorf("down missed running service: %v", err)
			}
			if got, err := m.home().ServicePID(t.Context(), i.Name, i.AllocationID()); err != nil || got != pid {
				t.Errorf("down affected process %d: %d %v", pid, got, err)
			}
			if err := os.Rename(saved, m.Dir(i.Name)); err != nil {
				t.Fatal(err)
			}
			if err := m.Down(t.Context(), i.Name); err != nil {
				t.Fatalf("could not stop restored instance: %v", err)
			}
			if _, err := os.Stat(filepath.Join(m.Root, "receipt")); err != nil {
				t.Fatal("service did not finish shutdown", err)
			}
		})
	}
}

func TestCleanupReportsVanishedAllocationAndRetiresLocks(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	ctx := t.Context()
	i, err := m.reserve(ctx, "moved", true)
	if err != nil {
		t.Fatal(err)
	}
	i = markDeployed(t, m, i)
	if err := m.issueTokens(ctx, i); err != nil {
		t.Fatal(err)
	}
	state := emptyDocker(t)
	volume := "wallet moved true volume " + i.Workspace + " " + i.AllocationID() + "\n"
	if err := os.WriteFile(filepath.Join(state, "volumes"), []byte(volume), 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := m.List(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("initial inventory: %+v %v", rows, err)
	}
	if err := os.Rename(m.Dir(i.Name), filepath.Join(m.Root, "saved")); err != nil {
		t.Fatal(err)
	}
	if err := m.DestroyCreated(ctx, i); err == nil || !strings.Contains(err.Error(), i.AllocationID()) || !strings.Contains(err.Error(), "volume=wallet") {
		t.Fatalf("unreported residual: %v", err)
	}
	replacement, err := m.reserve(ctx, i.Name, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DestroyCreated(ctx, i); err == nil || !strings.Contains(err.Error(), i.AllocationID()) {
		t.Fatalf("replacement hid residual: %v", err)
	}
	if got, err := m.Load(i.Name); err != nil || got != replacement {
		t.Fatalf("replacement changed: %+v %v", got, err)
	}
	if err := os.Rename(m.Dir(i.Name), filepath.Join(m.Root, "replacement")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(m.Root, "saved"), m.Dir(i.Name)); err != nil {
		t.Fatal(err)
	}
	if err := m.Destroy(ctx, i.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Open(ctx, i); err == nil {
		t.Fatal("stale client reopened")
	}
	if err := m.Down(ctx, i.Name); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"tokens-", "instance-"} {
		if _, err := os.Stat(filepath.Join(m.Root, ".local", "locks", prefix+i.Name)); !os.IsNotExist(err) {
			t.Fatalf("retired lock %s: %v", prefix, err)
		}
	}
}

func TestDemoIncompatibilityPreservesAllocation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(m.Root, "build"), filepath.Join(m.Dir("demo"), "registry")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "authregistry"), []byte("initial"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	i, app := provisionTestRoot(t, m, i)
	check := func(reason string) {
		t.Helper()
		got, created, err := m.Up(t.Context(), "", false)
		if created || got != i || err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), "mise run clean") || !strings.Contains(err.Error(), "审计历史") {
			t.Fatal(got, err)
		}
		if saved, err := m.Load("demo"); err != nil || saved != i {
			t.Fatal(saved, err)
		}
		if raw, err := os.ReadFile(filepath.Join(m.Dir("demo"), "registry", "authregistry")); err != nil || string(raw) != "initial" {
			t.Fatal(err)
		}
	}
	original := i
	key, err := app.wallet.Material(t.Context(), "actor/T")
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(m.Dir(i.Name), "instance.json")
	i.CreatedAt = i.CreatedAt.Add(time.Minute)
	if err := writeJSON(meta, i); err != nil {
		t.Fatal(err)
	}
	check("network.env")
	if raw, err := os.ReadFile(filepath.Join(m.Dir(i.Name), "network.env")); err != nil || string(raw) != original.networkConfig("") {
		t.Fatal("replaced original deployment", err)
	}
	if got, err := app.wallet.Material(t.Context(), "actor/T"); err != nil || string(got) != string(key) {
		t.Fatal("changed T material", err)
	}
	i = original
	if err := writeJSON(meta, i); err != nil {
		t.Fatal(err)
	}
	network := filepath.Join(m.Dir(i.Name), "network.env")
	if err := os.Remove(network); err != nil {
		t.Fatal(err)
	}
	check("network.env")
	if _, err := os.Stat(network); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recreated missing deployment", err)
	}
	if err := m.networkEnv(i, ""); err != nil {
		t.Fatal(err)
	}
	built := filepath.Join(m.Root, "build", "authregistry")
	if err := os.WriteFile(built, []byte("changed"), 0755); err != nil {
		t.Fatal(err)
	}
	check("chaincode")
	if err := os.WriteFile(built, []byte("initial"), 0755); err != nil {
		t.Fatal(err)
	}
	anchor := filepath.Join(m.Dir("demo"), "registry", "root.json")
	if err := os.Remove(anchor); err != nil {
		t.Fatal(err)
	}
	check("restore T root")
	if _, err := os.Stat(anchor); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestComposeCannotSelectAnotherAllocation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	i.RootPending = false
	if err := writeJSON(filepath.Join(m.Dir(i.Name), "instance.json"), i); err != nil {
		t.Fatal(err)
	}
	foreign := i
	foreign.Name = "verify-other"
	if err := os.WriteFile(filepath.Join(m.Dir(i.Name), "network.env"), []byte(foreign.networkConfig("")), 0600); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{m.Down(t.Context(), i.Name), m.WithFaultProbe(t.Context(), i, nil)} {
		if err == nil || !strings.Contains(err.Error(), "network.env does not match") {
			t.Fatal(err)
		}
	}
}
