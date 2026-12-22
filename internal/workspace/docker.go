package workspace

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

func (r Root) docker(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	return r.Run(ctx, "docker", args)
}

var resourceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// Query every resource class before the first removal. Never feed diagnostic
// output or resources with contradictory labels to a removal command.
func (r Root) dockerRemovals(ctx context.Context, name string) ([][]string, error) {
	const labels = ` {{.Label "io.grad.workspace"}} {{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} {{.Label "io.grad.allocation"}}`
	filters := []string{"--filter", "label=io.grad.managed=true", "--filter", "label=io.grad.workspace=" + r.ID(),
		"--filter", "label=io.grad.instance=" + name, "--filter", "label=io.grad.ephemeral=true",
		"--filter", "label=io.grad.allocation=" + r.allocation(name)}
	want := r.ID() + " " + name + " true " + r.allocation(name)
	resources := []struct{ list, remove []string }{
		{[]string{"ps", "-a", "--no-trunc", "--format", "{{.ID}}" + labels}, []string{"rm", "-f"}},
		{[]string{"network", "ls", "--no-trunc", "--format", "{{.ID}}" + labels}, []string{"network", "rm"}},
		{[]string{"volume", "ls", "--format", "{{.Name}}" + labels}, []string{"volume", "rm"}},
	}
	var commands [][]string
	for _, resource := range resources {
		raw, err := r.docker(ctx, append(resource.list, filters...)...)
		if err != nil {
			return nil, err
		}
		for line := range strings.Lines(string(raw)) {
			id, ownership, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			if !ok || !resourceID.MatchString(id) || ownership != want {
				return nil, fmt.Errorf("ambiguous Docker resource %q", id)
			}
			resource.remove = append(resource.remove, id)
		}
		if len(raw) > 0 {
			commands = append(commands, resource.remove)
		}
	}
	return commands, nil
}

func (r Root) removeDocker(ctx context.Context, name string) error {
	commands, err := r.dockerRemovals(ctx, name)
	if err != nil {
		return err
	}
	for _, args := range commands {
		if _, err := r.docker(ctx, args...); err != nil {
			return err
		}
	}
	left, err := r.dockerRemovals(ctx, name)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("Docker resources remain after removal")
	}
	return nil
}
