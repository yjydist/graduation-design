package lifecycle

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"grad/internal/protocol"
)

func TestOnlyFreshAllocationCanCreateRoot(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve("restore", false)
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
	i.RootPending = false
	check(writeJSON(filepath.Join(dir, "instance.json"), i))
	return i, app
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
	i, err := m.reserve("root-check", true)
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
	i, err := m.reserve("running", true)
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
	i, err := m.reserve("crypto", true)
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
