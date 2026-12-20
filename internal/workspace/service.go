package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ServiceCommand is also the identity checked when no local files survive.
func (r Root) ServiceCommand(name, allocation string) *exec.Cmd {
	return exec.Command(filepath.Join(string(r), "build", "grad"), "serve", "--name", name, "--workspace", r.ID(), "--allocation", allocation)
}

// Keep the verified legacy allocation for the final process check, when the
// original ownership records have already been removed.
type serviceTarget struct {
	name, allocation string
	legacy           legacyAllocation
	currentOnly      bool
}

func (r Root) services(name, allocation string) (serviceTarget, error) {
	target := serviceTarget{name: name, allocation: allocation}
	var err error
	if name == "demo" && allocation == "" {
		target.legacy, err = r.legacyDemo()
	}
	return target, err
}

// Do not put a snapshot of unrelated command lines in error output.
func (r Root) processes(ctx context.Context, target serviceTarget) ([]int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// In the C locale ps escapes non-ASCII paths. Both views must preserve
	// the executable's UTF-8 spelling for an exact ownership check.
	ps := func(args ...string) ([]byte, error) {
		return r.Run(ctx, "ps", args, "LC_ALL=C.UTF-8")
	}
	raw, err := ps("-axww", "-o", "pid=,args=")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("ps: %w: %s", exit, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("ps: %w", err)
	}
	name := target.name
	command := r.ServiceCommand(name, "")
	prefix := " " + strings.Join(command.Args[1:], " ")
	role := " serve --name " + name + " "
	legacy := role + "--allocation "
	var pids []int
	for line := range strings.Lines(string(raw)) {
		first, args, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		args = strings.TrimSpace(args)
		// The executable path can contain spaces and the instance itself
		// can be named "serve". Match the command and name together.
		start := strings.LastIndex(args, role)
		if start <= 0 {
			continue
		}
		binary, flags := args[:start], args[start:]
		id, managed := strings.CutPrefix(flags, prefix)
		if !managed {
			if id, ok = strings.CutPrefix(flags, legacy); target.currentOnly || !ok {
				continue
			}
		}
		if target.allocation != "" && id != target.allocation {
			continue
		}
		validID := validAllocation.MatchString(id)
		if !managed && validID && slices.Contains(target.legacy.conflictIDs, id) {
			return nil, fmt.Errorf("cannot confirm ownership of legacy demo service PID %s for allocation %s, stop it in its original workspace", first, id)
		}
		// A matching allocation ties an old service to this operation even
		// when its executable path only permits reporting the PID.
		identified := managed || id == target.allocation || id == target.legacy.id
		if binary != command.Path && (!validID || !identified) {
			continue
		}
		pid, err := strconv.Atoi(first)
		if err != nil || pid < 2 || !validID {
			return nil, fmt.Errorf("cannot verify %s service PID %s", name, first)
		}
		if !managed && name == "demo" {
			if id != target.legacy.id {
				return nil, fmt.Errorf("cannot confirm legacy demo service PID %d, stop it in its original workspace", pid)
			}
			if target.legacy.temporary {
				continue
			}
		}
		// The executable is independent of argv[0]. A rebuilt binary may no
		// longer have the same inode, but must have run from this workspace.
		var path string
		if runtime.GOOS == "linux" {
			path, err = os.Readlink("/proc/" + first + "/exe")
			path = strings.TrimSuffix(path, " (deleted)")
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
		} else {
			var out []byte
			out, err = ps("-ww", "-p", first, "-o", "comm=")
			path = strings.TrimSpace(string(out))
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1 && path == "" && len(exit.Stderr) == 0 {
				continue
			}
		}
		if err != nil {
			return nil, fmt.Errorf("inspect %s service PID %d, stop it in its original workspace: %w", name, pid, err)
		}
		if binary != command.Path || path != command.Path {
			return nil, fmt.Errorf("cannot confirm executable for %s service PID %d, stop it in its original workspace", name, pid)
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

// RequireNoManagedDemo guards a new reservation when the demo directory is
// missing. Only workspace-marked services use this directory.
func (r Root) RequireNoManagedDemo(ctx context.Context) error {
	pids, err := r.processes(ctx, serviceTarget{name: "demo", currentOnly: true})
	if err != nil {
		return err
	}
	if len(pids) != 0 {
		return fmt.Errorf("demo service PID %d remains, restore the original demo directory or reset the demo", pids[0])
	}
	return nil
}

// ServicePID checks the live process table, never trusting a stale PID file.
func (r Root) ServicePID(ctx context.Context, name, allocation string) (int, error) {
	target, err := r.services(name, allocation)
	if err != nil {
		return 0, err
	}
	pids, err := r.processes(ctx, target)
	if err != nil || len(pids) == 0 {
		return 0, err
	}
	if len(pids) != 1 {
		return 0, fmt.Errorf("multiple %s services: %v", name, pids)
	}
	return pids[0], nil
}

// StopServices waits for graceful order and HTTP shutdown before returning.
// Only a demo reset may select every allocation in this workspace.
func (r Root) StopServices(ctx context.Context, name, allocation string) error {
	if allocation == "" && name != "demo" {
		return errors.New("missing temporary allocation")
	}
	target, err := r.services(name, allocation)
	if err != nil {
		return err
	}
	return r.stopServices(ctx, target)
}

func (r Root) stopServices(ctx context.Context, target serviceTarget) error {
	pids, err := r.processes(ctx, target)
	if err != nil {
		return err
	}
	for _, pid := range pids {
		active := func(ctx context.Context) (bool, error) {
			current, err := r.processes(ctx, target)
			for _, p := range current {
				if p == pid {
					return true, nil
				}
			}
			return false, err
		}
		process, err := os.FindProcess(pid)
		if err != nil {
			return err
		}
		running, err := active(ctx)
		if err == nil && running && ctx.Err() == nil {
			err = process.Signal(syscall.SIGTERM)
			if errors.Is(err, os.ErrProcessDone) {
				err = nil
			}
		}
		process.Release()
		if err == nil && running {
			err = WaitServiceExit(ctx, active)
		}
		if err != nil {
			return fmt.Errorf("stop %s service PID %d: %w", target.name, pid, err)
		}
	}
	return ctx.Err()
}

// Wait for confirmed exit before removing the PID or stopping Fabric.
func WaitServiceExit(ctx context.Context, running func(context.Context) (bool, error)) error {
	// B drains its order and HTTP first, then A/C/T drain in parallel.
	// Leave time for wallet cleanup and the final process check.
	const grace = 30 * time.Second
	wait, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		active, err := running(wait)
		if err != nil || !active {
			return err
		}
		select {
		case <-wait.Done():
			return wait.Err()
		case <-ticker.C:
		}
	}
}
