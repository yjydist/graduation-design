// Package workspace owns temporary sessions and independent experiment reports.
// It must remain usable when the application and chaincode cannot build.
package workspace

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// Root is the physical project directory returned by FindRoot.
type Root string

// FindRoot identifies the checkout without requiring any Fabric assets.
func FindRoot() (string, error) {
	// The physical checkout determines ownership. PWD may name a symlink.
	path, err := syscall.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(path, "cmd", "grad-clean", "main.go")); err == nil {
			return path, nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", errors.New("cannot find the project root")
		}
		path = parent
	}
}

func (r Root) ID() string { return fmt.Sprintf("%x", sha256.Sum256([]byte(r)))[:20] }

// Dir maps a generated session name to its fixed location.
func (r Root) Dir(name string) string {
	return filepath.Join(string(r), ".local", "sessions", r.ID(), name)
}

// CheckDir rejects redirected paths even when the final directory is absent.
func (r Root) CheckDir(path string) error {
	relative, err := filepath.Rel(string(r), path)
	if err != nil || !filepath.IsLocal(relative) {
		return fmt.Errorf("outside workspace: %s", path)
	}
	dir := string(r)
	parent, err := os.Stat(dir)
	if err != nil {
		return err
	}
	var mounts mountTable
	if runtime.GOOS == "linux" {
		mounts, err = readMountInfo()
		if err != nil {
			return err
		}
	}
	for _, part := range strings.Split(relative, string(os.PathSeparator)) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("expected a directory, refusing link or file: %s", dir)
		}
		if _, mounted := mounts[dir]; mounted || info.Sys().(*syscall.Stat_t).Dev != parent.Sys().(*syscall.Stat_t).Dev {
			return fmt.Errorf("refusing redirected directory at mount point %s", dir)
		}
	}
	return nil
}
