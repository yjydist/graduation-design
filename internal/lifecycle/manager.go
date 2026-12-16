// Package lifecycle manages named, isolated Fabric and application instances.
package lifecycle

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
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
	"syscall"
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

const (
	instanceHTTPPorts   = 5
	instanceFabricPorts = 8
)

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
	// Ambiguous ownership or lifecycle flags must never authorize cleanup.
	err = jsonv2.Unmarshal(raw, &i)
	if err != nil {
		return i, fmt.Errorf("invalid instance metadata for %s: %w", name, err)
	}
	if i.Name != name || i.Channel != protocol.Channel ||
		i.FabricBase < 1024 || i.FabricBase > 65536-instanceFabricPorts ||
		i.HTTPBase < 1024 || i.HTTPBase > 65536-instanceHTTPPorts ||
		(i.HTTPBase < i.FabricBase+instanceFabricPorts && i.FabricBase <= i.ConsolePort()) {
		return i, fmt.Errorf("invalid instance metadata for %s", name)
	}
	return i, nil
}

// reserve claims a new directory. Missing metadata never proves ownership of existing files.
func (m Manager) reserve(ctx context.Context, name string, temporary bool) (Instance, error) {
	if !instanceName.MatchString(name) {
		return Instance{}, fmt.Errorf("invalid instance name %q", name)
	}
	lock, err := m.lock(ctx, "allocation")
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
		if entry.Name() == name {
			return Instance{}, fmt.Errorf("cannot claim existing instance directory %s: %w", name, os.ErrExist)
		}
		i, err := m.Load(entry.Name())
		if err != nil {
			if _, statErr := os.Lstat(m.Dir(entry.Name())); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return Instance{}, fmt.Errorf("restore instance %s metadata before allocating ports: %w", entry.Name(), err)
		}
		for p := i.FabricBase; p < i.FabricBase+instanceFabricPorts; p++ {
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
	fabricBase, err = freeRange(ctx, fabricBase, instanceFabricPorts, used)
	if err != nil {
		return Instance{}, err
	}
	for p := fabricBase; p < fabricBase+instanceFabricPorts; p++ {
		used[p] = true
	}
	httpBase, err = freeRange(ctx, httpBase, instanceHTTPPorts, used)
	if err != nil {
		return Instance{}, err
	}
	roster := procurement.SingleBuyer
	if temporary && m.SecondBuyer {
		roster = procurement.TwoBuyers
	}
	i := Instance{Name: name, Workspace: m.workspace(), Ephemeral: temporary, Roster: roster, FabricBase: fabricBase, HTTPBase: httpBase,
		Channel: protocol.Channel, CreatedAt: time.Now().UTC(), RootPending: true}
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	if err := os.MkdirAll(m.Dir(""), 0o700); err != nil {
		return Instance{}, err
	}
	dir := m.Dir(name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Instance{}, fmt.Errorf("cannot claim new instance directory: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Instance{}, errors.Join(err, os.Remove(dir))
	}
	if err := writeJSON(filepath.Join(dir, "instance.json"), i); err != nil {
		return Instance{}, errors.Join(err, os.Remove(dir))
	}
	return i, nil
}

func freeRange(ctx context.Context, first, size int, used map[int]bool) (int, error) {
	for base := first; size > 0 && base <= 65536-size; base += size {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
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

// run returns only stdout. Diagnostics must never become input to another
// command. Short-lived wrappers and their children share one cancellation.
func (m Manager) run(ctx context.Context, program string, args []string, env ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = m.Root
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Cmd.Cancel stops watching as soon as the wrapper exits. Keep watching
	// its group while Wait drains any pipes inherited by children.
	cmd.Cancel = nil
	cmd.WaitDelay = 300 * time.Millisecond
	var output, diagnostics bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &diagnostics
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	group := cmd.Process.Pid
	terminate := func(cause error) error {
		signalErr := unix.Kill(-group, unix.SIGKILL)
		if errors.Is(signalErr, unix.ESRCH) {
			return cause
		}
		return fmt.Errorf("%w, recheck instance state with grad ps", errors.Join(cause, signalErr))
	}
	cancelled := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { cancelled <- terminate(ctx.Err()) })
	err := cmd.Wait()
	if !stop() {
		err = <-cancelled
	} else if err != nil {
		// WaitDelay closes pipes but does not stop their writers. A nonzero
		// wrapper exit takes precedence over ErrWaitDelay in Cmd.Wait.
		err = terminate(err)
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			exit.Stderr = diagnostics.Bytes()
		}
		return output.Bytes(), fmt.Errorf("%s: %w: %s", program, err, strings.TrimSpace(diagnostics.String()+"\n"+output.String()))
	}
	return output.Bytes(), nil
}

func (m Manager) fabric(ctx context.Context, i Instance, args ...string) ([]byte, error) {
	if err := m.checkOwner(i); err != nil {
		return nil, err
	}
	return m.run(ctx, "sh", append([]string{"infra/fabric/network.sh"}, args...), "FABRIC_INSTANCE="+m.Dir(i.Name))
}

// Only installation mutates the shared tool cache. Identity generation and
// network startup can proceed independently once the cache is complete.
func (m Manager) prepareFabricTools(ctx context.Context) error {
	lock, err := m.lock(ctx, "fabric-tools")
	if err != nil {
		return err
	}
	defer lock.Close()
	_, err = m.run(ctx, "sh", []string{"infra/fabric/tools.sh"})
	return err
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
	lock, err := m.lockInstance(ctx, name)
	if err != nil {
		return Instance{}, false, err
	}
	defer m.unlock(name, lock)
	i, err := m.Load(name)
	created := errors.Is(err, os.ErrNotExist)
	if created {
		i, err = m.reserve(ctx, name, temporary)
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
	if err := ctx.Err(); err != nil {
		return i, created, err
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
	if !upgradeChaincode && !i.RootPending && httpState(ctx, i, false, readyTimeout) == "running" {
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
	if err = ctx.Err(); err != nil {
		return i, created, err
	}
	if err = m.networkEnv(i, packageID); err != nil {
		return i, created, err
	}
	m.say("[" + name + "] 准备 Fabric 身份与通道")
	if err = m.prepareFabricTools(ctx); err != nil {
		return i, created, err
	}
	if _, err = m.fabric(ctx, i, "init"); err != nil {
		return i, created, err
	}
	app, err := m.openDomain(ctx, i, "T")
	if err != nil {
		return i, created, err
	}
	defer app.Close()
	if err := ctx.Err(); err != nil {
		return i, created, err
	}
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
	if err = m.issueTokens(ctx, i); err != nil {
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
