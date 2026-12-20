// Package lifecycle manages named, isolated Fabric and application instances.
package lifecycle

import (
	"context"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/workspace"
)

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
	return fmt.Errorf("实例 %s 的采购主体配置不兼容, 请用原程序管理原数据", i.Name)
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
	return workspace.AllocationID(i.Workspace, i.Name, i.CreatedAt)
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

func (m Manager) home() workspace.Root   { return workspace.Root(m.Root) }
func (m Manager) Dir(name string) string { return m.home().Dir(name) }

// ReservedOutputPaths lists paths that must remain free of experiment output.
func (m Manager) ReservedOutputPaths() []string { return m.home().ReservedOutputPaths() }

// OutputMountConflict checks whether a bind mount aliases a reserved tree.
func (m Manager) OutputMountConflict(path string) (string, error) {
	return m.home().OutputMountConflict(path)
}

func (m Manager) checkOwner(i Instance) error {
	if i.Workspace != m.home().ID() || i.CreatedAt.IsZero() {
		return fmt.Errorf("instance %s has no matching workspace ownership, use its original workspace and CLI", i.Name)
	}
	return nil
}

func (m Manager) Load(name string) (Instance, error) {
	var i Instance
	if !workspace.ValidName(name) {
		return i, fmt.Errorf("invalid instance name %q", name)
	}
	if err := m.home().CheckDir(m.Dir(name)); err != nil {
		return i, err
	}
	raw, err := workspace.ReadFile(filepath.Join(m.Dir(name), "instance.json"))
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
	if !workspace.ValidName(name) {
		return Instance{}, fmt.Errorf("invalid instance name %q", name)
	}
	lock, err := m.home().Lock(ctx, workspace.AllocationLockKey)
	if err != nil {
		return Instance{}, err
	}
	defer lock.Close()
	used := make(map[int]bool)
	names, err := m.localNames(name)
	if err != nil {
		return Instance{}, err
	}
	for _, other := range names {
		if other == name {
			return Instance{}, fmt.Errorf("cannot claim existing instance directory %s: %w", name, os.ErrExist)
		}
		i, err := m.Load(other)
		if err != nil {
			continue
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
	i := Instance{Name: name, Workspace: m.home().ID(), Ephemeral: temporary, Roster: roster, FabricBase: fabricBase, HTTPBase: httpBase,
		Channel: protocol.Channel, CreatedAt: time.Now().UTC(), RootPending: true}
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	if err := m.home().CheckDir(m.Dir(name)); err != nil {
		return Instance{}, err
	}
	if err := os.MkdirAll(filepath.Dir(m.Dir(name)), 0o700); err != nil {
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

func (i Instance) networkConfig(packageID string) string {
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
	return strings.Join(lines, "\n") + "\n"
}

func (m Manager) networkEnv(i Instance, packageID string) error {
	if packageID != "" && !validPackageID(packageID) {
		return fmt.Errorf("invalid chaincode package ID for %s", i.Name)
	}
	return writeFile(filepath.Join(m.Dir(i.Name), "network.env"), []byte(i.networkConfig(packageID)), 0600)
}

func validPackageID(id string) bool {
	label, digest, ok := strings.Cut(id, ":")
	return ok && label == packageLabel && protocol.ValidDigest(digest)
}

// Check the entire Compose input before allowing it to select a project.
func (m Manager) checkNetwork(i Instance) error {
	path := filepath.Join(m.Dir(i.Name), "network.env")
	data, err := workspace.ReadFile(path)
	if err != nil {
		return err
	}
	_, rest, found := strings.Cut(string(data), "\nGRAD_PACKAGE_ID=")
	id, _, _ := strings.Cut(rest, "\n")
	if !found || id != "" && (i.RootPending || !validPackageID(id)) || string(data) != i.networkConfig(id) {
		return fmt.Errorf("network.env does not match allocation %s/%s", i.Name, i.AllocationID())
	}
	return nil
}

// Check the original deployment before reusing, stopping or removing it.
// A reservation can lack network.env, but it cannot have reached deployment.
func (m Manager) checkDeployment(ctx context.Context, i Instance) error {
	if err := m.checkNetwork(i); err != nil && !(i.RootPending && errors.Is(err, os.ErrNotExist)) {
		return fmt.Errorf("restore deployment configuration for %s: %w", i.Name, err)
	}
	if i.RootPending {
		// T's wallet and root.json can precede publication. Fabric joins and
		// business wallets, including SQLite sidecars, only follow it.
		paths := []string{
			"registry/chaincode.tar.gz", "registry/package.id", "serve.pid", "serve.log",
			"tokens.env", "tokens-T.env", "tokens-A.env", "tokens-B.env", "tokens-C.env",
		}
		for _, node := range []string{"orderer-a", "orderer-b", "orderer-c", "orderer-d"} {
			paths = append(paths, node+".json", node+".info.log", node+".join.log")
		}
		for _, org := range []string{"a", "b", "c"} {
			peer, db := "peer-"+org, "data/"+org+".db"
			paths = append(paths, peer+".info.log", peer+".join.log", db, db+"-wal", db+"-shm", db+"-journal")
		}
		for _, path := range paths {
			if _, err := os.Lstat(filepath.Join(m.Dir(i.Name), path)); err == nil {
				return fmt.Errorf("reservation %s conflicts with %s, restore the original metadata", i.Name, path)
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return m.checkNoResources(ctx, i.Name, i.AllocationID())
	}
	if i.Ephemeral {
		return m.home().CheckTemporary(ctx, i.Name, i.AllocationID())
	}
	return nil
}

func (m Manager) fabric(ctx context.Context, i Instance, args ...string) ([]byte, error) {
	if err := m.checkOwner(i); err != nil {
		return nil, err
	}
	if err := m.checkNetwork(i); err != nil {
		return nil, err
	}
	return m.home().Run(ctx, "sh", append([]string{"infra/fabric/network.sh"}, args...), "FABRIC_INSTANCE="+m.Dir(i.Name))
}

// Only installation mutates the shared tool cache. Identity generation and
// network startup can proceed independently once the cache is complete.
func (m Manager) prepareFabricTools(ctx context.Context) error {
	lock, err := m.home().Lock(ctx, workspace.FabricToolsLockKey)
	if err != nil {
		return err
	}
	defer lock.Close()
	_, err = m.home().Run(ctx, "sh", []string{"infra/fabric/tools.sh"})
	return err
}

func (m Manager) say(message string) {
	if m.Progress != nil {
		fmt.Fprintln(m.Progress, message)
	}
}

// Check under the instance lock before opening wallets or staging deployment files.
func (m Manager) checkRuntimeDir(name string) error {
	return filepath.WalkDir(m.Dir(name), func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing link in instance directory: %s", path)
		}
		return err
	})
}

// Up provisions the named instance and reports whether this call allocated its metadata.
func (m Manager) Up(ctx context.Context, name string, temporary bool) (result Instance, created bool, runErr error) {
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
	if (name == "demo") == temporary {
		return Instance{}, false, errors.New("持久演示仅支持 --name demo, 临时验证请用 --ephemeral 且不能占用 demo, --open 只适用于演示")
	}
	if !temporary {
		defer func() {
			if runErr != nil {
				runErr = fmt.Errorf("%w. 如需重置, mise run clean 将永久删除演示钱包, 账本, 订单和审计历史", runErr)
			}
		}()
	}
	lock, err := m.home().LockInstance(ctx, name)
	if err != nil {
		return Instance{}, false, err
	}
	defer m.home().Unlock(name, lock)
	i, err := m.Load(name)
	created = errors.Is(err, os.ErrNotExist)
	if err != nil && !created {
		return i, false, err
	}
	// Load checks the path to a temporary instance's foreground lock. The
	// demo lock survives directory loss and must block a new reservation.
	if err := m.home().RequireNoForeground(name); err != nil {
		return i, false, err
	}
	if created {
		// A replacement reservation would hide the live demo from Down,
		// which narrows its process check to the recorded allocation.
		if !temporary {
			if err := m.home().RequireNoManagedDemo(ctx); err != nil {
				return Instance{}, false, err
			}
		}
		i, err = m.reserve(ctx, name, temporary)
		if err != nil {
			return i, false, err
		}
	} else if generated {
		return Instance{}, false, fmt.Errorf("temporary instance %s already exists", name)
	}
	if temporary != i.Ephemeral {
		return i, created, fmt.Errorf("instance %s has incompatible persistence", name)
	}
	if err := m.checkOwner(i); err != nil {
		return i, created, err
	}
	if err := i.checkRoster(); err != nil {
		return i, created, err
	}
	if err := m.checkRuntimeDir(name); err != nil {
		return i, created, err
	}
	if !created {
		if err := m.checkDeployment(ctx, i); err != nil {
			return i, created, err
		}
	}
	if err := ctx.Err(); err != nil {
		return i, created, err
	}
	if err := m.stageChaincodeBinary(i); err != nil {
		return i, created, err
	}
	finish := func(err error) (Instance, bool, error) {
		if err == nil && m.OpenBrowser != nil {
			err = m.openConsole(ctx, i)
		}
		return i, created, err
	}
	if !i.RootPending {
		if err := m.verifyRunningRoot(ctx, i); err != nil {
			return i, created, err
		}
	}
	if !i.RootPending && httpState(ctx, i, false, readyTimeout) == "running" {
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
	if err = ctx.Err(); err != nil {
		return i, created, err
	}
	if i.RootPending {
		if err = m.networkEnv(i, ""); err != nil {
			return i, created, err
		}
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
	if err = m.prepareChaincode(ctx, i, app); err != nil {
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
	raw, err := m.home().Run(ctx, "docker", append(args, m.home().AllocationFilters(i.Name, i.AllocationID(), i.Ephemeral)...))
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
