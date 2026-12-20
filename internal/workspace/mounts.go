package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

// Linux bind mounts can share a device with their parent. Keep both the
// visible mount point and the underlying filesystem location for alias checks.
type mountTable map[string]string

func readMountInfo() (mountTable, error) {
	raw, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMountInfo(string(raw))
}

func parseMountInfo(mountinfo string) (mountTable, error) {
	decode := strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\")
	mounts := make(mountTable)
	for line := range strings.Lines(mountinfo) {
		fields := strings.SplitN(line, " ", 6)
		if len(fields) < 6 || !filepath.IsAbs(fields[3]) || !filepath.IsAbs(fields[4]) {
			return nil, errors.New("invalid /proc/self/mountinfo")
		}
		// major:minor, root within the filesystem, mount point.
		mounts[decode.Replace(fields[4])] = filepath.Join("/", fields[2], decode.Replace(fields[3]))
	}
	if _, ok := mounts["/"]; !ok {
		return nil, errors.New("missing root mount in /proc/self/mountinfo")
	}
	return mounts, nil
}

func within(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+"/")
}

func mountedPathError(path string) error {
	return fmt.Errorf("refusing to remove mount point %s, unmount it before retrying", path)
}

func (mounts mountTable) checkRemoval(dirs ...string) error {
	for point := range mounts {
		for _, dir := range dirs {
			if within(point, dir) {
				return mountedPathError(point)
			}
		}
	}
	return nil
}

// Check the roots themselves as well as nested volumes. RemoveAll can
// empty a mount before failing to remove the mount point.
func checkRemovalMounts(dirs ...string) error {
	if runtime.GOOS == "linux" {
		mounts, err := readMountInfo()
		if err != nil {
			return fmt.Errorf("inspect mounts before removal: %w", err)
		}
		return mounts.checkRemoval(dirs...)
	}
	// On macOS a mounted volume changes the device number. WalkDir
	// inspects the mount point before descending and never follows links.
	for _, dir := range dirs {
		parent, err := os.Stat(filepath.Dir(dir))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		device := parent.Sys().(*syscall.Stat_t).Dev
		err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
			if path == dir && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil || !entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Sys().(*syscall.Stat_t).Dev != device {
				return mountedPathError(path)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// OutputMountConflict identifies a reserved tree reached via a Linux bind
// mount. On other hosts the caller's file identity checks suffice.
func (r Root) OutputMountConflict(path string) (string, error) {
	if runtime.GOOS != "linux" {
		return "", nil
	}
	mounts, err := readMountInfo()
	if err != nil {
		return "", err
	}
	return mounts.outputConflict(r.ReservedOutputPaths(), path)
}

func (mounts mountTable) outputConflict(reserved []string, path string) (string, error) {
	location := func(name string) (string, error) {
		for parent := name; ; parent = filepath.Dir(parent) {
			if root, ok := mounts[parent]; ok {
				return filepath.Join(root, strings.TrimPrefix(name, parent)), nil
			}
			if parent == filepath.Dir(parent) {
				return "", fmt.Errorf("no mount for %s in /proc/self/mountinfo", name)
			}
		}
	}
	out, err := location(path)
	if err != nil {
		return "", err
	}
	for _, dir := range reserved {
		base, err := location(dir)
		if err != nil {
			return "", err
		}
		if within(out, base) {
			return dir, nil
		}
		// Keep reports independent of volumes mounted inside a demo, too.
		for point, root := range mounts {
			if within(point, dir) && within(out, root) {
				return dir, nil
			}
		}
	}
	return "", nil
}
