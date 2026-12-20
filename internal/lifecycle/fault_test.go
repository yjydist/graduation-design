package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"grad/internal/fabric"
)

func TestDownWaitsForFaultRecovery(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "drill", true)
	check(err)
	i, _ = provisionTestRoot(t, m, i)
	emptyDocker(t)

	// The probe only opens a lazy Gateway. Reuse the fixture's test identity
	// for A's administrator without needing a live peer.
	dir := m.Dir(i.Name)
	orgs := filepath.Join(dir, "crypto", "peerOrganizations")
	check(os.CopyFS(filepath.Join(orgs, "a.local/users/Admin@a.local/msp"),
		os.DirFS(filepath.Join(orgs, "t.local/users/User1@t.local/msp"))))
	check(os.MkdirAll(filepath.Dir(peerCA(dir, "a")), 0700))
	check(os.Link(peerCA(dir, "c"), peerCA(dir, "a")))
	script := filepath.Join(m.Root, "infra/fabric/network.sh")
	check(os.MkdirAll(filepath.Dir(script), 0700))
	check(os.WriteFile(script, []byte(`set -eu
test "$1" = compose
shift
if [ "$1" = ps ]; then
    echo "orderer-c orderer-d"
else
    printf '%s\n' "$*" >> compose.log
fi
`), 0600))

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		down := make(chan error, 1)
		err := m.WithFaultProbe(ctx, i, func(_ *fabric.Client, compose func(context.Context, ...string) error) error {
			if err := compose(ctx, "stop", "orderer-d", "orderer-c"); err != nil {
				return err
			}
			go func() { down <- m.Down(ctx, i.Name) }()
			// Let Down reach the lock wait before the drill starts recovery.
			synctest.Wait()
			select {
			case err := <-down:
				t.Fatalf("down finished during the drill: %v", err)
			default:
			}
			return compose(ctx, "start", "orderer-d", "orderer-c")
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := <-down; err != nil {
			t.Fatal(err)
		}
	})
	log, err := os.ReadFile(filepath.Join(m.Root, "compose.log"))
	check(err)
	const want = "stop orderer-d orderer-c\nstart orderer-d orderer-c\n--profile registry stop\n"
	if string(log) != want {
		t.Fatalf("compose order = %q, want %q", log, want)
	}
}
