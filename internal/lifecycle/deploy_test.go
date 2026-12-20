package lifecycle

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func putScript(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o700); err != nil {
		t.Fatal(err)
	}
}

func copyWrapper(t *testing.T, m Manager, script string) {
	t.Helper()
	path := filepath.Join("infra", "fabric", script)
	data, err := os.ReadFile(filepath.Join("..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	putScript(t, filepath.Join(m.Root, path), string(data))
}

// Exercise the deployment decision at the same interface as the Fabric CLI.
func TestDeploymentRequiresSuccessfulProbes(t *testing.T) {
	for _, probe := range []string{"queryapproved", "querycommitted", "bad-package", "bad-version", "bad-json", "duplicate-key", "present", "empty"} {
		t.Run(probe, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			i, err := m.reserve(t.Context(), "deploy", true)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(m.Dir(i.Name), "registry"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PROBE", probe)
			putScript(t, filepath.Join(m.Root, "infra/fabric/network.sh"), `#!/bin/sh
set -eu
[ "$1" = peer ] || exit 0
echo diagnostic >&2
id=$(cat "$FABRIC_INSTANCE/registry/package.id")
if [ "$PROBE" = "$6" ]; then echo timeout >&2; exit 5; fi
case "$6" in
    queryinstalled) printf '{"installed_chaincodes":[{"package_id":"%s"}]}\n' "$id"; exit 0 ;;
    install|approveformyorg|commit) echo "$6" >> writes; exit 0 ;;
esac
case "$PROBE" in
    empty) echo '{}'; exit 0 ;;
    duplicate-key) [ "$6" = querycommitted ] || { echo '{}'; exit 0; }; echo '{"chaincode_definitions":[{"name":"authregistry","version":"2.0","sequence":2}],"chaincode_definitions":[]}'; exit 0 ;;
    bad-json) echo '{"error":"unavailable"}'; exit 0 ;;
esac
version=1.0
if [ "$PROBE" = bad-version ]; then version=2.0; fi
if [ "$PROBE" = bad-package ]; then id="old-$id"; fi
case "$6" in
    queryapproved) printf '{"approved_chaincode_definitions":[{"name":"authregistry","sequence":1,"version":"1.0","source":{"Type":{"LocalPackage":{"package_id":"%s"}}}}]}\n' "$id" ;;
    querycommitted) printf '{"chaincode_definitions":[{"name":"authregistry","sequence":1,"version":"%s"}]}\n' "$version" ;;
    *) exit 1 ;;
esac
`)
			i.RootPending = false
			err = m.prepareChaincode(t.Context(), i, &App{Instance: i, manager: m})
			if (err == nil) != (probe == "empty" || probe == "present") {
				t.Fatalf("probe %s: %v", probe, err)
			}
			if strings.HasPrefix(probe, "query") && !strings.Contains(err.Error(), "timeout") {
				t.Fatalf("query error lost: %v", err)
			}
			writes, err := os.ReadFile(filepath.Join(m.Root, "writes"))
			if probe == "empty" {
				if err != nil || string(writes) != strings.Repeat("approveformyorg\n", 3)+"commit\n" {
					t.Fatalf("initial deployment: %s %v", writes, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("unexpected writes: %s %v", writes, err)
			}
		})
	}
}

func TestFabricToolsInstalledOnceAndRepaired(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	copyWrapper(t, m, "tools.sh")
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	putScript(t, filepath.Join(bin, "uname"), "#!/bin/sh\necho Darwin arm64\n")
	putScript(t, filepath.Join(bin, "curl"), "#!/bin/sh\necho download >> calls\n")
	putScript(t, filepath.Join(bin, "shasum"), "#!/bin/sh\necho d67a5c3366746a984f8ee9ae0ebf5c8b357c9d33dd589fa0b7668d739472cef0\n")
	putScript(t, filepath.Join(bin, "tar"), `#!/bin/sh
set -eu
mkdir -p "$4/bin" "$4/config"
for tool in peer osnadmin cryptogen configtxgen; do
    echo '#!/bin/sh' > "$4/bin/$tool"
    chmod 755 "$4/bin/$tool"
done
echo '{}' > "$4/config/core.yaml"
`)
	cache := filepath.Join(m.Root, ".local/fabric-tools/3.1.5-darwin-arm64")
	for n, damage := range []func() error{
		func() error { return nil },
		func() error { return os.Remove(filepath.Join(cache, "bin/osnadmin")) },
		func() error { return os.Chmod(filepath.Join(cache, "bin/cryptogen"), 0o600) },
		func() error { return os.Remove(filepath.Join(cache, "config/core.yaml")) },
	} {
		if err := damage(); err != nil {
			t.Fatal(err)
		}
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- m.prepareFabricTools(t.Context()) }()
		}
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		log, err := os.ReadFile(filepath.Join(m.Root, "calls"))
		if err != nil || strings.Count(string(log), "download") != n+1 {
			t.Fatalf("tool downloads: %q %v", log, err)
		}
	}
}

func TestJoinChecksLastAttempt(t *testing.T) {
	for _, kind := range []string{"osnadmin", "peer"} {
		for _, ready := range []string{"20", "never"} {
			t.Run(kind+"-"+ready, func(t *testing.T) {
				m := Manager{Root: t.TempDir()}
				i, err := m.reserve(t.Context(), "join", true)
				if err != nil {
					t.Fatal(err)
				}
				if err := m.networkEnv(i, ""); err != nil {
					t.Fatal(err)
				}
				copyWrapper(t, m, "network.sh")
				bin := filepath.Join(m.Root, ".local/fabric-tools/3.1.5-"+runtime.GOOS+"-arm64/bin")
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv("READY", ready)
				t.Setenv("KIND", kind)
				for _, tool := range []string{"docker", "sleep", "osnadmin", "peer"} {
					putScript(t, filepath.Join(bin, tool), `#!/bin/sh
set -eu
if [ "${0##*/}" = "$KIND" ]; then
    n=0
    if [ -f count ]; then read -r n < count; fi
    if [ "$2" = join ]; then echo $((n+1)) > count; echo attempted; exit 0; fi
    if [ "$n" != "$READY" ]; then echo unavailable; exit 1; fi
fi
echo '{"consensusRelation": "consenter"}'
`)
				}
				_, err = m.fabric(t.Context(), i, "up")
				if ready == "20" && err != nil {
					t.Fatalf("missed last join: %v", err)
				}
				if ready == "never" && (err == nil || !strings.Contains(err.Error(), "attempted") || !strings.Contains(err.Error(), "unavailable")) {
					t.Fatalf("missing final diagnostics: %v", err)
				}
			})
		}
	}
}
