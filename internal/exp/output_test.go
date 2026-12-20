package exp

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"grad/internal/lifecycle"
	"grad/internal/workspace"
)

func TestExperimentOutputResolvesLinksBeforeParent(t *testing.T) {
	m := lifecycle.Manager{Root: t.TempDir()}
	independent := filepath.Join(m.Root, "archive")
	for link, parent := range map[string]string{
		"demo-link": m.Dir("demo"), "archive-link": independent,
	} {
		target := filepath.Join(parent, "data")
		if err := os.MkdirAll(target, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(m.Root, link)); err != nil {
			t.Fatal(err)
		}
	}
	archive, err := filepath.EvalSymlinks(independent)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(archive, "reports", "new")
	// filepath.Join would remove the traversal before the test reaches --out.
	for _, prefix := range []string{"", m.Root + "/"} {
		rejectOutput(t, m, prefix+"demo-link/../reports/new")
		for _, path := range []string{"archive-link/../reports/new", "archive-link/../missing/../reports/new"} {
			batch, err := newRunDirectory(m, prefix+path)
			if err != nil || filepath.Dir(batch) != want {
				t.Errorf("--out %s: batch %s, want parent %s: %v", prefix+path, batch, want, err)
			}
		}
	}
	for _, dir := range []string{m.Root, m.Dir("demo")} {
		if _, err := os.Stat(filepath.Join(dir, "reports")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("unexpected reports under %s: %v", dir, err)
		}
	}
}

func TestExperimentOutputWithInaccessibleDemoParent(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{{"permission", os.ErrPermission}, {"link cycle", syscall.ELOOP}} {
		t.Run(tc.name, func(t *testing.T) {
			m := lifecycle.Manager{Root: t.TempDir()}
			parent := filepath.Dir(m.Dir("demo"))
			if err := os.MkdirAll(filepath.Dir(parent), 0700); err != nil {
				t.Fatal(err)
			}
			if tc.want == os.ErrPermission {
				if err := os.Mkdir(parent, 0); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(parent, 0700)
				if _, err := os.Lstat(m.Dir("demo")); !errors.Is(err, os.ErrPermission) {
					t.Skip("current user can traverse a directory without search permission")
				}
			} else if err := os.Symlink("demo", parent); err != nil {
				t.Fatal(err)
			}
			if _, err := newRunDirectory(m, ".local/experiments"); err != nil {
				t.Fatalf("independent output: %v", err)
			}
			for _, path := range []string{parent + "/reports", parent + "/../reports"} {
				if _, err := newRunDirectory(m, path); !errors.Is(err, tc.want) {
					t.Fatalf("blocked output %s: got %v, want %v", path, err, tc.want)
				}
			}
		})
	}
}

func TestExperimentOutputLockAliases(t *testing.T) {
	m := lifecycle.Manager{Root: t.TempDir()}
	dir := filepath.Join(m.Root, ".local", "locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, filepath.Join(m.Root, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"in\u017ftance-demo", "token\u017f-demo", "fabric-tool\u017f", "ALLOCATION"} {
		rejectOutput(t, m, filepath.Join(dir, name))
		rejectOutput(t, m, filepath.Join("alias", name, "reports"))
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("unexpected lock directories: %v, %v", files, err)
	}
	if _, err := newRunDirectory(m, "alias/in\u017ftance-demo-other"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"instance-demo", "tokens-demo", "fabric-tools", "allocation"} {
		lock, err := workspace.Root(m.Root).Lock(t.Context(), name)
		if err != nil {
			t.Fatal(err)
		}
		lock.Close()
	}
}
