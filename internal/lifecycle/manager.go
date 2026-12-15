// Package lifecycle manages named, isolated Fabric and application instances.
package lifecycle

import (
	"bytes"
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

	"grad/internal/procurement"
	"grad/internal/protocol"

	"golang.org/x/sys/unix"
)

var instanceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type Instance struct {
	Roster      procurement.Roster `json:"buyers"`
	Name        string             `json:"name"`
	Workspace   string             `json:"workspace"`
	Ephemeral   bool               `json:"ephemeral"`
	FabricBase  int                `json:"fabricBase"`
	HTTPBase    int                `json:"httpBase"`
	Channel     string             `json:"channel"`
	CreatedAt   time.Time          `json:"createdAt"`
	RootPending bool               `json:"rootPending,omitempty"`
}

// Earlier allocations do not declare their wallet roster. Do not bring up a
// different set of identities on an existing ledger or reuse an older server.
func (i Instance) checkRoster() error {
	if i.Roster == procurement.SingleBuyer || i.Ephemeral && i.Roster == procurement.TwoBuyers {
		return nil
	}
	return fmt.Errorf("实例 %s 的采购主体配置不兼容, 请用原程序管理或另选新实例名", i.Name)
}

const instanceHTTPPorts = 5

// Ports lists the protocol domains and doubles as the local DID allowlist.
func (i Instance) Ports() map[string]int {
	return map[string]int{"T": i.HTTPBase, "A": i.HTTPBase + 1, "B": i.HTTPBase + 2, "C": i.HTTPBase + 3}
}

// ConsolePort is reserved separately from the protocol domain ports.
func (i Instance) ConsolePort() int { return i.HTTPBase + instanceHTTPPorts - 1 }

// AllocationID identifies this workspace's particular allocation of an instance name.
func (i Instance) AllocationID() string {
	return protocol.DigestBytes([]byte(i.Workspace + "/" + i.Name + "/" + i.CreatedAt.UTC().Format(time.RFC3339Nano)))
}

type Manager struct {
	Root     string
	Progress io.Writer
	// When set, Up requires a persistent allocation and hands its operator
	// session to the browser while still holding the instance lock.
	OpenBrowser func(context.Context, string) error
	// SecondBuyer only affects new temporary experiment allocations.
	SecondBuyer bool
}

func FindRoot(start string) (string, error) {
	path, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(path, "infra", "fabric", "compose.yaml")); err == nil {
			return filepath.EvalSymlinks(path)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", errors.New("cannot find the project root")
		}
		path = parent
	}
}

func (m Manager) Dir(name string) string { return filepath.Join(m.Root, ".local", "instances", name) }

func (m Manager) workspace() string {
	return protocol.DigestBytes([]byte(m.Root))[:20]
}

func (m Manager) checkOwner(i Instance) error {
	if i.Workspace != m.workspace() || i.CreatedAt.IsZero() {
		return fmt.Errorf("instance %s has no matching workspace ownership, use its original workspace and CLI or choose a new name", i.Name)
	}
	return nil
}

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

// foregroundLock is acquired under the instance lock. A foreground server holds
// its shared lock until its listeners and wallet have closed.
func (m Manager) foregroundLock(i Instance, mode int) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(m.Dir(i.Name), "foreground.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = unix.Flock(int(file.Fd()), mode|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		file.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("stop foreground domain processes for instance %s first", i.Name)
		}
		return nil, err
	}
	return file, nil
}

func (m Manager) requireNoForeground(i Instance) error {
	file, err := m.foregroundLock(i, unix.LOCK_EX)
	if err != nil {
		return err
	}
	return file.Close()
}

// reserve claims a new directory. Missing metadata never proves ownership of existing files.
func (m Manager) reserve(name string, temporary bool) (Instance, error) {
	if !instanceName.MatchString(name) {
		return Instance{}, fmt.Errorf("invalid instance name %q", name)
	}
	lock, err := m.lock("allocation")
	if err != nil {
		return Instance{}, err
	}
	defer lock.Close()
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
	roster := procurement.SingleBuyer
	if temporary && m.SecondBuyer {
		roster = procurement.TwoBuyers
	}
	i := Instance{Name: name, Workspace: m.workspace(), Ephemeral: temporary, Roster: roster, FabricBase: fabricBase, HTTPBase: httpBase,
		Channel: protocol.Channel, CreatedAt: time.Now().UTC(), RootPending: true}
	if err := os.MkdirAll(m.Dir(""), 0o700); err != nil {
		return Instance{}, err
	}
	dir := m.Dir(name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Instance{}, fmt.Errorf("cannot claim new instance directory: %w", err)
	}
	if err := writeJSON(filepath.Join(dir, "instance.json"), i); err != nil {
		return Instance{}, errors.Join(err, os.Remove(dir))
	}
	return i, nil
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
	allocation := i.AllocationID()
	lines := []string{
		"COMPOSE_PROJECT_NAME=grad-" + i.Workspace + "-" + allocation[:12] + "-" + i.Name,
		"GRAD_INSTANCE=" + i.Name,
		"GRAD_WORKSPACE=" + i.Workspace,
		"GRAD_ALLOCATION=" + allocation,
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
	if err := m.checkOwner(i); err != nil {
		return nil, err
	}
	return m.run(ctx, "sh", append([]string{"infra/fabric/network.sh"}, args...), "FABRIC_INSTANCE="+m.Dir(i.Name))
}

func (m Manager) say(message string) {
	if m.Progress != nil {
		fmt.Fprintln(m.Progress, message)
	}
}

// Up provisions the named instance and reports whether this call allocated its metadata.
func (m Manager) Up(ctx context.Context, name string, temporary, upgradeChaincode bool) (Instance, bool, error) {
	if m.OpenBrowser != nil && temporary {
		return Instance{}, false, errors.New("--open 不能与 --ephemeral 同时使用")
	}
	generated := temporary && name == ""
	if name == "" {
		name = "demo"
		if temporary {
			nonce := protocol.GenerateNonce()
			name = "verify-" + hex.EncodeToString([]byte(nonce[:6]))
		}
	}
	lock, err := m.lockInstance(name)
	if err != nil {
		return Instance{}, false, err
	}
	defer lock.Close()
	i, err := m.Load(name)
	created := errors.Is(err, os.ErrNotExist)
	if created {
		i, err = m.reserve(name, temporary)
	}
	if err != nil {
		return i, false, err
	}
	if generated && !created {
		return Instance{}, false, fmt.Errorf("temporary instance %s already exists", name)
	}
	if temporary && !i.Ephemeral {
		return i, created, fmt.Errorf("%s is a persistent instance", name)
	}
	if m.OpenBrowser != nil && i.Ephemeral {
		return i, created, fmt.Errorf("--open 不能打开临时实例 %s", i.Name)
	}
	if err := m.checkOwner(i); err != nil {
		return i, created, err
	}
	if err := i.checkRoster(); err != nil {
		return i, created, err
	}
	if err := m.requireNoForeground(i); err != nil {
		return i, created, err
	}
	if upgradeChaincode {
		// A separately launched domain may be listening even when the whole instance is not ready.
		for port := i.HTTPBase; port <= i.ConsolePort(); port++ {
			listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				return i, created, fmt.Errorf("stop instance %s before upgrading chaincode: %w", name, err)
			}
			listener.Close()
		}
		args := append([]string{"ps", "-q"}, m.allocationFilters(i.Name, i.AllocationID())...)
		running, err := m.run(ctx, "docker", args)
		if err != nil {
			return i, created, err
		}
		if len(bytes.TrimSpace(running)) != 0 {
			return i, created, fmt.Errorf("stop Fabric for instance %s with grad down before upgrading chaincode", name)
		}
	}
	if err := m.stageChaincodeBinary(i, upgradeChaincode); err != nil {
		return i, created, err
	}
	finish := func(err error) (Instance, bool, error) {
		if err == nil && m.OpenBrowser != nil {
			err = m.openConsole(ctx, i)
		}
		return i, created, err
	}
	if !upgradeChaincode && !i.RootPending && protocolsReady(ctx, i) {
		if err := m.verifyRunningRoot(ctx, i); err != nil {
			return i, created, err
		}
		running, err := m.fabricRunning(ctx, i)
		if err != nil {
			return i, created, err
		}
		if running {
			if i.Ephemeral || portHealth(ctx, i, i.ConsolePort(), true) {
				return finish(nil)
			}
			return finish(m.restartForConsole(ctx, i))
		}
	}
	packageID := ""
	if raw, readErr := os.ReadFile(filepath.Join(m.Dir(name), "registry", "package.id")); readErr == nil {
		packageID = strings.TrimSpace(string(raw))
	}
	if err = m.networkEnv(i, packageID); err != nil {
		return i, created, err
	}
	m.say("[" + name + "] 准备 Fabric 身份与通道")
	if _, err = m.fabric(ctx, i, "init"); err != nil {
		return i, created, err
	}
	app, err := m.openDomain(ctx, i, "T")
	if err != nil {
		return i, created, err
	}
	defer app.Close()
	if i.RootPending {
		// Publish the anchor before retiring first-deployment permission.
		// No ledger volume can be created until both writes have succeeded.
		if err := writeJSON(filepath.Join(m.Dir(name), "registry", "root.json"), app.Root); err != nil {
			return i, created, err
		}
		i.RootPending = false
		if err := writeJSON(filepath.Join(m.Dir(name), "instance.json"), i); err != nil {
			return i, created, err
		}
	}
	if err = m.prepareChaincode(ctx, i, app, upgradeChaincode); err != nil {
		return i, created, err
	}
	m.say("[" + name + "] 引导根信任与 A/B/C 钱包")
	if err = m.issueTokens(i); err != nil {
		return i, created, err
	}
	return finish(m.startService(ctx, i))
}

// HTTP reads can still succeed when the ordering service cannot commit.
// Only the current allocation's complete set of running services allows reuse.
func (m Manager) fabricRunning(ctx context.Context, i Instance) (bool, error) {
	args := []string{"ps", "--filter", "status=running", "--format", `{{.Label "com.docker.compose.service"}}`}
	raw, err := m.run(ctx, "docker", append(args, m.allocationFilters(i.Name, i.AllocationID())...))
	if err != nil {
		return false, err
	}
	services := strings.Fields(string(raw))
	for _, service := range []string{"peer-a", "peer-b", "peer-c", "orderer-a", "orderer-b", "orderer-c", "orderer-d", "chaincode"} {
		if !slices.Contains(services, service) {
			return false, nil
		}
	}
	return true, nil
}

// Replace a service that was started without its persistent console.
func (m Manager) restartForConsole(ctx context.Context, i Instance) error {
	port := i.ConsolePort()
	listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("console port %d unavailable: %w", port, err)
	}
	listener.Close()
	if err := m.stopService(ctx, i); err != nil {
		return err
	}
	return m.startService(ctx, i)
}

// MissingMetadata means neither the allocation nor its temporary status is known.
const MissingMetadata = "missing-metadata"

type Status struct {
	Name             string `json:"name"`
	Ephemeral        bool   `json:"ephemeral"`
	State            string `json:"state"`
	Containers       int    `json:"containers"`
	createdAt        time.Time
	orphanAllocation string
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
		i, err := m.Load(entry.Name())
		if err != nil {
			if entry.IsDir() && errors.Is(err, os.ErrNotExist) {
				instances[entry.Name()+"/"] = Status{Name: entry.Name(), State: MissingMetadata}
			}
			continue
		}
		row := Status{Name: i.Name, Ephemeral: i.Ephemeral, State: "stopped", createdAt: i.CreatedAt}
		if m.checkOwner(i) != nil {
			row.State = "unowned"
		} else if m.ready(ctx, i) {
			row.State = "running"
		}
		instances[row.Name+"/"+i.AllocationID()] = row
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
				row = Status{Name: fields[0], Ephemeral: fields[1] == "true", State: "orphaned", orphanAllocation: fields[3]}
			}
			if fields[2] != "network" && fields[2] != "volume" {
				row.Containers++
			}
			instances[key] = row
		}
	}
	return nil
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
	if err = m.checkOwner(i); err != nil {
		return err
	}
	if err = m.stopInstanceService(ctx, i); err != nil {
		return err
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
	return m.destroy(ctx, i.Name, &Status{createdAt: i.CreatedAt}, true)
}

// destroy rechecks a cleanup candidate under the instance lock before touching its resources.
func (m Manager) destroy(ctx context.Context, name string, candidate *Status, temporaryOnly bool) error {
	lock, err := m.lockInstance(name)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := m.Load(name)
	if errors.Is(err, os.ErrNotExist) {
		// A damaged directory might still be in use by a foreground process.
		if _, statErr := os.Lstat(m.Dir(name)); statErr == nil {
			return fmt.Errorf("restore instance %s metadata before cleanup: %w", name, err)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return statErr
		}
		if candidate == nil {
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
		if candidate != nil && candidate.orphanAllocation != "" {
			if err := m.removeResources(ctx, name, candidate.orphanAllocation, temporaryOnly); err != nil {
				return err
			}
		}
		return removeLock(lock)
	}
	if err != nil {
		return err
	}
	if err := m.checkOwner(current); err != nil {
		return err
	}
	// A detached allocation has no ownership of a same-named service or directory.
	if candidate != nil && candidate.orphanAllocation != "" {
		if current.AllocationID() == candidate.orphanAllocation {
			return nil
		}
		return m.removeResources(ctx, name, candidate.orphanAllocation, temporaryOnly)
	}
	if candidate != nil && (!current.CreatedAt.Equal(candidate.createdAt) || (temporaryOnly && !current.Ephemeral)) {
		return nil
	}
	if err := m.stopInstanceService(ctx, current); err != nil {
		return err
	}
	tokenLock, err := m.lock("tokens-" + name)
	if err != nil {
		return err
	}
	defer tokenLock.Close()
	if err := m.removeResources(ctx, name, current.AllocationID(), temporaryOnly); err != nil {
		return err
	}
	if err := os.RemoveAll(m.Dir(name)); err != nil {
		return err
	}
	// Waiters on an unlinked inode recheck the path and acquire the current lock.
	return errors.Join(removeLock(tokenLock), removeLock(lock))
}

func (m Manager) removeResources(ctx context.Context, name, allocation string, temporaryOnly bool) error {
	if !protocol.ValidDigest(allocation) {
		return fmt.Errorf("invalid allocation for %s", name)
	}
	filters := m.allocationFilters(name, allocation)
	if temporaryOnly {
		filters = append(filters, "--filter", "label=io.grad.ephemeral=true")
	}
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
	return nil
}

func removeLock(lock *os.File) error {
	err := os.Remove(lock.Name())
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
		if row.State == MissingMetadata || (row.State != "unowned" && (all || row.Ephemeral)) {
			err = errors.Join(err, m.destroy(ctx, row.Name, &row, !all))
		}
	}
	return err
}
