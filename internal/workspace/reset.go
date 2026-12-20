package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Reset removes only this workspace's default demo. All discovery and
// verification runs under the same exclusion as startup and fault drills.
// A retry starts from what still exists, independent of deployment metadata.
func (r Root) Reset(ctx context.Context) error {
	return r.reset(ctx, checkRemovalMounts)
}

func (r Root) reset(ctx context.Context, checkMounts func(...string) error) error {
	const name = "demo"
	dir := r.Dir(name)
	lock, err := r.LockRemoval(ctx, name)
	if err != nil {
		return err
	}
	defer lock.Close()
	foreground, err := r.ForegroundLock(name, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer foreground.Close()
	target, err := r.services(name, "")
	if err != nil {
		return err
	}
	oldDir, stage := r.legacyDemoDir(), r.legacyStageDir()
	if err := r.checkLegacyStage(target.legacy); err != nil {
		return err
	}
	dirs := []string{dir, stage}
	if target.legacy.persistent() {
		dirs = append(dirs, oldDir)
	}
	if err := checkMounts(dirs...); err != nil {
		return err
	}
	// An old foreground process can outlive its metadata. Only a proven
	// temporary directory is independent of the demo being reset.
	if !target.legacy.temporary {
		old, err := foregroundFile(filepath.Join(oldDir, "foreground.lock"), name, syscall.LOCK_EX, os.O_RDONLY)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if old != nil {
			defer old.Close()
		}
	}
	if err := r.stopServices(ctx, target); err != nil {
		return fmt.Errorf("stop demo: %w", err)
	}
	tokens, err := r.LockTokens(ctx, name)
	if err != nil {
		return err
	}
	defer tokens.Close()
	items, err := r.Resources(ctx, name)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.Ephemeral {
			continue
		}
		if target.legacy.temporary && item.Allocation == target.legacy.id {
			return fmt.Errorf("Docker %s %s marks legacy temporary allocation demo/%s as persistent, check io.grad.ephemeral before retrying", item.Kind, item.ID, item.Allocation)
		}
		// After directory loss, a Docker label may be the only link to a
		// legacy service. It can block removal but never authorize a signal.
		if item.Allocation != target.legacy.id {
			target.legacy.conflictIDs = append(target.legacy.conflictIDs, item.Allocation)
		}
	}
	if err := r.requireDemoStopped(ctx, target); err != nil {
		return err
	}
	if target.legacy.persistent() {
		if err := os.MkdirAll(stage, 0700); err != nil {
			return err
		}
	}
	if err := r.removeResources(ctx, items, ""); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.CheckDir(dir); err != nil {
		return err
	}
	if target.legacy.persistent() {
		if err := checkMounts(dirs...); err != nil {
			return err
		}
		if err := r.stageLegacyDemo(target.legacy); err != nil {
			return err
		}
	}
	if err := r.checkLegacyStage(legacyAllocation{}); err != nil {
		return err
	}
	if err := checkMounts(dir, stage); err != nil {
		return err
	}
	for _, path := range []string{stage, dir} {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove demo files at %s: %w", path, err)
		}
	}
	if err := r.verifyReset(ctx, target); err != nil {
		return err
	}
	return errors.Join(RemoveLock(tokens), RemoveLock(foreground), RemoveLock(lock))
}

// Keep the rename on the original mount even when instances and the current
// demo live on different filesystems. Never move an unverified replacement.
func (r Root) stageLegacyDemo(expected legacyAllocation) error {
	if err := r.checkLegacyStage(expected); err != nil {
		return err
	}
	old, err := r.legacyDemo()
	if err != nil {
		return err
	}
	if !old.persistent() || old.id != expected.id {
		return fmt.Errorf("legacy demo allocation changed at %s", r.legacyDemoDir())
	}
	return os.Rename(r.legacyDemoDir(), filepath.Join(r.legacyStageDir(), old.stageName()))
}

const stageTime = "20060102T150405.000000000Z"

func (a legacyAllocation) stageName() string {
	return a.created.Format(stageTime) + "_" + a.id
}

// Only the atomic rename creates a staged allocation. Its name survives
// partial deletion of both original records. Any remaining record must agree.
func (r Root) checkLegacyStage(incoming legacyAllocation) error {
	stage := r.legacyStageDir()
	if err := r.CheckDir(stage); err != nil {
		return err
	}
	entries, err := os.ReadDir(stage)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		dir := filepath.Join(stage, entry.Name())
		stamp, _, _ := strings.Cut(entry.Name(), "_")
		created, err := time.Parse(stageTime, stamp)
		staged := legacyAllocation{id: AllocationID(r.ID(), "demo", created), created: created}
		if !entry.IsDir() || err != nil || created.IsZero() || staged.stageName() != entry.Name() {
			return fmt.Errorf("cannot verify staged legacy demo at %s", dir)
		}
		if old := r.legacyRecords(dir, staged); !old.persistent() || old.id != staged.id {
			return fmt.Errorf("conflicting legacy demo records at %s", dir)
		}
		if incoming.persistent() && incoming.id == staged.id {
			return fmt.Errorf("duplicate legacy demo allocation at %s", dir)
		}
	}
	return nil
}

func (r Root) requireDemoStopped(ctx context.Context, target serviceTarget) error {
	pids, err := r.processes(ctx, target)
	if err != nil {
		return fmt.Errorf("recheck demo services: %w", err)
	}
	if len(pids) > 0 {
		return fmt.Errorf("demo services remain: %v", pids)
	}
	return nil
}

func (r Root) verifyReset(ctx context.Context, target serviceTarget) error {
	if err := r.requireDemoStopped(ctx, target); err != nil {
		return err
	}
	items, err := r.Resources(ctx, "demo")
	if err != nil {
		return fmt.Errorf("recheck demo resources: %w", err)
	}
	for _, item := range items {
		if !item.Ephemeral {
			return fmt.Errorf("demo Docker %s %s remains", item.Kind, item.ID)
		}
	}
	for _, dir := range []string{r.Dir("demo"), r.legacyStageDir()} {
		if err := r.CheckDir(dir); err != nil {
			return err
		}
		if _, err := os.Lstat(dir); err == nil {
			return fmt.Errorf("demo directory %s remains", dir)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	legacy, err := r.legacyDemo()
	if err != nil {
		return fmt.Errorf("verify reset: %w", err)
	}
	if legacy.persistent() {
		return fmt.Errorf("legacy demo allocation %s remains", legacy.id)
	}
	return ctx.Err()
}
