package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeDocker(t *testing.T, r Root, script string) {
	t.Helper()
	file := filepath.Join(string(r), "docker")
	put(t, file, "#!/bin/sh\nset -eu\n"+script+"\n")
	if err := os.Chmod(file, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", string(r))
}

func TestSessionHoldsLockAndCleansOnlyItsAllocation(t *testing.T) {
	r := Root(t.TempDir())
	fakeDocker(t, r, "exit 0")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, err := r.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !sessionName.MatchString(s.Name) || len(s.Allocation) != 64 {
		t.Fatalf("unexpected allocation %+v", s)
	}
	for _, run := range []func(context.Context) error{r.Reset, func(ctx context.Context) error { _, err := r.Start(ctx); return err }} {
		if err := run(ctx); err == nil || !strings.Contains(err.Error(), "已有活动会话") {
			t.Fatalf("expected occupied workspace: %v", err)
		}
	}
	legacy := []string{"demo/" + r.ID(), "instances/demo", "instances/verify-1", "sessions/other", "experiments/run"}
	for _, dir := range legacy {
		put(t, filepath.Join(string(r), ".local", dir, "data"), "keep")
	}
	cancel()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.Dir(s.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory after close: %v", err)
	}
	if err := r.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, dir := range legacy {
		if data, err := os.ReadFile(filepath.Join(string(r), ".local", dir, "data")); err != nil || string(data) != "keep" {
			t.Fatalf("damaged historical directory %s: %v", dir, err)
		}
	}
}

func TestCleanupRetainsFailedSessionsUntilExplicitRetry(t *testing.T) {
	for _, problem := range []string{"query", "labels", "remove", "remaining", "changed"} {
		t.Run(problem, func(t *testing.T) {
			r := Root(t.TempDir())
			s, err := r.Start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			owner := r.ID() + " " + s.Name + " true " + s.Allocation
			t.Setenv("OWNER", owner)
			t.Setenv("MARKER", filepath.Join(r.Dir(s.Name), marker))
			t.Setenv("FAILURE", problem)
			put(t, filepath.Join(r.Dir(s.Name), "wallet"), "keep")
			fakeDocker(t, r, `
echo "$*" >> calls
if [ -f removed ] && [ "$FAILURE" != remaining ]; then exit 0; fi
case "$1 $2" in
  "ps -a") echo "container $OWNER" ;;
  "network ls") echo "network $OWNER" ;;
  "volume ls")
    case "$FAILURE" in
      query) exit 1 ;;
      labels) echo "volume foreign" ;;
      *) echo "volume $OWNER" ;;
    esac ;;
  "rm -f") [ "$FAILURE" != remove ] ;;
  "volume rm")
    echo done > removed
    if [ "$FAILURE" = changed ]; then echo wrong > "$MARKER"; fi ;;
esac
`)
			if err := s.Close(); err == nil {
				t.Fatal("cleanup succeeded unexpectedly")
			}
			if _, err := os.Stat(filepath.Join(r.Dir(s.Name), marker)); err != nil {
				t.Fatal("lost session identity", err)
			}
			if _, err := os.Stat(filepath.Join(r.Dir(s.Name), "wallet")); err != nil {
				t.Fatal("lost local files", err)
			}
			raw, err := os.ReadFile(filepath.Join(string(r), "calls"))
			if err != nil {
				t.Fatal(err)
			}
			calls := string(raw)
			for _, label := range []string{"managed=true", "workspace=" + r.ID(), "instance=" + s.Name, "ephemeral=true", "allocation=" + s.Allocation} {
				if strings.Count(calls, "--filter label=io.grad."+label) < 3 {
					t.Fatal("missing exact label", label, calls)
				}
			}
			if problem == "labels" || problem == "query" {
				if strings.Contains(calls, "rm ") {
					t.Fatal("deleted before validating all queries", calls)
				}
			} else if problem != "remove" && !strings.Contains(calls, "rm -f container\nnetwork rm network\nvolume rm volume\n") {
				t.Fatal("incorrect deletion scope or order", calls)
			}

			fakeDocker(t, r, "exit 0")
			next, err := r.Start(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if next.Name == s.Name || next.Allocation == s.Allocation {
				t.Fatal("reused an earlier allocation")
			}
			if err := next.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(r.Dir(s.Name)); err != nil {
				t.Fatal("removed an unrelated session", err)
			}
			if problem == "changed" {
				if err := r.Reset(t.Context()); err == nil {
					t.Fatal("clean accepted a replaced marker")
				}
				return
			}
			if err := r.Reset(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(r.Dir(s.Name)); !os.IsNotExist(err) {
				t.Fatal("reset did not clean the leftover", err)
			}
		})
	}
}

func TestResetPreservesUnrelatedFilesAndCleansOwnedSessions(t *testing.T) {
	r := Root(t.TempDir())
	fakeDocker(t, r, "exit 0")
	put(t, r.Dir(".DS_Store"), "keep")
	if err := r.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	put(t, r.Dir("other"), "keep")
	name := "s-1234567890abcdef"
	put(t, filepath.Join(r.Dir(name), marker), r.allocation(name))
	if err := r.Reset(t.Context()); err == nil || !strings.Contains(err.Error(), "other") {
		t.Fatalf("unknown file was not reported: %v", err)
	}
	if _, err := os.Stat(r.Dir(name)); !os.IsNotExist(err) {
		t.Fatal("owned session left behind", err)
	}
	for _, file := range []string{".DS_Store", "other"} {
		if data, err := os.ReadFile(r.Dir(file)); err != nil || string(data) != "keep" {
			t.Fatalf("unrelated file %s changed: %v", file, err)
		}
	}
}

func TestResetRejectsUnknownOwnersBeforeDocker(t *testing.T) {
	for _, kind := range []string{"unknown", "directory-link", "marker-link", "missing", "foreign"} {
		t.Run(kind, func(t *testing.T) {
			r := Root(t.TempDir())
			fakeDocker(t, r, "echo called >> calls")
			name := "s-1234567890abcdef"
			dir := r.Dir(name)
			external := filepath.Join(t.TempDir(), "external")
			put(t, filepath.Join(external, marker), r.allocation(name))
			if err := os.MkdirAll(r.Dir(""), 0700); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "unknown":
				put(t, filepath.Join(r.Dir("demo"), marker), r.allocation("demo"))
			case "directory-link":
				if err := os.Symlink(external, dir); err != nil {
					t.Fatal(err)
				}
			case "marker-link", "missing", "foreign":
				put(t, filepath.Join(dir, "keep"), "untouched")
				if kind == "marker-link" {
					if err := os.Symlink(filepath.Join(external, marker), filepath.Join(dir, marker)); err != nil {
						t.Fatal(err)
					}
				} else if kind == "foreign" {
					put(t, filepath.Join(dir, marker), Root("/different").allocation(name))
				}
			}
			if err := r.Reset(t.Context()); err == nil {
				t.Fatal("accepted unowned entry")
			}
			if _, err := os.Stat(filepath.Join(string(r), "calls")); !os.IsNotExist(err) {
				t.Fatal("contacted Docker", err)
			}
			if _, err := os.Stat(filepath.Join(external, marker)); err != nil {
				t.Fatal("touched redirected target", err)
			}
		})
	}
}
