package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"grad/internal/workspace"
)

// With missing or unreadable metadata neither the allocation nor its
// temporary status is known. Protect every local resource bearing that name.
const (
	MissingMetadata = "missing-metadata"
	InvalidMetadata = "invalid-metadata"
)

type Status struct {
	Name              string `json:"name"`
	Ephemeral         bool   `json:"ephemeral"`
	State             string `json:"state"`
	Containers        int    `json:"containers"`
	RunningContainers int    `json:"runningContainers"`
	allocation        string
}

// localNames lists local allocations, excluding the former instances/demo.
// Pass an empty name for inventory or the name being reserved for port allocation.
func (m Manager) localNames(reserving string) ([]string, error) {
	var names []string
	// Include a conflicting demo path in ps so Load can report it.
	if err := m.home().CheckDir(m.Dir("demo")); err != nil {
		names = append(names, "demo")
	} else if _, err := os.Lstat(m.Dir("demo")); !errors.Is(err, os.ErrNotExist) {
		names = append(names, "demo")
	}
	if err := m.home().CheckDir(m.Dir("")); err != nil {
		// Only demo has its own directory outside the instances tree.
		if reserving == "demo" {
			return names, nil
		}
		return nil, err
	}
	dirs, err := os.ReadDir(m.Dir(""))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range dirs {
		if entry.IsDir() && entry.Name() != "demo" && workspace.ValidName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func (m Manager) List(ctx context.Context) ([]Status, error) {
	instances := make(map[string]Status)
	local, err := m.localNames("")
	if err != nil {
		return nil, err
	}
	for _, name := range local {
		i, err := m.Load(name)
		if err != nil {
			state := InvalidMetadata
			if errors.Is(err, os.ErrNotExist) {
				state = MissingMetadata
			}
			instances[name+"/"] = Status{Name: name, State: state}
			continue
		}
		row := Status{Name: i.Name, Ephemeral: i.Ephemeral, allocation: i.AllocationID()}
		if m.checkOwner(i) != nil {
			row.State = "unowned"
		} else {
			row.State = httpState(ctx, i, !i.Ephemeral, 500*time.Millisecond)
		}
		instances[row.Name+"/"+row.allocation] = row
	}
	resources, err := m.home().Resources(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, item := range resources {
		key := item.Name + "/" + item.Allocation
		if _, missing := instances[item.Name+"/"]; missing {
			key = item.Name + "/"
		}
		row, ok := instances[key]
		if !ok {
			row = Status{Name: item.Name, Ephemeral: item.Ephemeral, State: "orphaned", allocation: item.Allocation}
		}
		if item.Kind == "container" {
			row.Containers++
			if item.State == "running" {
				row.RunningContainers++
			}
		}
		instances[key] = row
	}
	names := make([]string, 0, len(instances))
	for name := range instances {
		names = append(names, name)
	}
	slices.Sort(names)
	statuses := make([]Status, 0, len(names))
	for _, name := range names {
		statuses = append(statuses, instances[name])
	}
	return statuses, nil
}

// ownedInstance distinguishes an absent allocation from a damaged directory.
// Missing metadata never authorizes stopping a process or deleting resources.
func (m Manager) ownedInstance(name string) (Instance, bool, error) {
	i, err := m.Load(name)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(m.Dir(name)); errors.Is(statErr, os.ErrNotExist) {
			return Instance{}, false, nil
		} else if statErr != nil {
			return Instance{}, false, statErr
		}
	}
	if err != nil {
		return Instance{}, false, fmt.Errorf("check foreground processes and restore instance %s metadata: %w", name, err)
	}
	return i, true, m.checkOwner(i)
}

// A missing deployment or an unused reservation cannot own live resources.
// An empty allocation checks every allocation with this name.
func (m Manager) checkNoResources(ctx context.Context, name, allocation string) error {
	pid, err := m.home().ServicePID(ctx, name, allocation)
	if err != nil {
		return err
	}
	if pid != 0 {
		return fmt.Errorf("instance %s has no matching deployment, service PID %d remains, restore the original metadata", name, pid)
	}
	resources, err := m.home().Resources(ctx, name)
	if err != nil {
		return err
	}
	for _, item := range resources {
		if allocation == "" || item.Allocation == allocation {
			return fmt.Errorf("no matching deployment for %s/%s, Docker %s=%s remains, check grad ps and restore the original metadata", name, item.Allocation, item.Kind, item.ID)
		}
	}
	return nil
}

func (m Manager) Down(ctx context.Context, name string) error {
	lock, err := m.home().LockRemoval(ctx, name)
	if err != nil {
		return err
	}
	defer m.home().Unlock(name, lock)
	i, exists, err := m.ownedInstance(name)
	if err != nil {
		return err
	}
	if err := m.home().RequireNoForeground(name); err != nil {
		return err
	}
	if !exists {
		return m.checkNoResources(ctx, name, "")
	}
	if err := m.checkDeployment(ctx, i); err != nil {
		return err
	}
	if i.RootPending {
		return nil
	}
	if err = m.stopInstanceService(ctx, i); err != nil {
		return err
	}
	_, err = m.fabric(ctx, i, "compose", "--profile", "registry", "stop")
	return err
}

// Destroy reclaims only an explicitly named, identifiable temporary allocation.
func (m Manager) Destroy(ctx context.Context, name string) error {
	if name == "" || name == "demo" {
		return errors.New("destroy requires --name <temporary instance>")
	}
	return m.destroy(ctx, name, "")
}

func (m Manager) DestroyCreated(ctx context.Context, i Instance) error {
	if !i.Ephemeral || i.CreatedAt.IsZero() {
		return nil
	}
	if err := m.checkOwner(i); err != nil {
		return err
	}
	return m.destroy(ctx, i.Name, i.AllocationID())
}

// Recheck the selected allocation after acquiring the same lock as Up.
func (m Manager) destroy(ctx context.Context, name, expected string) error {
	lock, err := m.home().LockRemoval(ctx, name)
	if err != nil {
		return err
	}
	defer m.home().Unlock(name, lock)
	current, exists, err := m.ownedInstance(name)
	if err != nil {
		return err
	}
	if !exists || expected != "" && current.AllocationID() != expected {
		return m.checkNoResources(ctx, name, expected)
	}
	if name == "demo" || !current.Ephemeral {
		return fmt.Errorf("destroy requires a temporary instance, refusing %s", name)
	}
	if err := m.home().RequireNoForeground(name); err != nil {
		return err
	}
	if err := m.checkDeployment(ctx, current); err != nil {
		return err
	}
	if !current.RootPending {
		if err := m.stopInstanceService(ctx, current); err != nil {
			return err
		}
	}
	tokenLock, err := m.home().LockTokens(ctx, name)
	if err != nil {
		return err
	}
	defer tokenLock.Close()
	if !current.RootPending {
		if err := m.home().RemoveTemporary(ctx, name, current.AllocationID()); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.RemoveAll(m.Dir(name)); err != nil {
		return err
	}
	return workspace.RemoveLock(tokenLock)
}
