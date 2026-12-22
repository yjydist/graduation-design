package workspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

type Session struct {
	Name, Allocation string
	close            func() error
}

// Close cleans up after both normal completion and cancelled startup.
func (s *Session) Close() error { return s.close() }

// Lock the physical checkout itself. No lock file can be removed by cleanup.
func (r Root) lock(ctx context.Context) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(string(r)) {
		return nil, fmt.Errorf("expected absolute workspace root: %q", r)
	}
	f, err := os.OpenFile(string(r), syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("本工作区已有活动会话或正在清理, 请等待结束后重试")
		}
		return nil, err
	}
	if err := r.CheckDir(r.Dir("")); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

var sessionName = regexp.MustCompile(`^s-[a-f0-9]{16}$`)

func (r Root) allocation(name string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(r.ID()+"/"+name)))
}

const marker = ".allocation"

// Start never opens or reuses an existing allocation.
func (r Root) Start(ctx context.Context) (*Session, error) {
	lock, err := r.lock(ctx)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(r.Dir(""), 0700); err != nil {
		lock.Close()
		return nil, err
	}
	var nonce [8]byte
	rand.Read(nonce[:])
	name := fmt.Sprintf("s-%x", nonce)
	dir, allocation := r.Dir(name), r.allocation(name)
	if err := os.Mkdir(dir, 0700); err != nil {
		lock.Close()
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, marker), []byte(allocation), 0600); err != nil {
		lock.Close()
		return nil, err
	}
	return &Session{Name: name, Allocation: allocation, close: sync.OnceValue(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return errors.Join(r.remove(ctx, name), lock.Close())
	})}, nil
}

// Reset is explicit. Starting a new session never sweeps earlier runs.
func (r Root) Reset(ctx context.Context) error {
	lock, err := r.lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	dirs, err := os.ReadDir(r.Dir(""))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if dir.Name() == ".DS_Store" && dir.Type().IsRegular() {
			continue
		}
		err = errors.Join(err, r.remove(ctx, dir.Name()))
	}
	return err
}

func (r Root) checkOwner(name string) error {
	dir := r.Dir(name)
	if !sessionName.MatchString(name) {
		return fmt.Errorf("unknown session %q", name)
	}
	if err := r.CheckDir(dir); err != nil {
		return err
	}
	if err := CheckRemovalMounts(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, marker)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != 64 {
		return fmt.Errorf("invalid session marker %s", path)
	}
	id, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(id) != r.allocation(name) {
		return fmt.Errorf("unknown ownership for %s", dir)
	}
	return nil
}

func (r Root) remove(ctx context.Context, name string) error {
	if err := r.checkOwner(name); err != nil {
		return err
	}
	if err := r.removeDocker(ctx, name); err != nil {
		return fmt.Errorf("session %s: %w", name, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.checkOwner(name); err != nil {
		return err
	}
	// Retain the allocation marker while any deployed files remain.
	dir := r.Dir(name)
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.Name() != marker {
			if err := os.RemoveAll(filepath.Join(dir, file.Name())); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(filepath.Join(dir, marker)); err != nil {
		return err
	}
	return os.Remove(dir)
}
