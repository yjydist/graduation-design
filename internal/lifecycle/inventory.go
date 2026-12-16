package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"grad/internal/protocol"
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

func (m Manager) dockerFilters() []string {
	return []string{"--filter", "label=io.grad.managed=true", "--filter", "label=io.grad.workspace=" + m.workspace()}
}

func (m Manager) allocationFilters(name, allocation string) []string {
	return append(m.dockerFilters(), "--filter", "label=io.grad.instance="+name, "--filter", "label=io.grad.allocation="+allocation)
}

func (m Manager) List(ctx context.Context) ([]Status, error) {
	instances := make(map[string]Status)
	dirs, err := os.ReadDir(m.Dir(""))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range dirs {
		if !entry.IsDir() || !instanceName.MatchString(entry.Name()) {
			continue
		}
		i, err := m.Load(entry.Name())
		if err != nil {
			state := InvalidMetadata
			if errors.Is(err, os.ErrNotExist) {
				state = MissingMetadata
			}
			instances[entry.Name()+"/"] = Status{Name: entry.Name(), State: state}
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
	if err := m.inventory(ctx, instances, m.dockerFilters()); err != nil {
		return nil, err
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

// inventory groups managed Docker resources by allocation, including detached volumes.
func (m Manager) inventory(ctx context.Context, instances map[string]Status, filters []string) error {
	sources := [][]string{
		{"ps", "-a", "--format", `{{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} {{.State}} {{.Label "io.grad.allocation"}}`},
		{"network", "ls", "--format", `{{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} network {{.Label "io.grad.allocation"}}`},
		{"volume", "ls", "--format", `{{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} volume {{.Label "io.grad.allocation"}}`},
	}
	for _, args := range sources {
		raw, err := m.run(ctx, "docker", append(args, filters...))
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 4 || !instanceName.MatchString(fields[0]) || !protocol.ValidDigest(fields[3]) {
				continue
			}
			key := fields[0] + "/" + fields[3]
			// Without local metadata no allocation of this name is safe to detach.
			if _, missing := instances[fields[0]+"/"]; missing {
				key = fields[0] + "/"
			}
			row, ok := instances[key]
			if !ok {
				row = Status{Name: fields[0], Ephemeral: fields[1] == "true", State: "orphaned", allocation: fields[3]}
			}
			if fields[2] != "network" && fields[2] != "volume" {
				row.Containers++
				if fields[2] == "running" {
					row.RunningContainers++
				}
			}
			instances[key] = row
		}
	}
	return nil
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

func (m Manager) Down(ctx context.Context, name string) error {
	lock, err := m.lockInstance(ctx, name)
	if err != nil {
		return err
	}
	defer m.unlock(name, lock)
	i, exists, err := m.ownedInstance(name)
	if err != nil || !exists {
		return err
	}
	if err = m.stopInstanceService(ctx, i); err != nil {
		return err
	}
	// Fabric cannot be started until the root anchor has been published.
	if i.RootPending {
		return nil
	}
	if _, err := os.Stat(filepath.Join(m.Dir(name), "network.env")); err != nil {
		return fmt.Errorf("restore deployment configuration for %s: %w", name, err)
	}
	_, err = m.fabric(ctx, i, "compose", "--profile", "registry", "stop")
	return err
}

func (m Manager) Destroy(ctx context.Context, name string) error {
	return m.destroy(ctx, name, nil, false)
}

// DestroyCreated removes a temporary allocation only while its original metadata still owns the name.
func (m Manager) DestroyCreated(ctx context.Context, i Instance) error {
	if !i.Ephemeral || i.CreatedAt.IsZero() {
		return nil
	}
	if err := m.checkOwner(i); err != nil {
		return err
	}
	return m.destroy(ctx, i.Name, &Status{allocation: i.AllocationID()}, true)
}

// destroy rechecks a cleanup candidate under the instance lock before touching its resources.
func (m Manager) destroy(ctx context.Context, name string, candidate *Status, temporaryOnly bool) error {
	lock, err := m.lockInstance(ctx, name)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, exists, err := m.ownedInstance(name)
	if err != nil {
		return err
	}
	if exists {
		if candidate != nil {
			same := candidate.allocation == current.AllocationID()
			switch {
			case candidate.allocation == "":
				// Metadata was repaired since inventory.
				return nil
			case candidate.State == "orphaned":
				if same {
					return nil
				}
				// Orphans have no ownership of a same-named service or directory.
				return m.cleanupResources(ctx, name, candidate.allocation, temporaryOnly, true)
			case !same:
				return m.cleanupResources(ctx, name, candidate.allocation, temporaryOnly, false)
			case temporaryOnly && !current.Ephemeral:
				return nil
			}
		}
		if err := m.stopInstanceService(ctx, current); err != nil {
			return err
		}
		candidate = &Status{allocation: current.AllocationID()}
	} else if candidate == nil {
		detached := make(map[string]Status)
		if err := m.inventory(ctx, detached, append(m.dockerFilters(), "--filter", "label=io.grad.instance="+name)); err != nil {
			return err
		}
		if len(detached) > 1 {
			return fmt.Errorf("multiple detached allocations for %s, cannot select a single target", name)
		}
		for _, row := range detached {
			candidate = &row
		}
	}
	tokenLock, err := m.lock(ctx, "tokens-"+name)
	if err != nil {
		return err
	}
	defer tokenLock.Close()
	if candidate != nil && candidate.allocation != "" {
		// Automatic cleanup may discover a vanished directory. Report its
		// residual resources without silently converting it to an orphan.
		remove := exists || candidate.State == "orphaned"
		if err := m.cleanupResources(ctx, name, candidate.allocation, temporaryOnly, remove); err != nil {
			return err
		}
	}
	if exists {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.RemoveAll(m.Dir(name)); err != nil {
			return err
		}
	}
	// Waiters on an unlinked inode recheck the path and acquire the current lock.
	return errors.Join(removeLock(tokenLock), removeLock(lock))
}

func (m Manager) cleanupResources(ctx context.Context, name, allocation string, temporaryOnly, remove bool) error {
	if !protocol.ValidDigest(allocation) {
		return fmt.Errorf("invalid allocation for %s", name)
	}
	filters := m.allocationFilters(name, allocation)
	if temporaryOnly {
		filters = append(filters, "--filter", "label=io.grad.ephemeral=true")
	}
	var remaining []string
	for _, resources := range []struct {
		kind         string
		list, remove []string
	}{
		{"container", []string{"ps", "-aq"}, []string{"rm", "-f"}},
		{"network", []string{"network", "ls", "-q"}, []string{"network", "rm"}},
		{"volume", []string{"volume", "ls", "-q"}, []string{"volume", "rm"}},
	} {
		raw, err := m.run(ctx, "docker", append(resources.list, filters...))
		if err != nil {
			return fmt.Errorf("list resources for %s/%s: %w", name, allocation, err)
		}
		ids := strings.Fields(string(raw))
		if len(ids) == 0 {
			continue
		}
		if !remove {
			remaining = append(remaining, resources.kind+"="+strings.Join(ids, ","))
			continue
		}
		if _, err := m.run(ctx, "docker", append(resources.remove, ids...)); err != nil {
			return err
		}
	}
	if len(remaining) > 0 {
		return fmt.Errorf("allocation %s/%s changed, resources remain (%s), check grad ps", name, allocation, strings.Join(remaining, " "))
	}
	return nil
}

func (m Manager) Clean(ctx context.Context, all bool) error {
	rows, err := m.List(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.State == MissingMetadata || row.State == InvalidMetadata || (row.State != "unowned" && (all || row.Ephemeral)) {
			err = errors.Join(err, m.destroy(ctx, row.Name, &row, !all))
		}
	}
	return err
}
