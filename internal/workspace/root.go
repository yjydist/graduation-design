// Package workspace owns local instance paths, locks and resource identity.
// It must remain usable when the application and chaincode cannot build.
package workspace

import (
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Root is the physical project directory returned by FindRoot.
type Root string

// FindRoot identifies the checkout without requiring any Fabric assets.
func FindRoot(start string) (string, error) {
	path, err := physicalDir(start)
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

func physicalDir(start string) (string, error) {
	// Both CLIs start here. Ask the OS directly: os.Getwd may trust a
	// differently spelled PWD, and listing every ancestor can require extra permissions.
	if start == "." {
		return syscall.Getwd()
	}
	path, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return checkoutPath(resolved)
}

// EvalSymlinks preserves the caller's spelling on case-insensitive volumes.
// Use the directory entries for the entire path, including ancestors. Two
// distinct checkouts that differ only in case must still have different IDs.
func checkoutPath(path string) (string, error) {
	parent := filepath.Dir(path)
	if parent == path {
		return path, nil
	}
	dir, err := checkoutPath(parent)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	name := filepath.Base(path)
	for _, entry := range entries {
		if entry.Name() == name {
			return filepath.Join(dir, name), nil
		}
	}
	// Read file identities only for aliases, and never follow a sibling link.
	want, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if info, err := entry.Info(); err == nil && os.SameFile(info, want) {
				return filepath.Join(dir, entry.Name()), nil
			}
		}
	}
	return "", fmt.Errorf("cannot confirm workspace directory %s", path)
}

var validName = regexp.MustCompile("^[a-z][a-z0-9-]{0,31}$")

func ValidName(name string) bool { return validName.MatchString(name) }

func (r Root) ID() string { return fmt.Sprintf("%x", sha256.Sum256([]byte(r)))[:20] }

func AllocationID(workspace, name string, created time.Time) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(workspace+"/"+name+"/"+created.UTC().Format(time.RFC3339Nano))))
}

// Dir maps a validated name to its fixed location. An empty name denotes
// the parent of temporary and historical allocations.
func (r Root) Dir(name string) string {
	if name == "demo" {
		return filepath.Join(string(r), ".local", "demo", r.ID())
	}
	return filepath.Join(string(r), ".local", "instances", name)
}

func (r Root) legacyDemoDir() string { return filepath.Join(r.Dir(""), "demo") }

func (r Root) legacyStageDir() string { return filepath.Join(r.Dir(""), ".demo-reset-"+r.ID()) }

// ReservedOutputPaths excludes demo data and lock files from report storage.
// Shared startup locks are reserved even though reset never removes them.
func (r Root) ReservedOutputPaths() []string {
	return []string{
		r.Dir("demo"), r.legacyDemoDir(), r.legacyStageDir(),
		filepath.Join(r.lockDir(), instanceLockKey("demo")),
		filepath.Join(r.lockDir(), tokenLockKey("demo")),
		r.foregroundPath("demo"),
		filepath.Join(r.lockDir(), AllocationLockKey),
		filepath.Join(r.lockDir(), FabricToolsLockKey),
	}
}

// CheckDir rejects redirected paths even when the final directory is absent.
func (r Root) CheckDir(path string) error {
	relative, err := filepath.Rel(string(r), path)
	if err != nil || !filepath.IsLocal(relative) {
		return fmt.Errorf("outside workspace: %s", path)
	}
	dir := string(r)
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
	}
	return nil
}

// ReadFile does not follow a link in place of an ownership record.
func ReadFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected regular file: %s", path)
	}
	return os.ReadFile(path)
}

// Older CLIs also allowed a temporary allocation named demo. The zero value
// proves neither that it may be removed nor that its process can be ignored.
type legacyAllocation struct {
	id          string
	created     time.Time
	temporary   bool
	conflictIDs []string // Identify processes to report, never targets for removal.
}

func (a legacyAllocation) persistent() bool { return a.id != "" && !a.temporary }

// Missing or damaged records leave ownership unknown. An inaccessible
// directory can hide a live foreground lock, so discovery itself must fail.
func (r Root) legacyDemo() (legacyAllocation, error) {
	dir := r.legacyDemoDir()
	if err := r.CheckDir(dir); err != nil {
		return legacyAllocation{}, fmt.Errorf("inspect legacy demo directory: %w", err)
	}
	return r.legacyRecords(dir, legacyAllocation{}), nil
}

// Both records must agree on the allocation and its type. Only a verified
// staging name can stand in for a record already removed by a previous reset.
func (r Root) legacyRecords(dir string, staged legacyAllocation) legacyAllocation {
	var owner struct {
		Workspace string    `json:"workspace"`
		Name      string    `json:"name"`
		Ephemeral *bool     `json:"ephemeral"`
		CreatedAt time.Time `json:"createdAt"`
	}
	allocation := staged
	data, err := ReadFile(filepath.Join(dir, "instance.json"))
	if err == nil {
		if json.Unmarshal(data, &owner) != nil || owner.Workspace != r.ID() || owner.Name != "demo" || owner.Ephemeral == nil || owner.CreatedAt.IsZero() {
			return legacyAllocation{}
		}
		allocation = legacyAllocation{
			id:        AllocationID(r.ID(), "demo", owner.CreatedAt),
			created:   owner.CreatedAt.UTC(),
			temporary: *owner.Ephemeral,
		}
	} else if !errors.Is(err, os.ErrNotExist) || !staged.persistent() {
		return legacyAllocation{}
	}
	env, err := ReadFile(filepath.Join(dir, "network.env"))
	if errors.Is(err, os.ErrNotExist) && staged.persistent() {
		return allocation
	}
	if err != nil {
		return legacyAllocation{}
	}
	labels := make(map[string]string)
	for line := range strings.Lines(string(env)) {
		k, v, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		if !ok {
			return legacyAllocation{}
		}
		if strings.HasPrefix(k, "GRAD_") && k != "GRAD_PACKAGE_ID" {
			if _, duplicate := labels[k]; duplicate {
				return legacyAllocation{}
			}
			labels[k] = v
		}
	}
	temporary, hasFlag := labels["GRAD_EPHEMERAL"]
	id, hasID := labels["GRAD_ALLOCATION"]
	if len(labels) != 4 || !hasFlag || !hasID || labels["GRAD_WORKSPACE"] != r.ID() || labels["GRAD_INSTANCE"] != "demo" {
		return legacyAllocation{}
	}
	if id != allocation.id || temporary != strconv.FormatBool(allocation.temporary) {
		return legacyAllocation{conflictIDs: []string{allocation.id, id}}
	}
	return allocation
}
