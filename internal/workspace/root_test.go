package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		t.Chdir(filepath.Join(dir, "cmd"))
		root, err := FindRoot()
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
	if (first.ID() == second.ID()) != same || (first.Dir("") == second.Dir("")) != same ||
		(first.allocation("same") == second.allocation("same")) != same {
		t.Fatalf("same directory = %t, workspace roots %q, %q", same, first, second)
	}
	alias := filepath.Join(parent, "alias")
	if err := os.Symlink(alternate, alias); err != nil {
		t.Fatal(err)
	}
	t.Chdir(alias)
	t.Setenv("PWD", alias)
	if root, err := FindRoot(); err != nil || Root(root) != second {
		t.Fatalf("symlink and physical roots disagree: %q, %q, %v", root, second, err)
	}
}

func TestFindRootOutsideProject(t *testing.T) {
	t.Chdir(t.TempDir())
	if _, err := FindRoot(); err == nil {
		t.Fatal("accepted unrelated directory")
	}
}

func TestWorkspaceRunDirectory(t *testing.T) {
	r := Root(t.TempDir())
	fakeDocker(t, r, "exit 1")
	local := filepath.Join(string(r), ".local")
	if r.Dir("verify") != filepath.Join(local, "sessions", r.ID(), "verify") {
		t.Fatal("incorrect workspace layout")
	}
	// Broken historical paths must not interfere with a fresh experiment.
	put(t, filepath.Join(local, "demo"), "original")
	if err := os.Symlink("instances", filepath.Join(local, "instances")); err != nil {
		t.Fatal(err)
	}
	first, err := r.NewRunDirectory()
	if err != nil || filepath.Dir(first) != filepath.Join(local, "experiments") || !strings.HasPrefix(filepath.Base(first), "run-") {
		t.Fatal(first, err)
	}
	marker := filepath.Join(first, "summary.json")
	put(t, marker, "keep")
	if err := r.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	second, err := r.NewRunDirectory()
	if err != nil || first == second || filepath.Dir(first) != filepath.Dir(second) {
		t.Fatal(second, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep" {
		t.Fatal(string(data), err)
	}
}

func TestRunDirectoryRejectsRedirectedOutput(t *testing.T) {
	for _, part := range []string{".local", ".local/experiments"} {
		for _, link := range []bool{false, true} {
			r := Root(t.TempDir())
			path := filepath.Join(string(r), part)
			external := t.TempDir()
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if link {
				if err := os.Symlink(external, path); err != nil {
					t.Fatal(err)
				}
			} else {
				put(t, path, "preserve")
			}
			if _, err := r.NewRunDirectory(); err == nil || !strings.Contains(err.Error(), path) {
				t.Fatalf("missed redirected path %s: %v", path, err)
			}
			if files, err := os.ReadDir(external); err != nil || len(files) != 0 {
				t.Fatal(files, err)
			}
		}
	}
}

func TestRejectRedirectedDirectory(t *testing.T) {
	for _, part := range []string{".local", ".local/sessions", "workspace"} {
		r := Root(t.TempDir())
		fakeDocker(t, r, "exit 1")
		external := t.TempDir()
		path := filepath.Join(string(r), part)
		if part == "workspace" {
			path = r.Dir("")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(external, path); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Start(t.Context()); err == nil {
			t.Fatalf("start followed %s", part)
		}
		if err := r.Reset(t.Context()); err == nil {
			t.Fatal("reset followed a link")
		}
		if entries, err := os.ReadDir(external); err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
	}
}
