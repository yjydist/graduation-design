package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Shared lock keys are also reserved before the first instance is created.
const (
	AllocationLockKey  = "allocation"
	FabricToolsLockKey = "fabric-tools"
)

func (r Root) lockDir() string           { return filepath.Join(string(r), ".local", "locks") }
func instanceLockKey(name string) string { return "instance-" + name }
func tokenLockKey(name string) string    { return "tokens-" + name }

// Lock returns the locked file at key. The caller releases the lock by closing it.
func (r Root) Lock(ctx context.Context, key string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := r.lockDir()
	if err := r.CheckDir(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, key)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, err
		}
		current, err := lockCurrentFile(ctx, file)
		if err == nil && current {
			return file, nil
		}
		if err := errors.Join(err, file.Close()); err != nil {
			return nil, err
		}
	}
}

// lockCurrentFile checks the inode after acquiring flock, since a destroy
// operation may have unlinked the file while this caller waited for it.
func lockCurrentFile(ctx context.Context, file *os.File) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if errors.Is(err, syscall.EWOULDBLOCK) {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(10 * time.Millisecond):
				continue
			}
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		break
	}
	locked, err := file.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Lstat(file.Name())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(locked, current), ctx.Err()
}

// A client already queued when the allocation was destroyed can recreate an
// empty lock. Retire that inode only while still holding it.
func (r Root) Unlock(name string, lock *os.File) {
	if _, err := os.Lstat(r.Dir(name)); errors.Is(err, os.ErrNotExist) {
		RemoveLock(lock)
	}
	lock.Close()
}

func (r Root) LockInstance(ctx context.Context, name string) (*os.File, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("invalid instance name %q", name)
	}
	return r.Lock(ctx, instanceLockKey(name))
}

// LockTokens serializes credential access with allocation removal.
func (r Root) LockTokens(ctx context.Context, name string) (*os.File, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("invalid instance name %q", name)
	}
	return r.Lock(ctx, tokenLockKey(name))
}

func (r Root) foregroundPath(name string) string {
	if name == "demo" {
		return filepath.Join(r.lockDir(), "foreground-demo")
	}
	return filepath.Join(r.Dir(name), "foreground.lock")
}

// ForegroundLock is acquired under the instance lock. A foreground server holds
// its shared lock until its listeners and wallet have closed.
func (r Root) ForegroundLock(name string, mode int) (*os.File, error) {
	return foregroundFile(r.foregroundPath(name), name, mode, os.O_CREATE|os.O_RDWR)
}

func foregroundFile(path, name string, mode, flags int) (*os.File, error) {
	file, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(file.Fd()), mode|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("stop foreground domain processes for instance %s first (Ctrl-C in grad serve)", name)
		}
		return nil, err
	}
	return file, nil
}

func (r Root) RequireNoForeground(name string) error {
	// The instance lock excludes new foreground servers. Do not create a
	// lock in a directory whose deployment ownership is still being checked.
	file, err := foregroundFile(r.foregroundPath(name), name, syscall.LOCK_EX, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

func RemoveLock(lock *os.File) error {
	err := os.Remove(lock.Name())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// LockRemoval pins the target directory while waiting for the instance
// lock. A newly created directory cannot reuse the open directory's inode.
func (r Root) LockRemoval(ctx context.Context, name string) (*os.File, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("invalid instance name %q", name)
	}
	dir := r.Dir(name)
	if err := r.CheckDir(dir); err != nil {
		return nil, err
	}
	previous, err := os.OpenFile(dir, syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var before os.FileInfo
	if previous != nil {
		defer previous.Close()
		before, err = previous.Stat()
		if err != nil {
			return nil, err
		}
	}
	lock, err := r.LockInstance(ctx, name)
	if err != nil {
		return nil, err
	}
	if err = r.CheckDir(dir); err == nil {
		current, statErr := os.Lstat(dir)
		switch {
		case errors.Is(statErr, os.ErrNotExist):
		case statErr != nil:
			err = statErr
		case before == nil || !os.SameFile(before, current):
			err = fmt.Errorf("%s allocation changed while waiting for %s, inspect grad ps", name, lock.Name())
		}
	}
	if err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}
