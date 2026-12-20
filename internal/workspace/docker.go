package workspace

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Resource struct {
	Name, Allocation, Kind, ID, State string
	Ephemeral                         bool
}

var validAllocation = regexp.MustCompile("^[0-9a-f]{64}$")
var validResource = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]*$")

func (r Root) filters(name string) []string {
	args := []string{"--filter", "label=io.grad.managed=true", "--filter", "label=io.grad.workspace=" + r.ID()}
	if name != "" {
		args = append(args, "--filter", "label=io.grad.instance="+name)
	}
	return args
}

func (r Root) docker(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return r.Run(ctx, "docker", args)
}

// Resources queries each resource class directly, including detached networks
// and volumes. A failed or ambiguous query never authorizes a partial deletion.
func (r Root) Resources(ctx context.Context, name string) ([]Resource, error) {
	var result []Resource
	const labels = `{{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} {{.Label "io.grad.allocation"}}`
	for _, query := range []struct {
		kind string
		args []string
	}{
		{"container", []string{"ps", "-a", "--no-trunc", "--format", "{{.ID}} {{.State}} " + labels}},
		{"network", []string{"network", "ls", "--no-trunc", "--format", "{{.ID}} network " + labels}},
		{"volume", []string{"volume", "ls", "--format", "{{.Name}} volume " + labels}},
	} {
		raw, err := r.docker(ctx, append(query.args, r.filters(name)...)...)
		if err != nil {
			return nil, fmt.Errorf("list Docker %s for %s: %w", query.kind, name, err)
		}
		for line := range strings.Lines(string(raw)) {
			f := strings.Split(strings.TrimSuffix(line, "\n"), " ")
			if len(f) != 5 || !validResource.MatchString(f[0]) || !ValidName(f[2]) ||
				(name != "" && name != f[2]) || (f[3] != "true" && f[3] != "false") ||
				!validAllocation.MatchString(f[4]) {
				return nil, fmt.Errorf("Docker %s %q has ambiguous ownership", query.kind, f[0])
			}
			result = append(result, Resource{ID: f[0], Kind: query.kind, State: f[1], Name: f[2], Ephemeral: f[3] == "true", Allocation: f[4]})
		}
	}
	return result, nil
}

// CheckTemporary rejects conflicting ownership before a service is stopped
// or its deployment files are written. Removal repeats the scan after shutdown.
func (r Root) CheckTemporary(ctx context.Context, name, allocation string) error {
	_, err := r.temporaryResources(ctx, name, allocation)
	return err
}

func (r Root) temporaryResources(ctx context.Context, name, allocation string) ([]Resource, error) {
	if !ValidName(name) || name == "demo" || !validAllocation.MatchString(allocation) {
		return nil, fmt.Errorf("invalid temporary allocation %q", name)
	}
	items, err := r.Resources(ctx, name)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if item.Allocation == allocation && !item.Ephemeral {
			return nil, fmt.Errorf("Docker %s %s marks allocation %s/%s as persistent, check grad ps", item.Kind, item.ID, name, allocation)
		}
	}
	return items, nil
}

func (r Root) RemoveTemporary(ctx context.Context, name, allocation string) error {
	items, err := r.temporaryResources(ctx, name, allocation)
	if err != nil {
		return err
	}
	return r.removeResources(ctx, items, allocation)
}

// Only a demo reset may select all persistent allocations of the same name.
func (r Root) removeResources(ctx context.Context, resources []Resource, allocation string) error {
	temporary := allocation != ""
	for _, kind := range []string{"container", "network", "volume"} {
		var ids []string
		for _, item := range resources {
			if item.Kind == kind && item.Ephemeral == temporary && (allocation == "" || item.Allocation == allocation) {
				ids = append(ids, item.ID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		args := []string{kind, "rm"}
		if kind == "container" {
			args = []string{"rm", "-f"}
		}
		if _, err := r.docker(ctx, append(args, ids...)...); err != nil {
			return fmt.Errorf("remove Docker %s %v: %w", kind, ids, err)
		}
	}
	return nil
}

func (r Root) AllocationFilters(name, allocation string, temporary bool) []string {
	return append(r.filters(name), "--filter", "label=io.grad.allocation="+allocation, "--filter", "label=io.grad.ephemeral="+strconv.FormatBool(temporary))
}
