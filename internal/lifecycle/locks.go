package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// lock returns the locked file at key. The caller releases the lock by closing it.
func (m Manager) lock(ctx context.Context, key string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Join(m.Root, ".local", "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, key)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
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
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if errors.Is(err, unix.EWOULDBLOCK) {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(10 * time.Millisecond):
				continue
			}
		}
		if errors.Is(err, unix.EINTR) {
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
	current, err := os.Stat(file.Name())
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
func (m Manager) unlock(name string, lock *os.File) {
	if _, err := os.Lstat(m.Dir(name)); errors.Is(err, os.ErrNotExist) {
		removeLock(lock)
	}
	lock.Close()
}

func (m Manager) lockInstance(ctx context.Context, name string) (*os.File, error) {
	if !instanceName.MatchString(name) {
		return nil, fmt.Errorf("invalid instance name %q", name)
	}
	return m.lock(ctx, "instance-"+name)
}

// foregroundLock is acquired under the instance lock. A foreground server holds
// its shared lock until its listeners and wallet have closed.
func (m Manager) foregroundLock(i Instance, mode int) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(m.Dir(i.Name), "foreground.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), mode|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("stop foreground domain processes for instance %s first", i.Name)
		}
		return nil, err
	}
	return file, nil
}

func (m Manager) requireNoForeground(i Instance) error {
	file, err := m.foregroundLock(i, unix.LOCK_EX)
	if err != nil {
		return err
	}
	return file.Close()
}

func removeLock(lock *os.File) error {
	err := os.Remove(lock.Name())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
