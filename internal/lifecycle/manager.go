// Package lifecycle manages named, isolated Fabric and application instances.
package lifecycle

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"grad/internal/fabric"
	"grad/internal/protocol"

	"golang.org/x/sys/unix"
)

var instanceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type Instance struct {
	Name       string    `json:"name"`
	Ephemeral  bool      `json:"ephemeral"`
	FabricBase int       `json:"fabricBase"`
	HTTPBase   int       `json:"httpBase"`
	Channel    string    `json:"channel"`
	CreatedAt  time.Time `json:"createdAt"`
}

const instanceHTTPPorts = 5

// Ports lists the protocol domains and doubles as the local DID allowlist.
func (i Instance) Ports() map[string]int {
	return map[string]int{"T": i.HTTPBase, "A": i.HTTPBase + 1, "B": i.HTTPBase + 2, "C": i.HTTPBase + 3}
}

// ConsolePort is reserved separately from the protocol domain ports.
func (i Instance) ConsolePort() int { return i.HTTPBase + instanceHTTPPorts - 1 }

type Manager struct {
	Root     string
	Progress io.Writer
}

func FindRoot(start string) (string, error) {
	path, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(path, "infra", "fabric", "compose.yaml")); err == nil {
			return path, nil
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", errors.New("cannot find the project root")
		}
		path = parent
	}
}

func (m Manager) Dir(name string) string { return filepath.Join(m.Root, ".local", "instances", name) }

func (m Manager) Load(name string) (Instance, error) {
	var i Instance
	if !instanceName.MatchString(name) {
		return i, fmt.Errorf("invalid instance name %q", name)
	}
	raw, err := os.ReadFile(filepath.Join(m.Dir(name), "instance.json"))
	if err != nil {
		return i, err
	}
	err = json.Unmarshal(raw, &i)
	if err == nil && (i.Name != name || i.FabricBase < 1024 || i.HTTPBase < 1024 || i.Channel != protocol.Channel) {
		return i, fmt.Errorf("invalid instance metadata for %s", name)
	}
	return i, err
}

// lock returns the locked file at key. The caller releases the lock by closing it.
func (m Manager) lock(key string) (*os.File, error) {
	dir := filepath.Join(m.Root, ".local", "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, key)
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		current, err := lockCurrentFile(file)
		if err == nil && current {
			return file, nil
		}
		if err := errors.Join(err, file.Close()); err != nil {
			return nil, err
		}
	}
}

// lockCurrentFile checks the inode after acquiring flock, since a destroy
// operation may have unlinked the file while this caller waited for it.
func lockCurrentFile(file *os.File) (bool, error) {
	for {
		err := unix.Flock(int(file.Fd()), unix.LOCK_EX)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		break
	}
	locked, err := file.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Stat(file.Name())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(locked, current), nil
}

func (m Manager) lockInstance(name string) (*os.File, error) {
	if !instanceName.MatchString(name) {
		return nil, fmt.Errorf("invalid instance name %q", name)
	}
	return m.lock("instance-" + name)
}

func (m Manager) reserve(name string, temporary bool) (Instance, error) {
	lock, err := m.lock("allocation")
	if err != nil {
		return Instance{}, err
	}
	defer lock.Close()
	if i, err := m.Load(name); err == nil {
		return i, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return i, err
	}
	used := make(map[int]bool)
	dirs, err := os.ReadDir(m.Dir(""))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Instance{}, err
	}
	for _, entry := range dirs {
		if !entry.IsDir() || !instanceName.MatchString(entry.Name()) {
			continue
		}
		i, err := m.Load(entry.Name())
		if err != nil {
			continue
		}
		for p := i.FabricBase; p < i.FabricBase+8; p++ {
			used[p] = true
		}
		for p := i.HTTPBase; p <= i.ConsolePort(); p++ {
			used[p] = true
		}
	}
	fabricBase, httpBase := 17000, 18100
	if name != "demo" {
		fabricBase, httpBase = 17200, 18300
	}
	fabricBase, err = freeRange(fabricBase, 8, used)
	if err != nil {
		return Instance{}, err
	}
	for p := fabricBase; p < fabricBase+8; p++ {
		used[p] = true
	}
	httpBase, err = freeRange(httpBase, instanceHTTPPorts, used)
	if err != nil {
		return Instance{}, err
	}
	i := Instance{Name: name, Ephemeral: temporary, FabricBase: fabricBase, HTTPBase: httpBase, Channel: protocol.Channel, CreatedAt: time.Now().UTC()}
	if err := os.MkdirAll(m.Dir(name), 0o700); err != nil {
		return i, err
	}
	return i, writeJSON(filepath.Join(m.Dir(name), "instance.json"), i)
}

func freeRange(first, size int, used map[int]bool) (int, error) {
	for base := first; base+size < 65536; base += size {
		listeners := make([]net.Listener, 0, size)
		for port := base; port < base+size; port++ {
			if used[port] {
				break
			}
			l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				break
			}
			listeners = append(listeners, l)
		}
		for _, l := range listeners {
			l.Close()
		}
		if len(listeners) == size {
			return base, nil
		}
	}
	return 0, errors.New("no available local port range")
}

func writeJSON(path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(raw, '\n'), 0o600)
}

func writeFile(path string, raw []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	err = errors.Join(temp.Chmod(mode), writeAndClose(temp, raw))
	if err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

func writeAndClose(file *os.File, raw []byte) error {
	_, err := file.Write(raw)
	return errors.Join(err, file.Close())
}

func (m Manager) networkEnv(i Instance, packageID string) error {
	lines := []string{
		"COMPOSE_PROJECT_NAME=grad-" + i.Name,
		"GRAD_INSTANCE=" + i.Name,
		"GRAD_EPHEMERAL=" + strconv.FormatBool(i.Ephemeral),
		"GRAD_PACKAGE_ID=" + packageID,
	}
	for offset, name := range []string{"PEER_A", "PEER_B", "PEER_C", "ORDERER_A", "ADMIN_A", "ADMIN_B", "ADMIN_C", "ADMIN_D"} {
		lines = append(lines, "FABRIC_"+name+"="+strconv.Itoa(i.FabricBase+offset))
	}
	return writeFile(filepath.Join(m.Dir(i.Name), "network.env"), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func (m Manager) run(ctx context.Context, program string, args []string, env ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = m.Root
	cmd.Env = append(os.Environ(), env...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return output, fmt.Errorf("%s: %w: %s", program, err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func (m Manager) fabric(ctx context.Context, i Instance, args ...string) ([]byte, error) {
	return m.run(ctx, "sh", append([]string{"infra/fabric/network.sh"}, args...), "FABRIC_INSTANCE="+m.Dir(i.Name))
}

// Compose runs a docker compose subcommand scoped to the named Fabric instance.
func (m Manager) Compose(ctx context.Context, name string, args ...string) error {
	i, err := m.Load(name)
	if err != nil {
		return err
	}
	_, err = m.fabric(ctx, i, append([]string{"compose"}, args...)...)
	return err
}

func (m Manager) say(message string) {
	if m.Progress != nil {
		fmt.Fprintln(m.Progress, message)
	}
}

// Up provisions the named instance and returns after its application service is ready.
func (m Manager) Up(ctx context.Context, name string, temporary bool) (Instance, error) {
	if name == "" {
		name = "demo"
		if temporary {
			nonce := protocol.GenerateNonce()
			name = "verify-" + hex.EncodeToString([]byte(nonce[:6]))
		}
	}
	lock, err := m.lockInstance(name)
	if err != nil {
		return Instance{}, err
	}
	defer lock.Close()
	i, err := m.reserve(name, temporary)
	if err != nil {
		return i, err
	}
	if temporary && !i.Ephemeral {
		return i, fmt.Errorf("%s is a persistent instance", name)
	}
	if m.ready(ctx, i) {
		return i, nil
	}
	if !i.Ephemeral && protocolsReady(ctx, i) {
		// A running service from before the console was added can be replaced
		// without reinitializing Fabric or rewriting wallet configuration.
		port := i.ConsolePort()
		listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return i, fmt.Errorf("console port %d unavailable: %w", port, err)
		}
		listener.Close()
		if err := m.stopService(ctx, i.Name); err != nil {
			return i, err
		}
		return i, m.startService(ctx, i)
	}
	packageID := ""
	if raw, readErr := os.ReadFile(filepath.Join(m.Dir(name), "registry", "package.id")); readErr == nil {
		packageID = strings.TrimSpace(string(raw))
	}
	if err = m.networkEnv(i, packageID); err != nil {
		return i, err
	}
	m.say("[" + name + "] 准备 Fabric 身份与通道")
	if _, err = m.fabric(ctx, i, "init"); err != nil {
		return i, err
	}
	app, err := m.Open(ctx, i)
	if err != nil {
		return i, err
	}
	defer app.Close()
	if err = m.prepareChaincode(ctx, i, app); err != nil {
		return i, err
	}
	m.say("[" + name + "] 引导根信任与 A/B/C 钱包")
	if err = bootstrap(ctx, app); err != nil {
		return i, err
	}
	if err = app.issueTokens(ctx); err != nil {
		return i, err
	}
	if err = m.startService(ctx, i); err != nil {
		return i, err
	}
	return i, nil
}

type Status struct {
	Name       string `json:"name"`
	Ephemeral  bool   `json:"ephemeral"`
	State      string `json:"state"`
	Containers int    `json:"containers"`
}

func (m Manager) List(ctx context.Context) ([]Status, error) {
	instances := make(map[string]Status)
	dirs, err := os.ReadDir(m.Dir(""))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, entry := range dirs {
		i, err := m.Load(entry.Name())
		if err != nil {
			continue
		}
		row := Status{Name: i.Name, Ephemeral: i.Ephemeral, State: "stopped"}
		if m.ready(ctx, i) {
			row.State = "running"
		}
		instances[row.Name] = row
	}
	filters := []string{"--filter", "label=io.grad.managed=true"}
	sources := [][]string{
		{"ps", "-a", "--format", `{{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} {{.State}}`},
		{"network", "ls", "--format", `{{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} network`},
		{"volume", "ls", "--format", `{{.Label "io.grad.instance"}} {{.Label "io.grad.ephemeral"}} volume`},
	}
	for _, args := range sources {
		raw, err := m.run(ctx, "docker", append(args, filters...))
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 || !instanceName.MatchString(fields[0]) {
				continue
			}
			name := fields[0]
			row, ok := instances[name]
			if !ok {
				row = Status{Name: name, Ephemeral: fields[1] == "true", State: "orphaned"}
			}
			if fields[2] != "network" && fields[2] != "volume" {
				row.Containers++
			}
			instances[name] = row
		}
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

func (m Manager) Down(ctx context.Context, name string) error {
	lock, err := m.lockInstance(name)
	if err != nil {
		return err
	}
	defer lock.Close()
	i, err := m.Load(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = m.stopService(ctx, name); err != nil {
		return err
	}
	_, err = m.fabric(ctx, i, "compose", "--profile", "registry", "stop")
	return err
}

func (m Manager) Destroy(ctx context.Context, name string) error {
	lock, err := m.lockInstance(name)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := m.stopService(ctx, name); err != nil {
		return err
	}
	filters := []string{"--filter", "label=io.grad.managed=true", "--filter", "label=io.grad.instance=" + name}
	for _, resources := range []struct{ list, remove []string }{
		{[]string{"ps", "-aq"}, []string{"rm", "-f"}},
		{[]string{"network", "ls", "-q"}, []string{"network", "rm"}},
		{[]string{"volume", "ls", "-q"}, []string{"volume", "rm"}},
	} {
		raw, err := m.run(ctx, "docker", append(resources.list, filters...))
		if err != nil {
			return err
		}
		ids := strings.Fields(string(raw))
		if len(ids) > 0 {
			if _, err := m.run(ctx, "docker", append(resources.remove, ids...)); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(m.Dir(name)); err != nil {
		return err
	}
	// Unlink only after all instance operations finish. Waiters on the old
	// inode will recheck its path and acquire the current lock instead.
	err = os.Remove(lock.Name())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (m Manager) Clean(ctx context.Context, all bool) error {
	rows, err := m.List(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if all || row.Ephemeral {
			err = errors.Join(err, m.Destroy(ctx, row.Name))
		}
	}
	return err
}

func bootstrap(ctx context.Context, app *App) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		err := app.Cluster.Bootstrap(ctx)
		if err == nil || !fabric.DiscoveryPending(err) {
			return err
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(err, ctx.Err())
		case <-timer.C:
		}
	}
}
