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

func TestDeployOnceAndStopOnFailure(t *testing.T) {
	for _, fail := range []string{"install", "approveformyorg", "commit", ""} {
		m := Manager{Root: t.TempDir()}
		i := Instance{Name: "session", Workspace: "test", Allocation: strings.Repeat("a", 64), packageID: "cc", FabricBase: 18000}
		t.Setenv("FAIL", fail)
		t.Setenv("COMPOSE_PROJECT_NAME", "unrelated")
		putScript(t, filepath.Join(m.Root, "infra/fabric/network.sh"), `#!/bin/sh
set -eu
[ "$COMPOSE_PROJECT_NAME" = grad-test-session ]
[ "$GRAD_PACKAGE_ID" = cc ]
[ "$FABRIC_ADMIN_D" = 18007 ]
[ "$1" = peer ] || exit 0
echo "$2 $6" >> writes
[ "$FAIL" != "$6" ] || exit 1
`)
		err := m.prepareChaincode(t.Context(), i)
		writes, _ := os.ReadFile(filepath.Join(m.Root, "writes"))
		want := "a install\na approveformyorg\nb install\nb approveformyorg\nc install\nc approveformyorg\nc commit\n"
		if fail != "" {
			want = want[:strings.Index(want, fail)+len(fail)+1]
		}
		if (err != nil) != (fail != "") || string(writes) != want {
			t.Fatalf("fail=%s: %v %q", fail, err, writes)
		}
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
		for range 2 {
			if _, err := m.home().Run(t.Context(), "sh", []string{"infra/fabric/tools.sh"}); err != nil {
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
				i := Instance{Name: "join", FabricBase: 18000}
				if err := os.MkdirAll(m.Dir(i.Name), 0700); err != nil {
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
				_, err := m.fabric(t.Context(), i, "up")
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
