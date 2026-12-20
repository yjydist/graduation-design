package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckoutSpellingPreservesOwnership(t *testing.T) {
	parent := t.TempDir()
	original := filepath.Join(parent, "Projects", "MyCheckout")
	alternate := filepath.Join(parent, "projects", "mycheckout")
	prepare := func(dir string) Root {
		t.Helper()
		put(t, filepath.Join(dir, "cmd", "grad-clean", "main.go"), "")
		root, err := FindRoot(filepath.Join(dir, "cmd"))
		if err != nil {
			t.Fatal(err)
		}
		return Root(root)
	}
	first := prepare(original)
	second := prepare(alternate)
	left, err := os.Stat(original)
	if err != nil {
		t.Fatal(err)
	}
	right, err := os.Stat(alternate)
	if err != nil {
		t.Fatal(err)
	}
	same := os.SameFile(left, right)
	if (first.ID() == second.ID()) != same || (first.Dir("demo") == second.Dir("demo")) != same ||
		slices.Equal(first.filters("demo"), second.filters("demo")) != same {
		t.Fatalf("same directory = %t, workspace roots %q, %q", same, first, second)
	}
	t.Chdir(filepath.Join(alternate, "cmd"))
	if root, err := FindRoot("."); err != nil || Root(root) != second {
		t.Fatalf("CLI and explicit roots disagree: %q, %q, %v", root, second, err)
	}
	fakeTools(t, second, "exit 0")
	marker := filepath.Join(first.Dir("demo"), "data", "a.db")
	put(t, marker, "original")
	if err := second.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); same && !os.IsNotExist(err) || !same && err != nil {
		t.Fatalf("same directory = %t, unexpected state after reset: %v", same, err)
	}
}

func TestDemoPathsAndLegacyEvidence(t *testing.T) {
	r := Root(t.TempDir())
	demo := filepath.Join(string(r), ".local", "demo", r.ID())
	legacy := filepath.Join(r.Dir(""), "demo")
	discover := func() legacyAllocation {
		t.Helper()
		got, err := r.legacyDemo()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if r.Dir("demo") != demo || r.Dir("verify") != filepath.Join(string(r), ".local", "instances", "verify") {
		t.Fatal("incorrect workspace layout")
	}
	created := time.Now().UTC()
	metadata := fmt.Sprintf(`{"name":"demo","workspace":%q,"ephemeral":false,"createdAt":%q}`, r.ID(), created.Format(time.RFC3339Nano))
	env := "GRAD_INSTANCE=demo\nGRAD_WORKSPACE=" + r.ID() + "\nGRAD_EPHEMERAL=false\nGRAD_ALLOCATION=" + AllocationID(r.ID(), "demo", created) + "\n"
	put(t, filepath.Join(legacy, "instance.json"), metadata)
	for _, bad := range []string{"", strings.Replace(env, "false", "true", 1), strings.Replace(env, r.ID(), "other", 1), env + "GRAD_INSTANCE=demo\n"} {
		put(t, filepath.Join(legacy, "network.env"), bad)
		if discover().id != "" {
			t.Fatal("accepted unverifiable legacy demo")
		}
	}
	put(t, filepath.Join(legacy, "network.env"), env)
	id := AllocationID(r.ID(), "demo", created)
	if got := discover(); got.id != id || !got.persistent() {
		t.Fatal("failed to identify former demo")
	}
	put(t, filepath.Join(legacy, "instance.json"), strings.Replace(metadata, "false", "true", 1))
	if discover().id != "" {
		t.Fatal("accepted inconsistent temporary markers")
	}
	put(t, filepath.Join(legacy, "network.env"), strings.Replace(env, "false", "true", 1))
	if got := discover(); got.id != id || !got.temporary || got.persistent() {
		t.Fatal("failed to distinguish temporary allocation")
	}
	fakeTools(t, r, "exit 0")
	// A foreground domain in the verified temporary directory is independent too.
	old, err := foregroundFile(filepath.Join(legacy, "foreground.lock"), "demo", syscall.LOCK_SH, os.O_CREATE|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(demo, "data"), "current")
	err = r.Reset(t.Context())
	old.Close()
	if err != nil || discover().id != id {
		t.Fatalf("temporary foreground service interfered with reset: %v", err)
	}
	if _, err := os.Stat(demo); !os.IsNotExist(err) {
		t.Fatalf("current demo not removed: %v", err)
	}
	put(t, filepath.Join(legacy, "network.env"), env)
	put(t, filepath.Join(legacy, "instance.json"), metadata)
	put(t, filepath.Join(demo, "legacy"), "partial")
	if err := r.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{demo, legacy} {
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("left demo directory %s: %v", dir, err)
		}
	}
}

func TestRejectRedirectedDirectory(t *testing.T) {
	for _, part := range []string{".local", ".local/demo", ".local/locks", ".local/instances/demo", "demo"} {
		r := Root(t.TempDir())
		fakeTools(t, r, "exit 0")
		external := t.TempDir()
		path := filepath.Join(string(r), part)
		if part == "demo" {
			path = r.Dir("demo")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(external, path); err != nil {
			t.Fatal(err)
		}
		if part == ".local/locks" {
			if lock, err := r.LockInstance(t.Context(), "demo"); err == nil {
				lock.Close()
				t.Fatal("accepted redirected lock")
			}
		} else if err := r.CheckDir(filepath.Join(path, "missing")); err == nil {
			t.Fatalf("followed %s", part)
		}
		if err := r.Reset(t.Context()); err == nil {
			t.Fatal("reset followed a link")
		}
		if entries, err := os.ReadDir(external); err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
	}
}
