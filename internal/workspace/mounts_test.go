package workspace

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRemovalMountBoundaries(t *testing.T) {
	// A bind mount has the same major:minor as the containing directory.
	mounts, err := parseMountInfo("1 0 0:1 / / rw - ext4 /dev/sda rw\n" +
		"2 1 0:1 /reports /demo/archive\\040files rw - ext4 /dev/sda rw\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/demo", "/demo/archive files"} {
		if err := mounts.checkRemoval(dir); err == nil || !strings.Contains(err.Error(), "/demo/archive files") {
			t.Fatalf("missed bind mount in %s: %v", dir, err)
		}
	}
	if err := mounts.checkRemoval("/dem", "/demo/archive", "/demo-other"); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "malformed", "2 1 0:1 /reports /demo rw - ext4 /dev/sda rw\n"} {
		if _, err := parseMountInfo(invalid); err == nil {
			t.Fatalf("accepted incomplete mount table %q", invalid)
		}
	}
}

func TestSystemMountDetected(t *testing.T) {
	// Read-only check against a real mount, without mount privileges.
	dir := "/dev"
	if runtime.GOOS == "linux" {
		dir = "/proc"
	}
	if err := CheckRemovalMounts(dir); err == nil || !strings.Contains(err.Error(), "mount point "+dir) {
		t.Fatalf("missed %s: %v", dir, err)
	}
}

func TestExperimentOutputBindMounts(t *testing.T) {
	m := Root("/project")
	reserved := []string{"/project/.local/demo", "/project/.local/instances", "/project/.local/sessions"}
	// The checkout and the aliases are different mounts of the same device.
	// Neither demo directory itself is visible above the aliased subdirectory.
	info := `10 1 0:1 / / rw - overlay overlay rw
11 10 0:2 /work\040tree /project rw - ext4 /dev/sda rw
12 10 0:2 /work\040tree/.local/demo/` + m.ID() + `/data /alias rw - ext4 /dev/sda rw
13 10 0:2 /work\040tree/.local/instances/demo/data /legacy\040alias rw - ext4 /dev/sda rw
14 10 0:2 /work\040tree/.local/experiments-other /reports rw - ext4 /dev/sda rw
15 10 0:3 /work\040tree/.local/instances/demo/data /separate rw - ext4 /dev/sdb rw
16 14 0:2 /work\040tree/.local/instances/demo/data /reports/nested rw - ext4 /dev/sda rw
17 11 0:4 /archive /project/.local/instances/demo/storage rw - ext4 /dev/sdc rw
18 10 0:4 /archive/old /external rw - ext4 /dev/sdc rw
19 10 0:4 /archive-other /external-other rw - ext4 /dev/sdc rw
20 10 0:2 /work\040tree/.local/sessions /sessions rw - ext4 /dev/sda rw
21 10 0:2 /work\040tree/.local /ancestor rw - ext4 /dev/sda rw
22 10 0:2 /work\040tree/.local/instances/verify-42 /temp rw - ext4 /dev/sda rw
`
	mounts, err := parseMountInfo(info)
	if err != nil {
		t.Fatal(err)
	}
	for _, mount := range []string{"/alias", "/legacy alias", "/reports/nested", "/external", "/sessions", "/temp"} {
		for _, path := range []string{mount, filepath.Join(mount, "missing/reports")} {
			conflict, err := mounts.outputConflict(reserved, path)
			if err != nil || conflict == "" {
				t.Errorf("expected conflict for %s, got %v", path, err)
			}
		}
	}
	if conflict, err := mounts.outputConflict(reserved, "/ancestor"); err != nil || conflict == "" {
		t.Fatal("missed parent bind", err)
	}
	for _, path := range []string{"/reports", "/reports/nested-other", "/external-other", "/separate/data", "/alias-other", "/project/.local/experiments"} {
		if conflict, err := mounts.outputConflict(reserved, path); err != nil || conflict != "" {
			t.Errorf("independent directory %s: conflict %q, %v", path, conflict, err)
		}
	}
}
