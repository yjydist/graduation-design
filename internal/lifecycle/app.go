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
	tool "grad/internal/mcp"
	"grad/internal/policy"
	"grad/internal/protocol"
	"grad/internal/service"
	"grad/internal/store"
	"grad/internal/web"
)

type App struct {
	Cluster     *service.Cluster
	Registry    *fabric.Client
	Gateway     service.Gateway
	Root        protocol.Root
	Instance    Instance
	dir         string
	connections map[protocol.Management]*fabric.Client
	databases   []*store.DB
	adminToken  string
	Logger      *slog.Logger
}

type ledgerClients struct {
	reader  *fabric.Client
	signers map[protocol.Management]*fabric.Client
}

// cachedRegistry adapts Fabric verification and events to the gateway ports.
type cachedRegistry struct{ *fabric.CachedRegistry }

func (v cachedRegistry) Verify(ctx context.Context, leaf string, now int64) (service.VerificationResult, error) {
	verification, err := v.CachedRegistry.Verify(ctx, leaf, now)
	return service.VerificationResult(verification), err
}

func (v cachedRegistry) Events(context.Context) []service.EventNotice {
	changes := v.CachedRegistry.Events()
	notices := make([]service.EventNotice, len(changes))
	for i, change := range changes {
		notices[i] = service.EventNotice{TxID: change.TxID, Block: change.Block, Kind: change.Change.Kind,
			ID: change.Change.ID, Status: change.Change.Status, ObservedUnixNs: change.Received.UnixNano()}
	}
	return notices
}

func (l ledgerClients) Read(ctx context.Context, key string) ([]byte, error) {
	return l.reader.Read(ctx, key)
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

func (m Manager) Open(ctx context.Context, i Instance) (*App, error) {
	app := &App{Instance: i, dir: m.Dir(i.Name), Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)),
		connections: make(map[protocol.Management]*fabric.Client)}
	cluster := &service.Cluster{Stores: make(map[string]service.WalletStore), Ports: i.Ports(), Managers: make(map[string]protocol.Management),
		Logger: app.Logger, Access: service.HTTPAccess{Base: app.URL("C"), Client: service.LocalHTTPClient()}}
	app.Cluster = cluster
	fail := func(err error) (*App, error) { return nil, errors.Join(err, app.Close()) }
	for _, domain := range []string{"A", "B", "C", "T"} {
		open := store.OpenWallet
		if domain == "C" {
			open = store.Open
		}
		db, err := open(filepath.Join(app.dir, "data", strings.ToLower(domain)+".db"))
		if err != nil {
			return fail(err)
		}
		cluster.Stores[domain] = db
		if domain == "C" {
			cluster.GatewayStore = db
		}
		app.databases = append(app.databases, db)
	}
	for _, user := range fabricUsers {
		manager, client, err := app.openFabric(user.org, user.user)
		if err != nil {
			return fail(err)
		}
		cluster.Managers[user.actor], app.connections[manager] = manager, client
	}
	app.Registry = app.connections[cluster.Managers["IC"]]
	cluster.Ledger = ledgerClients{app.Registry, app.connections}
	root, document, err := cluster.Prepare(ctx)
	if err != nil {
		return fail(err)
	}
	app.Root = root
	engine, err := policy.New(ctx)
	if err != nil {
		return fail(err)
	}
	app.Gateway = service.Gateway{Store: cluster.GatewayStore, Policy: engine, Audience: "C", Logger: app.Logger,
		Verifier: protocol.EvidenceVerifier{DIDs: service.LocalDIDs{Ports: i.Ports(), Client: service.LocalHTTPClient()},
			RootDocument: document, Cache: protocol.NewSignatureCache(512)}}
	if m.ready(ctx, i) {
		keys, err := app.readTokens()
		if err != nil {
			return fail(err)
		}
		app.enableDelivery(keys)
	}

	return app, nil
}

func (app *App) URL(domain string) string {
	return "http://127.0.0.1:" + strconv.Itoa(app.Instance.Ports()[domain])
}

func (app *App) Close() error {
	var err error
	for _, client := range app.connections {
		err = errors.Join(err, client.Close())
	}
	for _, db := range app.databases {
		err = errors.Join(err, db.Close())
	}
	return err
}

func (app *App) openFabric(org, user string) (protocol.Management, *fabric.Client, error) {
	home := filepath.Join(app.dir, "crypto", "peerOrganizations", org+".local")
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
	// All submits obtain commit status from C. The signed proposals still use
	// the original caller MSP and certificate on every peer.
	client, err := fabric.Open(fabric.Connection{Endpoint: net.JoinHostPort("127.0.0.1", strconv.Itoa(app.Instance.FabricBase+2)),
		TLSServerName: "peer-c", TLSRoot: peerCA(app.dir, "c"), MSP: manager.MSP, Certificate: signcert, PrivateKey: key})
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

func (app *App) readTokens() (tokens, error) {
	raw, err := os.ReadFile(filepath.Join(app.dir, "tokens.env"))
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
	for _, name := range []string{"A1", "B1", "B2", "ADMIN"} {
		if result[name] == "" {
			return nil, fmt.Errorf("missing %s token", name)
		}
	}
	return result, nil
}

func (app *App) issueTokens(ctx context.Context) error {
	keys, err := app.readTokens()
	if errors.Is(err, os.ErrNotExist) {
		keys = make(tokens)
		var lines strings.Builder
		for _, name := range []string{"A1", "B1", "B2", "ADMIN"} {
			keys[name] = protocol.GenerateNonce()
			fmt.Fprintf(&lines, "%s=%s\n", name, keys[name])
		}
		if err := writeFile(filepath.Join(app.dir, "tokens.env"), []byte(lines.String()), 0o600); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	for _, name := range []string{"A1", "B1", "B2"} {
		if err := app.Cluster.IssueToken(ctx, name, keys[name], time.Now().Add(30*24*time.Hour).Unix()); err != nil {
			return err
		}
	}
	return writeJSON(filepath.Join(app.dir, "mcp.json"), app.mcpConfig(keys))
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

// SetRisk uses the running persistent gateway so external CLI changes also
// produce console activity. Offline and experimental callers use the local store.
func (app *App) SetRisk(ctx context.Context, task, risk string) error {
	if app.Instance.Ephemeral || app.adminToken == "" {
		return app.Cluster.GatewayStore.SetRisk(ctx, task, risk)
	}
	client := service.HTTPAccess{Base: app.URL("C"), Client: service.LocalHTTPClient()}
	defer client.Client.CloseIdleConnections()
	return client.SetRisk(ctx, task, risk, app.adminToken)
}

func (app *App) enableDelivery(keys tokens) {
	app.adminToken = keys["ADMIN"]
	app.Cluster.Delivery = service.HTTPGrantDelivery{Base: map[string]string{"B": app.URL("B"), "C": app.URL("C")},
		Token: keys["ADMIN"], Client: service.LocalHTTPClient()}
}

// Serve binds all instance listeners before allowing any readiness responses.
func (app *App) Serve(ctx context.Context) error {
	keys, err := app.readTokens()
	if err != nil {
		return err
	}
	app.enableDelivery(keys)
	cache := fabric.NewCachedRegistry(app.Registry, 128, app.Gateway.Verifier.Cache.Clear)
	app.Gateway.State = cachedRegistry{cache}
	app.Gateway.EventLog = cachedRegistry{cache}
	logger := app.Logger
	var hub *web.Hub
	if !app.Instance.Ephemeral {
		hub = web.NewHub()
		defer hub.Close()
		logger = slog.New(consoleLogHandler{Handler: logger.Handler(), hub: hub})
	}
	app.Gateway.Logger = logger
	listeners, err := app.listenHTTP(keys, logger, hub)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	var eventDone sync.WaitGroup
	eventDone.Go(func() {
		cache.Listen(ctx, app.Registry, func(notice fabric.ChangeNotice) {
			logger.InfoContext(ctx, "[FABRIC-EV]", "tx", notice.TxID, "block", notice.Block,
				"kind", notice.Change.Kind, "id", notice.Change.ID, "status", notice.Change.Status, "observed_unix_ns", notice.Received.UnixNano())
		})
	})
	defer func() {
		cancel()
		eventDone.Wait()
	}()
	return serveHTTP(ctx, listeners, hub)
}

type httpListener struct {
	net.Listener
	server *http.Server
}

// listenHTTP releases all earlier binds if any port in the instance is unavailable.
func (app *App) listenHTTP(keys tokens, logger *slog.Logger, hub *web.Hub) ([]httpListener, error) {
	listeners := make([]httpListener, 0, instanceHTTPPorts)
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
	for _, domain := range []string{"T", "A", "B", "C"} {
		var tools http.Handler
		if domain == "A" || domain == "B" {
			tools = tool.Handler(domain, app.Cluster, logger)
		}
		handler := service.HTTPDomain(domain, app.Cluster, &app.Gateway, keys["ADMIN"], tools)
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Grad-Instance", app.Instance.Name)
			handler.ServeHTTP(w, r)
		}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second}
		if err := bind(ports[domain], srv); err != nil {
			return nil, err
		}
	}
	if !app.Instance.Ephemeral {
		view := web.InstanceView{
			Name: app.Instance.Name, Channel: app.Instance.Channel, Ports: ports, MCPConfig: filepath.Join(app.dir, "mcp.json"),
			Endpoints: map[string]string{"A1": app.URL("A") + "/mcp", "B1": app.URL("B") + "/mcp", "B2": app.URL("B") + "/mcp"},
		}
		srv := &http.Server{Handler: web.Handler(app.Cluster, view, app.Gateway.EventLog, hub),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, WriteTimeout: 0}
		if err := bind(app.Instance.ConsolePort(), srv); err != nil {
			return nil, fmt.Errorf("console port %d: %w", app.Instance.ConsolePort(), err)
		}
	}
	return listeners, nil
}

func serveHTTP(ctx context.Context, listeners []httpListener, hub *web.Hub) error {
	statuses := make(chan error, len(listeners))
	for _, bound := range listeners {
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
	shutdown, end := context.WithTimeout(context.Background(), 5*time.Second)
	defer end()
	for _, bound := range listeners {
		if shutdownErr := bound.server.Shutdown(shutdown); shutdownErr != nil {
			err = errors.Join(err, shutdownErr, bound.server.Close())
		}
	}
	return err
}
