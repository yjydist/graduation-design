package exp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"grad/internal/lifecycle"
)

// Keep the requested and physical names for the reservation check. Resolve
// each prefix before ".." so Join cannot discard a link without following it.
func outputPaths(base, path string) (string, string, error) {
	if filepath.IsAbs(path) {
		base = string(filepath.Separator)
	}
	for part := range strings.SplitSeq(path, string(filepath.Separator)) {
		if part == ".." {
			// Require search permission even when leaving an existing
			// directory. Missing directories can still be folded away.
			if _, err := os.Stat(base + "/.."); err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", "", err
			}
			resolved, err := resolveOutput(base)
			if err != nil {
				return "", "", err
			}
			base = resolved
		}
		base = filepath.Join(base, part)
	}
	actual, err := resolveOutput(base)
	return base, actual, err
}

// Lstat keeps dangling links visible so EvalSymlinks can reject them.
func resolveOutput(path string) (string, error) {
	for parent := path; ; parent = filepath.Dir(parent) {
		_, err := os.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) && parent != filepath.Dir(parent) {
			continue
		}
		if err != nil {
			return "", err
		}
		resolved, err := filepath.EvalSymlinks(parent)
		if err != nil {
			return "", err
		}
		return filepath.Join(resolved, strings.TrimPrefix(path, parent)), nil
	}
}

// Compare whole names only after matching a real ancestor. EqualFold also
// covers aliases such as long s that lowercasing leaves unchanged.
func insideDir(dir, path string) bool {
	for ; ; path = filepath.Dir(path) {
		if strings.EqualFold(dir, path) {
			return true
		}
		if path == filepath.Dir(path) {
			return false
		}
	}
}

func outputConflict(path, reserved string) error {
	return fmt.Errorf("--out %s conflicts with reserved path %s, use --out .local/experiments", path, reserved)
}

type outputReservation struct {
	path, base string
	info       os.FileInfo
}

// A reset can remove the demo directory or lock after Lstat. Keep the
// ancestors up to the checkout so the reserved suffix still matches across
// mount aliases even when the original inode has disappeared. Skip blocked
// ancestors here only. The output's own ancestors must be accessible.
func outputReservations(manager lifecycle.Manager) ([]outputReservation, error) {
	var entries []outputReservation
	for _, path := range manager.ReservedOutputPaths() {
		for base := path; ; base = filepath.Dir(base) {
			info, err := os.Lstat(base)
			if err == nil {
				entries = append(entries, outputReservation{path, base, info})
			} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) &&
				!errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.ELOOP) {
				return nil, err
			}
			if base == manager.Root || base == filepath.Dir(base) {
				break
			}
		}
	}
	return entries, nil
}

func checkOutput(entries []outputReservation, paths ...string) error {
	for _, path := range paths {
		for parent := path; ; parent = filepath.Dir(parent) {
			candidate, err := os.Lstat(parent)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			for _, entry := range entries {
				if err == nil && os.SameFile(entry.info, candidate) &&
					insideDir(entry.path, filepath.Join(entry.base, strings.TrimPrefix(path, parent))) {
					return outputConflict(path, entry.path)
				}
			}
			if parent == filepath.Dir(parent) {
				break
			}
		}
	}
	return nil
}

// Each run gets its own batch, outside demo data and workspace locks.
func newRunDirectory(manager lifecycle.Manager, root string) (string, error) {
	root, actual, err := outputPaths(manager.Root, root)
	if err != nil {
		return "", fmt.Errorf("resolve --out: %w, use --out .local/experiments", err)
	}
	entries, err := outputReservations(manager)
	if err != nil {
		return "", err
	}
	if err := checkOutput(entries, root, actual); err != nil {
		return "", err
	}
	if conflict, err := manager.OutputMountConflict(actual); err != nil {
		return "", fmt.Errorf("check --out mounts: %w", err)
	} else if conflict != "" {
		return "", outputConflict(actual, conflict)
	}
	if err := os.MkdirAll(actual, 0o755); err != nil {
		return "", err
	}
	return os.MkdirTemp(actual, "run-")
}
