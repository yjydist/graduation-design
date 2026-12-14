package lifecycle

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"grad/internal/fabric"
	"grad/internal/framework"
	tool "grad/internal/mcp"
	"grad/internal/policy"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
	"grad/internal/web"

	"golang.org/x/sys/unix"
)

type App struct {
	domain      string
	Scene       *procurement.Scene
	Registry    *fabric.Client
	Gateway     procurement.Gateway
	Root        protocol.Root
	Instance    Instance
	manager     Manager
	connections map[protocol.Management]*fabric.Client
	wallet      *store.DB

	Logger *slog.Logger
}

func (app *App) dir() string { return app.manager.Dir(app.Instance.Name) }

type ledgerClients struct {
	framework.Ledger
	signers map[protocol.Management]*fabric.Client
}

// cachedRegistry adapts Fabric verification and events to the gateway ports.
type cachedRegistry struct{ *fabric.CachedRegistry }

func (v cachedRegistry) Events(context.Context) ([]framework.EventNotice, error) {
	changes := v.CachedRegistry.Events()
	notices := make([]framework.EventNotice, len(changes))
	for i, change := range changes {
		notices[i] = framework.EventNotice{TxID: change.TxID, Block: change.Block, Kind: change.Change.Kind,
			ID: change.Change.ID, Status: change.Change.Status, ObservedUnixNs: change.Received.UnixNano()}
	}
	return notices, nil
}

func (l ledgerClients) Submit(ctx context.Context, manager protocol.Management, method string, input any) ([]byte, error) {
	client := l.signers[manager]
	if client == nil {
		return nil, protocol.Reject(protocol.Unauthorized, "")
	}
	return client.Submit(ctx, method, input)
}

var fabricUsers = []struct{ actor, org, user string }{
	{"T", "t", "User1"}, {"IA", "a", "Admin"}, {"IB", "b", "Admin"}, {"IC", "c", "Admin"},
	{"A0", "a", "User1"}, {"A1", "a", "User2"}, {"B0", "b", "User1"},
	{"B1", "b", "User2"}, {"B2", "b", "User3"}, {"C0", "c", "User1"},
}

// lockTokens pins the allocation until the caller closes the file. A reused
// name must never supply a stale client with another allocation's credentials.
func (m Manager) lockTokens(i Instance) (*os.File, error) {
	lock, err := m.lock("tokens-" + i.Name)
	if err != nil {
		return nil, err
	}
	if err := m.checkAllocation(i); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func (m Manager) checkAllocation(i Instance) error {
	current, err := m.Load(i.Name)
	if err != nil {
		return err
	}
	if current.AllocationID() != i.AllocationID() || current.HTTPBase != i.HTTPBase || current.FabricBase != i.FabricBase || current.Ephemeral != i.Ephemeral {
		return fmt.Errorf("instance %s allocation changed", i.Name)
	}
	return m.checkOwner(current)
}

func (m Manager) Open(ctx context.Context, i Instance) (*App, error) {
	app := &App{Instance: i, manager: m, Scene: &procurement.Scene{Ports: i.Ports()}}
	keys, err := app.readTokens()
	if err != nil {
		return nil, err
	}
	app.enableDelivery(keys)
	return app, nil
}

// WithFaultProbe holds the lifecycle lock through the drill, including its recovery.
func (m Manager) WithFaultProbe(ctx context.Context, i Instance, drill func(*fabric.Client, func(context.Context, ...string) error) error) error {
	lock, err := m.lockInstance(i.Name)
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := m.Load(i.Name)
	if err != nil {
		return err
	}
	if current.AllocationID() != i.AllocationID() {
		return fmt.Errorf("instance %s allocation changed", i.Name)
	}
	if err := m.checkOwner(current); err != nil {
		return err
	}
	raw, err := m.fabric(ctx, current, "compose", "ps", "--status", "running", "--services", "orderer-c", "orderer-d")
	if err != nil {
		return err
	}
	if len(strings.Fields(string(raw))) != 2 {
		return fmt.Errorf("fault drill requires orderer-c and orderer-d to be running in %s", current.Name)
	}
	app := App{Instance: current, manager: m}
	_, probe, err := app.openFabric("a", "Admin")
	if err != nil {
		return err
	}
	defer probe.Close()
	return drill(probe, func(ctx context.Context, args ...string) error {
		_, err := m.fabric(ctx, current, append([]string{"compose"}, args...)...)
		return err
	})
}

// OpenMeasurement prepares a gateway and dedicated Fabric reader for experiments.
// The experiment supplies the gateway's storage. Wallets stay on their serving nodes.
func (m Manager) OpenMeasurement(ctx context.Context, i Instance) (*App, error) {
	app, err := m.Open(ctx, i)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*App, error) { return nil, errors.Join(err, app.Close()) }
	manager, reader, err := app.openFabric("c", "User4")
	if err != nil {
		return fail(err)
	}
	app.Registry = reader
	app.connections = map[protocol.Management]*fabric.Client{manager: reader}
	if err := app.configureGateway(ctx); err != nil {
		return fail(err)
	}
	return app, nil
}

// pinnedRoot checks the original T material before opening SQLite, which
// would otherwise silently create an empty wallet. Only a new allocation
// can provision an unpinned root before its first Fabric deployment.
func (m Manager) pinnedRoot(i Instance) (protocol.Root, error) {
	var root protocol.Root
	dir := m.Dir(i.Name)
	raw, err := os.ReadFile(filepath.Join(dir, "registry", "root.json"))
	if i.RootPending && errors.Is(err, os.ErrNotExist) {
		return root, nil
	}
	if err != nil {
		return root, fmt.Errorf("restore T root from backup before starting %s: %w", i.Name, err)
	}
	if protocol.Decode(raw, &root) != nil || !root.ApplicationKey.Valid() || !root.Manager.Valid() {
		return root, fmt.Errorf("invalid instance root for %s, restore T root from backup", i.Name)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "t.db")); err != nil {
		return root, fmt.Errorf("restore T wallet from backup before starting %s: %w", i.Name, err)
	}
	return root, nil
}

// openDomain opens only the wallet, Fabric identities and peer for this domain.
func (m Manager) openDomain(ctx context.Context, i Instance, domain string) (*App, error) {
	open := store.OpenWallet
	if domain == "C" {
		open = store.Open
	}
	return m.openDomainWith(ctx, i, domain, open)
}

// Reuse requires the same private key, document and Fabric manager as a cold start.
func (m Manager) verifyRunningRoot(ctx context.Context, i Instance) error {
	app, err := m.openDomainWith(ctx, i, "T", store.OpenWalletReadOnly)
	if err != nil {
		return err
	}
	return app.Close()
}

func (m Manager) openDomainWith(ctx context.Context, i Instance, domain string, open func(string) (*store.DB, error)) (*App, error) {
	if _, ok := i.Ports()[domain]; !ok {
		return nil, fmt.Errorf("unknown domain %q", domain)
	}
	var pinned protocol.Root
	if domain == "T" {
		var err error
		pinned, err = m.pinnedRoot(i)
		if err != nil {
			return nil, err
		}
	}
	app := &App{domain: domain, Instance: i, manager: m, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		connections: make(map[protocol.Management]*fabric.Client)}
	scene := &procurement.Scene{Local: framework.Node{Capabilities: procurement.DomainCapabilities(domain), Domain: domain}, Ports: i.Ports(), Managers: make(map[string]protocol.Management)}
	app.Scene = scene
	fail := func(err error) (*App, error) { return nil, errors.Join(err, app.Close()) }
	db, err := open(filepath.Join(app.dir(), "data", strings.ToLower(domain)+".db"))
	if err != nil {
		return fail(err)
	}
	scene.Local.Wallet = db
	app.wallet = db
	for _, user := range fabricUsers {
		if strings.ToUpper(user.org) != domain {
			continue
		}
		manager, client, err := app.openFabric(user.org, user.user)
		if err != nil {
			return fail(err)
		}
		scene.Managers[user.actor], app.connections[manager] = manager, client
	}
	reader := "I" + domain
	if domain == "T" {
		reader = "T"
	}
	app.Registry = app.connections[scene.Managers[reader]]
	scene.Ledger = ledgerClients{app.Registry, app.connections}
	scene.Local.Registry = app.Registry
	if pinned.DID != "" {
		if _, err := scene.DIDDocument(ctx, domain, "/.well-known/did.json"); err != nil {
			return fail(fmt.Errorf("restore T wallet from backup before starting: %w", err))
		}
	}
	root, _, err := scene.Prepare(ctx)
	if err != nil {
		return fail(err)
	}
	if pinned.DID != "" && (pinned.ApplicationKey != root.ApplicationKey || pinned.Manager != root.Manager) {
		return fail(protocol.Reject(protocol.StateConflict, "T"))
	}
	app.Root = root
	if domain == "C" {
		if err := app.configureGateway(ctx); err != nil {
			return fail(err)
		}
		commerce, err := procurement.NewCommerce(ctx, app.wallet)
		if err != nil {
			return fail(err)
		}
		app.Gateway.Store, scene.GatewayStore = commerce, commerce
	}
	return app, nil
}

func (app *App) configureGateway(ctx context.Context) error {
	raw, err := os.ReadFile(filepath.Join(app.dir(), "registry", "root.json"))
	if err != nil {
		return err
	}
	if err := protocol.Decode(raw, &app.Root); err != nil {
		return err
	}
	public, err := protocol.ParsePublicKey(app.Root.PublicKey)
	if err != nil {
		return err
	}
	doc, err := protocol.NewDIDDocument(app.Root.DID, app.Root.KeyID, public)
	if err != nil {
		return err
	}
	document, err := protocol.MarshalCanonical(doc)
	if err != nil {
		return err
	}
	if protocol.DigestBytes(document) != app.Root.DocumentDigest {
		return protocol.Reject(protocol.Unauthorized, app.Root.DID)
	}
	engine, err := policy.New(ctx)
	if err != nil {
		return err
	}
	app.Gateway = procurement.Gateway{Gateway: framework.Gateway{Policy: engine, Audience: "C", Logger: app.Logger,
		Verifier: protocol.EvidenceVerifier{DIDs: procurement.LocalDIDs{Ports: app.Instance.Ports(), Client: procurement.LocalHTTPClient()},
			RootDocument: document, Documents: protocol.NewDIDCache(128), Cache: protocol.NewSignatureCache(512)}}}
	return nil
}

func (app *App) URL(domain string) string {
	return "http://127.0.0.1:" + strconv.Itoa(app.Instance.Ports()[domain])
}

func (app *App) Close() error {
	var err error
	for _, client := range app.connections {
		err = errors.Join(err, client.Close())
	}
	if app.wallet != nil {
		err = errors.Join(err, app.wallet.Close())
	}
	if app.Scene != nil && app.Scene.Peers != nil {
		app.Scene.Peers.Client.CloseIdleConnections()
		app.Scene.Audit.Client.CloseIdleConnections()
	}
	return err
}

func (app *App) openFabric(org, user string) (protocol.Management, *fabric.Client, error) {
	home := filepath.Join(app.dir(), "crypto", "peerOrganizations", org+".local")
	msp := filepath.Join(home, "users", user+"@"+org+".local", "msp")
	signcert, err := oneFile(filepath.Join(msp, "signcerts"))
	if err != nil {
		return protocol.Management{}, nil, err
	}
	key, err := oneFile(filepath.Join(msp, "keystore"))
	if err != nil {
		return protocol.Management{}, nil, err
	}
	pemBytes, err := os.ReadFile(signcert)
	if err != nil {
		return protocol.Management{}, nil, err
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return protocol.Management{}, nil, fmt.Errorf("invalid Fabric certificate for %s", user)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return protocol.Management{}, nil, err
	}
	manager := protocol.Management{MSP: strings.ToUpper(org) + "Msp", Fingerprint: protocol.DigestBytes(cert.Raw)}
	// The trust root has no peer. Its gateway uses the resource organization's peer.
	peerOrg := org
	if org == "t" {
		peerOrg = "c"
	}
	offset, ok := map[string]int{"a": 0, "b": 1, "c": 2}[peerOrg]
	if !ok {
		return protocol.Management{}, nil, fmt.Errorf("unknown peer organization %s", peerOrg)
	}
	client, err := fabric.Open(fabric.Connection{Endpoint: net.JoinHostPort("127.0.0.1", strconv.Itoa(app.Instance.FabricBase+offset)),
		TLSServerName: "peer-" + peerOrg, TLSRoot: peerCA(app.dir(), peerOrg), PeerMSP: strings.ToUpper(peerOrg) + "Msp", MSP: manager.MSP, Certificate: signcert, PrivateKey: key})
	return manager, client, err
}

func oneFile(dir string) (string, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(files) != 1 || files[0].IsDir() {
		return "", fmt.Errorf("expected one key or certificate in %s", dir)
	}
	return filepath.Join(dir, files[0].Name()), nil
}

func peerCA(dir, org string) string {
	return filepath.Join(dir, "crypto", "peerOrganizations", org+".local", "peers", "peer-"+org+"."+org+".local", "tls", "ca.crt")
}

type tokens map[string]string
type mcpConfig struct {
	Servers map[string]mcpEndpoint `json:"mcpServers"`
}
type mcpEndpoint struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

var domainTokens = map[string][]string{
	"T": {"ADMIN"}, "A": {"ADMIN", "A1"}, "B": {"ADMIN", "AUDIT_B", "B1", "B2"}, "C": {"ADMIN", "AUDIT_B"},
}
var operatorTokens = []string{"ADMIN", "AUDIT_B", "A1", "B1", "B2"}

func (app *App) readTokens() (tokens, error) {
	lock, err := app.manager.lockTokens(app.Instance)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	return app.readTokensLocked()
}

func (app *App) readTokensLocked() (tokens, error) {
	names := operatorTokens
	filename := "tokens.env"
	if app.domain != "" {
		names = domainTokens[app.domain]
		filename = "tokens-" + app.domain + ".env"
	}
	return readTokenFile(filepath.Join(app.dir(), filename), names)
}

func readTokenFile(path string, names []string) (tokens, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	result := make(tokens)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		name, value, ok := strings.Cut(line, "=")
		if !ok || protocol.ValidateNonce(value) != nil {
			return nil, fmt.Errorf("invalid token file")
		}
		result[name] = value
	}
	if len(result) != len(names) {
		return nil, fmt.Errorf("unexpected token set in %s", path)
	}
	for _, name := range names {
		if result[name] == "" {
			return nil, fmt.Errorf("missing %s token", name)
		}
	}
	return result, nil
}

func (m Manager) issueTokens(i Instance) error {
	return m.syncTokenConfig(i, true)
}

// SyncTokenConfig publishes the operator projection of the per-domain token files.
func (m Manager) SyncTokenConfig(i Instance) error {
	return m.syncTokenConfig(i, false)
}

func (m Manager) syncTokenConfig(i Instance, initialize bool) error {
	lock, err := m.lockTokens(i)
	if err != nil {
		return err
	}
	defer lock.Close()
	app := App{Instance: i, manager: m}
	keys, err := readTokenFile(filepath.Join(app.dir(), "tokens.env"), operatorTokens)
	missingOperator := errors.Is(err, os.ErrNotExist)
	if missingOperator {
		if !initialize {
			return nil
		}
		keys = make(tokens)
	} else if err != nil {
		return err
	}
	var missingDomains []string
	for _, domain := range []string{"T", "A", "B", "C"} {
		names := domainTokens[domain]
		filename := "tokens-" + domain + ".env"
		local, err := readTokenFile(filepath.Join(app.dir(), filename), names)
		if errors.Is(err, os.ErrNotExist) {
			missingDomains = append(missingDomains, domain)
			continue
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			if (name == "ADMIN" || name == "AUDIT_B") && keys[name] != "" && keys[name] != local[name] {
				return fmt.Errorf("inconsistent shared token %s in domain %s", name, domain)
			}
			keys[name] = local[name]
		}
	}
	for _, name := range operatorTokens {
		if keys[name] == "" {
			keys[name] = protocol.GenerateNonce()
		}
	}
	if err := app.writeTokenFile("tokens.env", operatorTokens, keys); err != nil {
		return err
	}
	if initialize {
		for _, domain := range missingDomains {
			if err := app.writeTokenFile("tokens-"+domain+".env", domainTokens[domain], keys); err != nil {
				return err
			}
		}
	}
	if err := writeJSON(filepath.Join(app.dir(), "mcp.json"), app.mcpConfig(keys)); err != nil {
		return err
	}
	for _, domain := range []string{"A", "B"} {
		if err := os.Remove(app.tokenConfigPending(domain)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (app *App) writeTokenFile(filename string, names []string, keys tokens) error {
	var lines strings.Builder
	for _, name := range names {
		fmt.Fprintf(&lines, "%s=%s\n", name, keys[name])
	}
	return writeFile(filepath.Join(app.dir(), filename), []byte(lines.String()), 0o600)
}

func (app *App) tokenConfigPending(domain string) string {
	return filepath.Join(app.dir(), "tokens-"+domain+".pending")
}

// The wallet process reads only its domain file. A separate operator invocation publishes the combined config.
func (m Manager) refreshRoleTokens(ctx context.Context, app *App) (bool, error) {
	lock, err := m.lockTokens(app.Instance)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	keys, err := app.readTokensLocked()
	if err != nil {
		return false, err
	}
	now := time.Now()
	changed := false
	for _, name := range domainTokens[app.domain] {
		if name == "ADMIN" || name == "AUDIT_B" {
			continue
		}
		expired, err := app.wallet.TokenExpired(ctx, keys[name], now.Unix())
		if err != nil {
			return false, err
		}
		if expired {
			keys[name], changed = protocol.GenerateNonce(), true
		}
		if err := app.Scene.IssueToken(ctx, name, keys[name], now.Add(30*24*time.Hour).Unix()); err != nil {
			return false, err
		}
	}
	if changed {
		if err := writeFile(app.tokenConfigPending(app.domain), nil, 0o600); err != nil {
			return false, err
		}
		if err := app.writeTokenFile("tokens-"+app.domain+".env", domainTokens[app.domain], keys); err != nil {
			return false, err
		}
	}
	_, err = os.Stat(app.tokenConfigPending(app.domain))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (app *App) mcpConfig(keys tokens) mcpConfig {
	config := mcpConfig{Servers: make(map[string]mcpEndpoint)}
	for _, name := range []string{"A1", "B1", "B2"} {
		config.Servers["grad-"+strings.ToLower(name)] = mcpEndpoint{Type: "http", URL: app.URL(name[:1]) + "/mcp",
			Headers: map[string]string{"Authorization": "Bearer " + keys[name]}}
	}
	return config
}

func (app *App) Token(name string) (string, error) {
	keys, err := app.readTokens()
	if err != nil {
		return "", err
	}
	if keys[name] == "" {
		return "", fmt.Errorf("unknown token alias %s", name)
	}
	return keys[name], nil
}

// ConsoleURL opens an operator session using a URL fragment kept on the browser side.
func (app *App) ConsoleURL() (string, error) {
	if app.Instance.Ephemeral {
		return "", fmt.Errorf("instance %s has no console", app.Instance.Name)
	}
	admin, err := app.Token("ADMIN")
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("http://127.0.0.1:%d/#operator=%s", app.Instance.ConsolePort(), consoleToken(admin)), nil
}

func consoleToken(admin string) string {
	if admin == "" {
		return ""
	}
	return protocol.DigestBytes([]byte("grad-console\x00" + admin))
}

func (app *App) enableDelivery(keys tokens) {
	app.Scene.Audit = procurement.HTTPAccess{Base: app.URL("C"), Client: procurement.LocalHTTPClient()}
	access := app.Scene.Audit
	access.ChallengeToken = procurement.ChallengeTokens(keys["ADMIN"])
	app.Scene.Access = access
	app.Scene.AuditReadToken = keys["AUDIT_B"]
	bases := make(map[string]string)
	for domain := range app.Instance.Ports() {
		bases[domain] = app.URL(domain)
	}
	client := procurement.LocalHTTPClient()
	client.Timeout = 120 * time.Second
	app.Scene.Peers = &procurement.DomainHTTP{Base: bases, Token: keys["ADMIN"], Client: client}
}

// ServeForeground ties any manually started service to the current allocation
// before it opens the instance directory or starts accepting requests.
func (m Manager) ServeForeground(ctx context.Context, i Instance, domain string) error {
	instanceLock, err := m.lockInstance(i.Name)
	if err != nil {
		return err
	}
	current, err := m.Load(i.Name)
	if err == nil && current.AllocationID() != i.AllocationID() {
		err = fmt.Errorf("instance %s allocation changed", i.Name)
	}
	if err == nil {
		err = m.checkOwner(current)
	}
	if err != nil {
		instanceLock.Close()
		return err
	}
	foreground, err := m.foregroundLock(current, unix.LOCK_SH)
	instanceLock.Close()
	if err != nil {
		return err
	}
	defer foreground.Close()
	return m.Serve(ctx, current, domain)
}

// Serve runs the same domain runtime in both process layouts.
func (m Manager) Serve(ctx context.Context, i Instance, domain string) error {
	if err := m.checkOwner(i); err != nil {
		return err
	}
	if err := m.stageChaincodeBinary(i, false); err != nil {
		return err
	}
	domains := []string{domain}
	if domain == "" {
		domains = []string{"A", "B", "C", "T"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, len(domains))
	for _, d := range domains {
		go func() {
			app, err := m.openDomain(ctx, i, d)
			if err == nil {
				err = errors.Join(m.serveNode(ctx, app), app.Close())
			}
			done <- err
		}()
	}
	var first error
	for range domains {
		err := <-done
		if first == nil {
			first = err
		}
		cancel()
	}
	return first
}

func (m Manager) serveNode(ctx context.Context, app *App) error {
	keys, err := app.readTokens()
	if err != nil {
		return err
	}
	app.enableDelivery(keys)
	refreshTokens := func(ctx context.Context) error {
		publish, err := m.refreshRoleTokens(ctx, app)
		if err != nil || !publish {
			return err
		}
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		_, err = m.run(ctx, executable, []string{"sync-mcp", "--name", app.Instance.Name})
		return err
	}
	if app.Scene.Local.WalletClient {
		if err := refreshTokens(ctx); err != nil {
			return err
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	logger := app.Logger
	if app.Scene.Local.WalletClient {
		workers.Go(func() {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := refreshTokens(ctx); err != nil {
						app.Logger.WarnContext(ctx, "MCP token maintenance pending", "error", err)
					}
				}
			}
		})
	}
	var hub *web.Hub
	if !app.Instance.Ephemeral && app.domain == "C" {
		hub = web.NewHub()
		defer hub.Close()
		logger = slog.New(consoleLogHandler{Handler: logger.Handler(), publish: hub.Publish})
	}
	if !app.Instance.Ephemeral && app.Scene.Local.WalletClient {
		endpoint := "http://127.0.0.1:" + strconv.Itoa(app.Instance.ConsolePort())
		logger = slog.New(consoleLogHandler{Handler: logger.Handler(), publish: remoteActivity(endpoint, keys["ADMIN"])})
	}
	if app.domain == "C" {
		cache := fabric.NewCachedRegistry(app.Registry, 128, func() { app.Gateway.Verifier.Cache.Clear(); app.Gateway.Verifier.Documents.Clear() })
		app.Gateway.State = cache
		app.Gateway.EventLog = cachedRegistry{cache}
		app.Gateway.Logger = logger
		workers.Go(func() {
			cache.Listen(ctx, app.Registry, func(notice fabric.ChangeNotice) {
				logger.InfoContext(ctx, "[FABRIC-EV]", "tx", notice.TxID, "block", notice.Block, "kind", notice.Change.Kind, "id", notice.Change.ID, "status", notice.Change.Status, "observed_unix_ns", notice.Received.UnixNano())
			})
		})
	}
	listeners, err := app.listenHTTP(keys, logger, hub)
	if err != nil {
		return err
	}
	if app.domain == "T" {
		workers.Go(func() {
			for ctx.Err() == nil {
				delay := time.Second
				var err error
				if !app.Scene.Bootstrapped(ctx) {
					err = app.Scene.BootstrapNodes(ctx)
				} else {
					err = app.Scene.RefreshCredentials(ctx)
				}
				if err != nil {
					logger.WarnContext(ctx, "credential maintenance pending", "error", err)
				} else {
					delay = time.Minute
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
				}
			}
		})
	}
	return serveHTTP(ctx, listeners, hub)
}

type httpListener struct {
	net.Listener
	server *http.Server
}

// listenHTTP owns one domain port and, for persistent C, the console port.
func (app *App) listenHTTP(keys tokens, logger *slog.Logger, hub *web.Hub) ([]httpListener, error) {
	var listeners []httpListener
	bind := func(port int, srv *http.Server) error {
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		ln, err := net.Listen("tcp4", address)
		if err != nil {
			for _, bound := range listeners {
				bound.Close()
			}
			return err
		}
		listeners = append(listeners, httpListener{ln, srv})
		return nil
	}
	ports := app.Instance.Ports()
	allocation := app.Instance.AllocationID()
	owned := func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Grad-Instance", app.Instance.Name)
			w.Header().Set("X-Grad-Allocation", allocation)
			handler.ServeHTTP(w, r)
		})
	}
	port, ok := ports[app.domain]
	if !ok {
		return nil, fmt.Errorf("unknown domain %q", app.domain)
	}
	var tools http.Handler
	if app.Scene.Local.WalletClient {
		tools = tool.Handler(app.domain, app.Scene, logger)
	}
	handler := procurement.HTTPDomain(app.domain, app.Scene, &app.Gateway, keys["ADMIN"], tools)
	srv := &http.Server{Handler: owned(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	if err := bind(port, srv); err != nil {
		return nil, err
	}
	if !app.Instance.Ephemeral && app.domain == "C" {
		view := web.InstanceView{
			Name: app.Instance.Name, Channel: app.Instance.Channel, Ports: ports, MCPConfig: filepath.Join(app.dir(), "mcp.json"),
			Endpoints: map[string]string{"A1": app.URL("A") + "/mcp", "B1": app.URL("B") + "/mcp", "B2": app.URL("B") + "/mcp"},
		}
		console := &procurement.Scene{Peers: app.Scene.Peers, Ports: ports, Access: app.Scene.Access}
		srv := &http.Server{Handler: owned(consoleActivity(web.Handler(console, view, app.Scene.Peers, hub, consoleToken(keys["ADMIN"])), hub, keys["ADMIN"])),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, WriteTimeout: 0}
		if err := bind(app.Instance.ConsolePort(), srv); err != nil {
			return nil, fmt.Errorf("console port %d: %w", app.Instance.ConsolePort(), err)
		}
	}
	return listeners, nil
}

// net/http gives a newly accepted connection several seconds to send its first
// header during Shutdown. Close preconnections promptly and drain active requests.
func serveHTTP(ctx context.Context, listeners []httpListener, hub *web.Hub) error {
	var mu sync.Mutex
	waiting := make(map[net.Conn]bool)
	draining := false
	track := func(conn net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		if state != http.StateNew {
			delete(waiting, conn)
			return
		}
		if draining {
			conn.Close()
			return
		}
		waiting[conn] = true
	}
	statuses := make(chan error, len(listeners))
	for _, bound := range listeners {
		bound.server.ConnState = track
		go func() { statuses <- bound.server.Serve(bound.Listener) }()
	}
	var err error
	select {
	case <-ctx.Done():
	case err = <-statuses:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	if hub != nil {
		hub.Close()
	}
	mu.Lock()
	draining = true
	for conn := range waiting {
		conn.Close()
	}
	mu.Unlock()
	shutdown, end := context.WithTimeout(context.Background(), 5*time.Second)
	defer end()
	for _, bound := range listeners {
		if shutdownErr := bound.server.Shutdown(shutdown); shutdownErr != nil {
			err = errors.Join(err, shutdownErr, bound.server.Close())
		}
	}
	return err
}
