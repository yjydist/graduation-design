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
	"syscall"
	"time"

	"grad/internal/demoagent"
	"grad/internal/fabric"
	"grad/internal/framework"
	"grad/internal/policy"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
	"grad/internal/web"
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

// The scene selects participants. This adapter only maps their local signing identities.
var fabricUsers = map[string]string{
	"T": "User1", "IA": "Admin", "IB": "Admin", "IC": "Admin",
	"A0": "User1", "A1": "User2", "B0": "User1", "B1": "User2", "B2": "User3", "C0": "User1",
}

// lockTokens pins the allocation until the caller closes the file. A reused
// name must never supply a stale client with another allocation's credentials.
func (m Manager) lockTokens(ctx context.Context, i Instance) (*os.File, error) {
	lock, err := m.home().LockTokens(ctx, i.Name)
	if err != nil {
		return nil, err
	}
	if _, err := m.currentAllocation(i); err != nil {
		m.home().Unlock(i.Name, lock)
		return nil, err
	}
	return lock, nil
}

func (m Manager) currentAllocation(i Instance) (Instance, error) {
	current, err := m.Load(i.Name)
	if err != nil {
		return Instance{}, err
	}
	if current.AllocationID() != i.AllocationID() || current.HTTPBase != i.HTTPBase || current.FabricBase != i.FabricBase || current.Ephemeral != i.Ephemeral || current.Roster != i.Roster {
		return Instance{}, fmt.Errorf("instance %s allocation changed", i.Name)
	}
	if err := current.checkRoster(); err != nil {
		return Instance{}, err
	}
	return current, m.checkOwner(current)
}

func (m Manager) Open(ctx context.Context, i Instance) (*App, error) {
	app := &App{Instance: i, manager: m, Scene: &procurement.Scene{Roster: i.Roster, Ports: i.Ports()}}
	keys, err := app.readTokens(ctx)
	if err != nil {
		return nil, err
	}
	app.enableDelivery(keys)
	return app, nil
}

// Reload under the instance lock. Neither a drill nor a standalone service
// can finish a reservation on behalf of Up.
func (m Manager) currentDeployment(ctx context.Context, i Instance) (Instance, error) {
	current, err := m.currentAllocation(i)
	if err != nil {
		return Instance{}, err
	}
	if err := m.checkRuntimeDir(current.Name); err != nil {
		return Instance{}, err
	}
	if err := m.checkDeployment(ctx, current); err != nil {
		return Instance{}, err
	}
	if current.RootPending {
		return Instance{}, fmt.Errorf("instance %s is reserved, finish deployment with grad up", i.Name)
	}
	return current, nil
}

// WithFaultProbe holds the lifecycle lock through the drill, including its recovery.
func (m Manager) WithFaultProbe(ctx context.Context, i Instance, drill func(*fabric.Client, func(context.Context, ...string) error) error) error {
	lock, err := m.home().LockInstance(ctx, i.Name)
	if err != nil {
		return err
	}
	defer m.home().Unlock(i.Name, lock)
	current, err := m.currentDeployment(ctx, i)
	if err != nil {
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
	scene := &procurement.Scene{Roster: i.Roster, Local: framework.Node{Capabilities: procurement.DomainCapabilities(domain), Domain: domain}, Ports: i.Ports(), Managers: make(map[string]protocol.Management)}
	app.Scene = scene
	fail := func(err error) (*App, error) { return nil, errors.Join(err, app.Close()) }
	db, err := open(filepath.Join(app.dir(), "data", strings.ToLower(domain)+".db"))
	if err != nil {
		return fail(err)
	}
	scene.Local.Wallet = db
	app.wallet = db
	for _, actor := range scene.Actors(domain) {
		manager, client, err := app.openFabric(strings.ToLower(domain), fabricUsers[actor])
		if err != nil {
			return fail(err)
		}
		scene.Managers[actor], app.connections[manager] = manager, client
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

var domainTokens = map[string][]string{
	"T": {"ADMIN"}, "A": {"ADMIN"}, "B": {"ADMIN", "AUDIT_B"}, "C": {"ADMIN", "AUDIT_B"},
}
var operatorTokens = []string{"ADMIN", "AUDIT_B"}

func (app *App) readTokens(ctx context.Context) (tokens, error) {
	lock, err := app.manager.lockTokens(ctx, app.Instance)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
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

func (m Manager) issueTokens(ctx context.Context, i Instance) error {
	lock, err := m.lockTokens(ctx, i)
	if err != nil {
		return err
	}
	defer lock.Close()
	app := App{Instance: i, manager: m}
	keys, err := readTokenFile(filepath.Join(app.dir(), "tokens.env"), operatorTokens)
	missingOperator := errors.Is(err, os.ErrNotExist)
	if missingOperator {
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
			if keys[name] != "" && keys[name] != local[name] {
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if missingOperator {
		if err := app.writeTokenFile("tokens.env", operatorTokens, keys); err != nil {
			return err
		}
	}
	for _, domain := range missingDomains {
		if err := app.writeTokenFile("tokens-"+domain+".env", domainTokens[domain], keys); err != nil {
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

// ConsoleURL opens an operator session using a URL fragment kept on the browser side.
func (app *App) ConsoleURL(ctx context.Context) (string, error) {
	if app.Instance.Ephemeral {
		return "", fmt.Errorf("instance %s has no console", app.Instance.Name)
	}
	keys, err := app.readTokens(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("http://127.0.0.1:%d/#operator=%s", app.Instance.ConsolePort(), consoleToken(keys["ADMIN"])), nil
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
	instanceLock, err := m.home().LockInstance(ctx, i.Name)
	if err != nil {
		return err
	}
	current, err := m.currentDeployment(ctx, i)
	if err != nil {
		m.home().Unlock(i.Name, instanceLock)
		return err
	}
	foreground, err := m.home().ForegroundLock(current.Name, syscall.LOCK_SH)
	instanceLock.Close()
	if err != nil {
		return err
	}
	defer foreground.Close()
	return m.serve(ctx, current, domain)
}

// Serve runs a managed child while its parent holds the instance lock.
func (m Manager) Serve(ctx context.Context, i Instance, domain string) error {
	current, err := m.currentDeployment(ctx, i)
	if err != nil {
		return err
	}
	return m.serve(ctx, current, domain)
}

func (m Manager) serve(ctx context.Context, i Instance, domain string) error {
	if (i.Name == "demo") == i.Ephemeral {
		return fmt.Errorf("cannot serve historical allocation %s", i.Name)
	}
	if err := m.stageChaincodeBinary(i); err != nil {
		return err
	}
	serve := func(ctx context.Context, domain string) error {
		app, err := m.openDomain(ctx, i, domain)
		if err != nil {
			return err
		}
		return errors.Join(m.serveNode(ctx, app), app.Close())
	}
	if domain != "" {
		return serve(ctx, domain)
	}
	return i.serveDomains(ctx, serve)
}

// On normal shutdown, keep the other domains available until B has drained
// its admitted order. A domain failure still stops the whole instance.
func (i Instance) serveDomains(ctx context.Context, serve func(context.Context, string) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	peers, stopPeers := context.WithCancel(context.WithoutCancel(ctx))
	defer stopPeers()
	domains := i.Ports()
	done := make(chan error, len(domains))
	for d := range domains {
		nodeCtx := ctx
		if !i.Ephemeral && d != "B" {
			nodeCtx = peers
		}
		go func() { done <- serve(nodeCtx, d) }()
	}
	var first error
	for range domains {
		err := <-done
		if first == nil {
			first = err
		}
		cancel()
		stopPeers()
	}
	return first
}

func (m Manager) serveNode(ctx context.Context, app *App) error {
	keys, err := app.readTokens(ctx)
	if err != nil {
		return err
	}
	app.enableDelivery(keys)
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	logger := app.Logger
	var hub *web.Hub
	if !app.Instance.Ephemeral && app.domain == "C" {
		hub = web.NewHub()
		defer hub.Close()
		logger = slog.New(consoleLogHandler{Handler: logger.Handler(), publish: hub.Publish})
	}
	if !app.Instance.Ephemeral && app.domain == "B" {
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
				ready, err := app.Scene.Bootstrapped(ctx)
				if err == nil {
					if ready {
						err = app.Scene.RefreshCredentials(ctx)
					} else {
						err = app.Scene.BootstrapNodes(ctx)
					}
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
	return serveHTTP(ctx, listeners)
}

const httpShutdownTimeout = 5 * time.Second

type httpListener struct {
	net.Listener
	server *http.Server
	// Stop long-lived work before HTTP drains and the domain closes its wallet.
	stop func()
}

// listenHTTP owns one domain port and, for persistent C, the console port.
func (app *App) listenHTTP(keys tokens, logger *slog.Logger, hub *web.Hub) ([]httpListener, error) {
	var listeners []httpListener
	bind := func(port int, srv *http.Server, stop func()) error {
		address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		ln, err := net.Listen("tcp4", address)
		if err != nil {
			if stop != nil {
				stop()
			}
			for _, bound := range listeners {
				bound.Close()
			}
			return err
		}
		listeners = append(listeners, httpListener{ln, srv, stop})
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
	handler := procurement.HTTPDomain(app.domain, app.Scene, &app.Gateway, keys["ADMIN"])
	var stop func()
	if !app.Instance.Ephemeral && app.domain == "B" {
		runner := demoagent.New(demoagent.Options{
			Root: app.manager.Root, Allocation: allocation, Wallet: app.Scene, Logger: logger,
		})
		handler = runner.Handler(keys["ADMIN"], handler)
		stop = runner.Close
	}
	srv := &http.Server{Handler: owned(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
	if err := bind(port, srv, stop); err != nil {
		return nil, err
	}
	if !app.Instance.Ephemeral && app.domain == "C" {
		view := web.InstanceView{Name: app.Instance.Name, Channel: app.Instance.Channel, Ports: ports}
		console := &procurement.Scene{Roster: app.Instance.Roster, Peers: app.Scene.Peers, Ports: ports, Access: app.Scene.Access}
		agent := demoagent.NewClient(app.URL("B"), keys["ADMIN"], allocation)
		page := web.Handler(console, view, app.Scene.Peers, hub, consoleToken(keys["ADMIN"]), agent)
		srv := &http.Server{Handler: owned(consoleActivity(page, hub, keys["ADMIN"])),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, WriteTimeout: 0}
		if err := bind(app.Instance.ConsolePort(), srv, hub.Close); err != nil {
			return nil, fmt.Errorf("console port %d: %w", app.Instance.ConsolePort(), err)
		}
	}
	return listeners, nil
}

// net/http gives a newly accepted connection several seconds to send its first
// header during Shutdown. Close preconnections promptly and drain active requests.
func serveHTTP(ctx context.Context, listeners []httpListener) error {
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
	for _, bound := range listeners {
		if bound.stop != nil {
			bound.stop()
		}
	}
	mu.Lock()
	draining = true
	for conn := range waiting {
		conn.Close()
	}
	mu.Unlock()
	shutdown, end := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer end()
	for _, bound := range listeners {
		if shutdownErr := bound.server.Shutdown(shutdown); shutdownErr != nil {
			err = errors.Join(err, shutdownErr, bound.server.Close())
		}
	}
	return err
}
