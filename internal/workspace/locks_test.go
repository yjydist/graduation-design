package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

func TestInstanceLockRejectsRetiredInode(t *testing.T) {
	manager := Root(t.TempDir())
	old, err := manager.LockInstance(t.Context(), "rebuild")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	waiter, err := os.OpenFile(old.Name(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close()
	if err := os.Remove(old.Name()); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := manager.LockInstance(t.Context(), "rebuild")
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if matched, err := lockCurrentFile(t.Context(), waiter); err != nil || matched {
		t.Fatalf("retired inode check = %v, %v", matched, err)
	}
}

func TestInstanceLockSerializesConcurrentRebuild(t *testing.T) {
	manager := Root(t.TempDir())
	var active atomic.Int32
	var workers sync.WaitGroup
	start := make(chan struct{})
	for range 20 {
		workers.Go(func() {
			<-start
			lock, err := manager.LockInstance(t.Context(), "rebuild")
			if err != nil {
				t.Error(err)
				return
			}
			defer lock.Close()
			if active.Add(1) != 1 {
				t.Error("concurrent critical sections for the same instance")
			}
			runtime.Gosched()
			active.Add(-1)
			// Mirror Destroy's final step to exercise waiters across inode changes.
			if err := os.Remove(lock.Name()); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	workers.Wait()
	if _, err := os.Stat(filepath.Join(string(manager), ".local", "locks", "instance-rebuild")); !os.IsNotExist(err) {
		t.Fatalf("instance lock remained after concurrent cleanup: %v", err)
	}
}
