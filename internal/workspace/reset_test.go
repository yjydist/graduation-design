package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type waitingContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *waitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestResetCannotDeleteReplacementAfterWaiting(t *testing.T) {
	r := Root(t.TempDir())
	dir := r.Dir("demo")
	put(t, filepath.Join(dir, "instance.json"), "old")
	lock, err := r.LockInstance(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	ctx := &waitingContext{Context: t.Context(), waiting: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- r.Reset(ctx) }()
	select {
	case <-ctx.waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("reset did not wait")
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "instance.json"), "new")
	lock.Close()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "allocation changed") {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "instance.json")); err != nil || string(raw) != "new" {
		t.Fatal(string(raw), err)
	}
}

func fakeTools(t *testing.T, r Root, docker string) {
	t.Helper()
	bin := filepath.Join(string(r), "bin")
	for program, body := range map[string]string{"ps": "exit 0", "docker": docker} {
		file := filepath.Join(bin, program)
		put(t, file, "#!/bin/sh\nset -eu\n"+body+"\n")
		if err := os.Chmod(file, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
}

func putLegacyDemo(t *testing.T, r Root, created time.Time, temporary bool) string {
	t.Helper()
	id := AllocationID(r.ID(), "demo", created)
	put(t, filepath.Join(r.legacyDemoDir(), "instance.json"), fmt.Sprintf(
		`{"name":"demo","workspace":%q,"ephemeral":%t,"createdAt":%q}`, r.ID(), temporary, created.Format(time.RFC3339Nano)))
	put(t, filepath.Join(r.legacyDemoDir(), "network.env"), fmt.Sprintf(
		"GRAD_INSTANCE=demo\nGRAD_WORKSPACE=%s\nGRAD_EPHEMERAL=%t\nGRAD_ALLOCATION=%s\n", r.ID(), temporary, id))
	return id
}

func TestResetChecksMountsBeforeStopping(t *testing.T) {
	r := Root(t.TempDir())
	fakeTools(t, r, ": > docker-called")
	put(t, filepath.Join(string(r), "bin", "ps"), "#!/bin/sh\n: > ps-called\n")
	current, old := r.Dir("demo"), r.legacyDemoDir()
	putLegacyDemo(t, r, time.Now().UTC(), false)
	for _, dir := range []string{current, old} {
		put(t, filepath.Join(dir, "archive", "report"), "preserve")
	}
	for _, point := range []string{current, current + "/archive", old, old + "/archive", ""} {
		err := r.reset(t.Context(), func(dirs ...string) error {
			if point == "" {
				return os.ErrPermission
			}
			return mountTable{point: "/reports"}.checkRemoval(dirs...)
		})
		if err == nil || !strings.Contains(err.Error(), point) || point == "" && !errors.Is(err, os.ErrPermission) {
			t.Fatalf("unexpected result checking mount %q: %v", point, err)
		}
		for _, tool := range []string{"ps", "docker"} {
			if _, err := os.Stat(filepath.Join(string(r), tool+"-called")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("called %s before checking mounts: %v", tool, err)
			}
		}
		for _, dir := range []string{current, old} {
			if data, err := os.ReadFile(filepath.Join(dir, "archive", "report")); err != nil || string(data) != "preserve" {
				t.Fatalf("changed %s: %q, %v", dir, data, err)
			}
		}
	}
	// After unmounting both archives, a sibling mount must not block a retry.
	mounts := mountTable{current + "-other": "/reports"}
	if err := r.reset(t.Context(), mounts.checkRemoval); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{current, old} {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("directory survived retry: %s, %v", dir, err)
		}
	}
}

func TestResetRechecksMountsAfterShutdown(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		r := Root(t.TempDir())
		fakeTools(t, r, ": > queried")
		target := r.Dir("demo")
		if legacy {
			putLegacyDemo(t, r, time.Now().UTC(), false)
			target = r.legacyDemoDir()
		}
		put(t, filepath.Join(target, "report"), "preserve")
		err := r.reset(t.Context(), func(dirs ...string) error {
			if _, err := os.Stat(filepath.Join(string(r), "queried")); errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return mountTable{target: "/reports"}.checkRemoval(dirs...)
		})
		if err == nil || !strings.Contains(err.Error(), target) {
			t.Fatalf("missed late mount at %s: %v", target, err)
		}
		if data, err := os.ReadFile(filepath.Join(target, "report")); err != nil || string(data) != "preserve" {
			t.Fatalf("moved or removed %s: %q, %v", target, data, err)
		}
	}
}

func TestResetIgnoresMountsOutsideRemoval(t *testing.T) {
	r := Root(t.TempDir())
	fakeTools(t, r, "exit 0")
	old := r.legacyDemoDir()
	put(t, filepath.Join(old, "archive", "report"), "preserve")
	mounts := mountTable{old + "/archive": "/reports"}
	for _, temporary := range []bool{false, true} {
		// Initially unverifiable, then a confirmed temporary allocation.
		if temporary {
			putLegacyDemo(t, r, time.Now().UTC(), true)
		}
		put(t, filepath.Join(r.Dir("demo"), "data"), "current")
		if err := r.reset(t.Context(), mounts.checkRemoval); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(filepath.Join(old, "archive", "report")); err != nil || string(data) != "preserve" {
			t.Fatalf("changed independent directory: %q, %v", data, err)
		}
	}
}

func TestResetRetriesLegacyOnOriginalMount(t *testing.T) {
	r := Root(t.TempDir())
	fakeTools(t, r, "exit 0")
	old := r.legacyDemoDir()
	stage := filepath.Join(r.Dir(""), ".demo-reset-"+r.ID())
	sibling := filepath.Join(r.Dir("keep"), "report")
	put(t, sibling, "keep")
	put(t, filepath.Join(r.Dir("demo"), "data"), "current")
	putLegacyDemo(t, r, time.Now().UTC(), false)
	put(t, filepath.Join(old, "data"), "old")
	mounts := mountTable{r.Dir(""): "/instances"}
	err := r.reset(t.Context(), func(dirs ...string) error {
		if err := mounts.checkRemoval(dirs...); err != nil {
			return err
		}
		if _, err := os.Stat(old); errors.Is(err, os.ErrNotExist) {
			return context.Canceled // Interrupted after the atomic rename.
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	children, err := os.ReadDir(stage)
	if err != nil || len(children) != 1 || !children[0].IsDir() {
		t.Fatalf("legacy allocation must stay on the instances mount: %v, %v", children, err)
	}
	dir := filepath.Join(stage, children[0].Name())
	for _, name := range []string{"instance.json", "network.env"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	mount := filepath.Join(dir, "archive")
	mounts[mount] = "/reports"
	if err := r.reset(t.Context(), mounts.checkRemoval); err == nil || !strings.Contains(err.Error(), mount) {
		t.Fatalf("missed nested mount in interrupted reset: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "data")); err != nil || string(data) != "old" {
		t.Fatalf("changed legacy files: %q, %v", data, err)
	}
	delete(mounts, mount)
	for range 2 {
		if err := r.reset(t.Context(), mounts.checkRemoval); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{old, stage, r.Dir("demo")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("left %s: %v", path, err)
		}
	}
	if data, err := os.ReadFile(sibling); err != nil || string(data) != "keep" {
		t.Fatalf("changed sibling: %q, %v", data, err)
	}
}

func TestResetChecksLegacyStageBeforeStopping(t *testing.T) {
	for _, kind := range []string{"link", "unknown", "foreign", "temporary", "instance.json", "network.env", "mount"} {
		t.Run(kind, func(t *testing.T) {
			r := Root(t.TempDir())
			fakeTools(t, r, ": > docker-called")
			put(t, filepath.Join(string(r), "bin", "ps"), "#!/bin/sh\n: > ps-called\n")
			stage := filepath.Join(r.Dir(""), ".demo-reset-"+r.ID())
			mounts := mountTable{}
			created := time.Now().UTC()
			id := AllocationID(r.ID(), "demo", created)
			if kind == "foreign" {
				id = AllocationID("another-workspace", "demo", created)
			}
			allocation := legacyAllocation{created: created, id: id}
			dir := filepath.Join(stage, allocation.stageName())
			switch kind {
			case "link":
				dir = t.TempDir()
				if err := os.MkdirAll(r.Dir(""), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir, stage); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				dir = filepath.Join(stage, "other")
			case "temporary", "instance.json", "network.env":
				putLegacyDemo(t, r, created, true)
				if err := os.Mkdir(stage, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(r.legacyDemoDir(), dir); err != nil {
					t.Fatal(err)
				}
				if kind != "temporary" {
					// A single surviving temporary marker must still stop removal.
					if err := os.Remove(filepath.Join(dir, kind)); err != nil {
						t.Fatal(err)
					}
				}
			case "mount":
				mounts[stage] = "/external"
			}
			report := filepath.Join(dir, "report")
			put(t, report, "preserve")
			if err := r.reset(t.Context(), mounts.checkRemoval); err == nil || !strings.Contains(err.Error(), stage) {
				t.Fatalf("expected conflict at %s: %v", stage, err)
			}
			for _, tool := range []string{"ps", "docker"} {
				if _, err := os.Stat(filepath.Join(string(r), tool+"-called")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("called %s before checking stage: %v", tool, err)
				}
			}
			if data, err := os.ReadFile(report); err != nil || string(data) != "preserve" {
				t.Fatalf("changed report: %q, %v", data, err)
			}
		})
	}
}

func TestResetRejectsPersistentLabelForLegacyTemporaryDemo(t *testing.T) {
	const script = `
case "$1 $2" in
 "rm -f"|"network rm"|"volume rm") echo "$*" >> removed; exit 0;;
 "ps -a")
   if [ ! -f removed ]; then echo "current running demo false $CURRENT"; fi
   kind=container;;
 *) kind="$1";;
esac
if [ "$kind" = "$KIND" ]; then echo "legacy $kind demo $TEMPORARY $LEGACY"; fi`
	for _, kind := range []string{"container", "network", "volume"} {
		t.Run(kind, func(t *testing.T) {
			r := Root(t.TempDir())
			fakeTools(t, r, script)
			created := time.Now().UTC()
			id := putLegacyDemo(t, r, created, true)
			t.Setenv("CURRENT", AllocationID(r.ID(), "demo", created.Add(time.Minute)))
			t.Setenv("KIND", kind)
			t.Setenv("LEGACY", id)
			t.Setenv("TEMPORARY", "false")
			current := filepath.Join(r.Dir("demo"), "data", "t.db")
			put(t, current, "current")
			removed := filepath.Join(string(r), "removed")
			err := r.Reset(t.Context())
			if err == nil || !strings.Contains(err.Error(), kind+" legacy") || !strings.Contains(err.Error(), id) {
				t.Fatalf("expected Docker ownership conflict, got %v", err)
			}
			if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("issued a removal despite conflicting ownership", err)
			}
			if data, err := os.ReadFile(current); err != nil || string(data) != "current" {
				t.Fatalf("changed current demo: %q, %v", data, err)
			}

			t.Setenv("TEMPORARY", "true")
			if err := r.Reset(t.Context()); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(removed); err != nil || string(data) != "rm -f current\n" {
				t.Fatalf("unexpected Docker removals: %q, %v", data, err)
			}
			if _, err := os.Stat(r.Dir("demo")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("current demo survived retry", err)
			}
			if old, err := r.legacyDemo(); err != nil || !old.temporary || old.id != id {
				t.Fatal("lost legacy temporary allocation", old, err)
			}
		})
	}
}

func TestResetRetriesAfterEachStage(t *testing.T) {
	const script = `
case "$1" in
 ps) resource=container;;
 rm) resource=container;;
 *) resource="$1";;
esac
case "$1 $2" in
 "rm -f"|"network rm"|"volume rm")
   if [ "$FAULT" = "remove-$resource" ]; then echo 'permission denied' >&2; exit 1; fi
   if [ "$FAULT" != "residue" ]; then : > "$resource"; fi
   ;;
 *)
   if [ "$FAULT" = "query-$resource" ] || { [ "$FAULT" = "recheck" ] && [ ! -s volume ]; }; then
     echo "unavailable" >&2; exit 1
   fi
   if [ -s "$resource" ]; then echo "item-$resource $resource demo false $ALLOCATION"; fi
   ;;
esac`
	for _, fault := range []string{"query-volume", "remove-container", "remove-network", "remove-volume", "residue", "recheck"} {
		t.Run(fault, func(t *testing.T) {
			r := Root(t.TempDir())
			fakeTools(t, r, script)
			t.Setenv("ALLOCATION", strings.Repeat("a", 64))
			t.Setenv("FAULT", fault)
			for _, kind := range []string{"container", "network", "volume"} {
				put(t, filepath.Join(string(r), kind), "existing")
			}
			for _, file := range []string{"instance.json", "network.env", "serve.pid", "data/a.db", ".crypto-1/tmp"} {
				put(t, filepath.Join(r.Dir("demo"), file), "corrupt")
			}
			outside := filepath.Join(t.TempDir(), "safe")
			put(t, outside, "save")
			if err := os.Symlink(outside, filepath.Join(r.Dir("demo"), "linked")); err != nil {
				t.Fatal(err)
			}
			err := r.Reset(t.Context())
			if err == nil || fault == "residue" && !strings.Contains(err.Error(), "remains") || fault == "recheck" && !strings.Contains(err.Error(), "recheck") {
				t.Fatal(err)
			}
			if strings.HasPrefix(fault, "remove-") && !strings.Contains(err.Error(), "permission denied") {
				t.Fatal(err)
			}
			if fault == "query-volume" {
				if raw, err := os.ReadFile(filepath.Join(string(r), "container")); err != nil || string(raw) != "existing" {
					t.Fatal("deleted after failed scan")
				}
			}
			t.Setenv("FAULT", "")
			for range 2 {
				if err := r.Reset(t.Context()); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(r.Dir("demo")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				if locks, err := os.ReadDir(filepath.Join(string(r), ".local", "locks")); err != nil || len(locks) != 0 {
					t.Fatal(locks, err)
				}
			}
			if raw, err := os.ReadFile(outside); err != nil || string(raw) != "save" {
				t.Fatal("changed link target")
			}
		})
	}
}

func TestResetPreservesUnverifiedLegacyAndActiveForeground(t *testing.T) {
	r := Root(t.TempDir())
	fakeTools(t, r, "exit 0")
	legacy := filepath.Join(r.Dir(""), "demo")
	put(t, filepath.Join(legacy, "instance.json"), "foreign")
	put(t, filepath.Join(r.Dir("demo"), "data", "t.db"), "active")
	for _, path := range []string{filepath.Join(string(r), ".local", "locks", "foreground-demo"), filepath.Join(legacy, "foreground.lock")} {
		put(t, path, "")
		file, err := foregroundFile(path, "demo", syscall.LOCK_SH, os.O_RDWR)
		if err != nil {
			t.Fatal(err)
		}
		err = r.Reset(t.Context())
		file.Close()
		if err == nil || !strings.Contains(err.Error(), "Ctrl-C") {
			t.Fatal(err)
		}
		if _, err := os.Stat(r.Dir("demo")); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(legacy, "instance.json")); err != nil || string(raw) != "foreign" {
		t.Fatal("lost unverified directory")
	}
}

func TestResetRequiresAccessibleLegacyForegroundLock(t *testing.T) {
	r := Root(t.TempDir())
	fakeTools(t, r, ": > docker-called")
	marker := filepath.Join(r.Dir("demo"), "data", "t.db")
	put(t, marker, "current")
	path := filepath.Join(r.legacyDemoDir(), "foreground.lock")
	put(t, path, "")
	old, err := foregroundFile(path, "demo", syscall.LOCK_SH, os.O_RDONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()

	// Hide the legacy directory itself, not just its ownership records.
	parent := r.Dir("")
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(parent, 0700)
	if _, err := os.Lstat(r.legacyDemoDir()); err == nil {
		t.Skip("current user can traverse directories without search permission")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if err := r.Reset(t.Context()); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected failure inspecting the legacy directory, got %v", err)
	}
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := r.Reset(t.Context()); err == nil || !strings.Contains(err.Error(), "Ctrl-C") {
		t.Fatalf("lost foreground guard after restoring access: %v", err)
	}
	if _, err := os.Stat(filepath.Join(string(r), "docker-called")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reached Docker before confirming foreground exit: %v", err)
	}
	if raw, err := os.ReadFile(marker); err != nil || string(raw) != "current" {
		t.Fatalf("changed current demo: %q, %v", raw, err)
	}
	old.Close()
	if err := r.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
}
