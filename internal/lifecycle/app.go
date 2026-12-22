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
	node        *procurement.Domain
	Client      *procurement.Client
	Registry    *fabric.Client
	Gateway     procurement.Gateway
	Root        protocol.Root
	Instance    Instance
	manager     Manager
	connections map[protocol.Management]*fabric.Client
	wallet      *store.DB

	document []byte
	admin    string
}

func (app *App) dir() string { return app.manager.Dir(app.Instance.Name) }

type ledgerClients struct {
	framework.Ledger
	signers map[protocol.Management]*fabric.Client
}

// cachedRegistry adapts Fabric verification and events to the gateway ports.
type cachedRegistry struct{ *fabric.CachedRegistry }

func (v cachedRegistry) Events(context.Context) ([]procurement.EventNotice, error) {
	changes := v.CachedRegistry.Events()
	notices := make([]procurement.EventNotice, len(changes))
	for i, change := range changes {
		notices[i] = procurement.EventNotice{TxID: change.TxID, Block: change.Block, Kind: change.Change.Kind,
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

// OpenMeasurement gives the experiment an independent Fabric reader, verifier and
// gateway. Its public client still uses the serving wallets. Storage is per run.
func (session *App) OpenMeasurement(ctx context.Context) (*App, error) {
	client := *session.Client
	app := &App{Instance: session.Instance, manager: session.manager, Client: &client, document: session.document}
	manager, reader, err := app.openFabric("c", "User4")
	if err != nil {
		return nil, err
	}
	app.Registry = reader
	app.connections = map[protocol.Management]*fabric.Client{manager: reader}
	if err := app.configureGateway(ctx); err != nil {
		return nil, errors.Join(err, app.Close())
	}
	return app, nil
}

func (i Instance) newDomain(name string) *procurement.Domain {
	return &procurement.Domain{
		Topology: procurement.Topology{Roster: i.Roster, Ports: i.Ports()},
		Local:    framework.Node{Domain: name},
		Managers: make(map[string]protocol.Management),
	}
}

// Each domain has its own wallet and an independent set of Fabric signers.
func (m Manager) openDomain(ctx context.Context, i Instance, domain string) (*App, error) {
	open := store.OpenWallet
	if domain == "C" {
		open = store.Open
	}
	node := i.newDomain(domain)
	app := &App{node: node, Instance: i, manager: m,
		connections: make(map[protocol.Management]*fabric.Client)}
	fail := func(err error) (*App, error) { return nil, errors.Join(err, app.Close()) }
	db, err := open(filepath.Join(app.dir(), "data", strings.ToLower(domain)+".db"))
	if err != nil {
		return fail(err)
	}
	node.Local.Wallet = db
	app.wallet = db
	for _, actor := range node.Actors(domain) {
		manager, client, err := app.openFabric(strings.ToLower(domain), fabricUsers[actor])
		if err != nil {
			return fail(err)
		}
		node.Managers[actor], app.connections[manager] = manager, client
	}
	reader := "I" + domain
	if domain == "T" {
		reader = "T"
	}
	app.Registry = app.connections[node.Managers[reader]]
	node.Ledger = ledgerClients{app.Registry, app.connections}
	node.Local.Registry = app.Registry
	app.Root, app.document, err = node.Prepare(ctx)
	if err != nil {
		return fail(err)
	}
	return app, nil
}

func (app *App) configureGateway(ctx context.Context) error {
	engine, err := policy.New(ctx)
	if err != nil {
		return err
	}
	app.Gateway = procurement.Gateway{Logger: slog.Default(), Gateway: framework.Gateway{Policy: engine, Audience: "C",
		Verifier: protocol.EvidenceVerifier{DIDs: procurement.LocalDIDs{Ports: app.Instance.Ports(), Client: procurement.LocalHTTPClient()},
			RootDocument: app.document, Documents: protocol.NewDIDCache(128), Cache: protocol.NewSignatureCache(512)}}}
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
	if resolver, ok := app.Gateway.Verifier.DIDs.(procurement.LocalDIDs); ok {
		resolver.Client.CloseIdleConnections()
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
	manager := protocol.Management{Organization: strings.ToUpper(org) + "Msp", SubjectDigest: protocol.DigestBytes(cert.Raw)}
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
		TLSServerName: "peer-" + peerOrg, TLSRoot: peerCA(app.dir(), peerOrg), PeerMSP: strings.ToUpper(peerOrg) + "Msp", MSP: manager.Organization, Certificate: signcert, PrivateKey: key})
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

// ConsoleURL opens an operator session using a URL fragment kept on the browser side.
func (app *App) ConsoleURL() string {
	if !app.Instance.Demo || app.admin == "" {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d/#operator=%s", app.Instance.ConsolePort(), consoleToken(app.admin))
}

func consoleToken(admin string) string {
	if admin == "" {
		return ""
	}
	return protocol.DigestBytes([]byte("grad-console\x00" + admin))
}

// serve borrows the deployed trust root. All other resources live only for use.
func (m Manager) serve(ctx context.Context, i Instance, t *App, model demoagent.Config, use func(context.Context, *App) error) (err error) {
	apps := []*App{t}
	defer func() {
		for _, app := range apps[1:] {
			err = errors.Join(err, app.Close())
		}
	}()
	for _, domain := range []string{"A", "B", "C"} {
		app, err := m.openDomain(ctx, i, domain)
		if err != nil {
			return err
		}
		apps = append(apps, app)
	}
	c := apps[len(apps)-1]
	c.document = t.document
	if err := c.configureGateway(ctx); err != nil {
		return err
	}
	commerce, err := procurement.NewCommerce(ctx, c.wallet)
	if err != nil {
		return err
	}
	c.Gateway.Store, c.node.GatewayStore = commerce, commerce
	// Keep event invalidation alive until B has finished its last order.
	cache := fabric.NewCachedRegistry(c.Registry, 128, func() { c.Gateway.Verifier.Cache.Clear(); c.Gateway.Verifier.Documents.Clear() })
	c.Gateway.State = cache
	c.Gateway.EventLog = cachedRegistry{cache}
	stream, stop := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.Listen(stream, c.Registry, nil)
	}()
	defer func() { stop(); <-done }()

	admin := protocol.GenerateNonce()
	access := procurement.HTTPAccess{Base: c.URL("C"), Client: procurement.LocalHTTPClient(), ChallengeToken: procurement.ChallengeTokens(admin)}
	defer access.Client.CloseIdleConnections()
	nodes := make(map[string]*procurement.Domain)
	for _, app := range apps {
		domain := app.node.Local.Domain
		nodes[domain] = app.node
		if domain == "A" || domain == "B" {
			app.node.Access = access
		}
	}
	client := procurement.NewClient(nodes, access)
	if err := client.Bootstrap(ctx); err != nil {
		return fmt.Errorf("bootstrap session: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	session := &App{Instance: i, manager: m, Client: client, Gateway: procurement.Gateway{EventLog: c.Gateway.EventLog}, document: t.document, admin: admin}
	var runner *demoagent.Runner
	if i.Demo {
		runner = demoagent.New(model, nodes["B"], slog.Default())
	}
	listeners, err := session.listenHTTP(apps, runner)
	if err != nil {
		return err
	}
	return serveHTTP(ctx, listeners, func(ctx context.Context) error { return use(ctx, session) })
}

const httpShutdownTimeout = 5 * time.Second

type httpListener struct {
	net.Listener
	server *http.Server
	stop   func()
}

// The console receives only the three control operations on B's runner.
// No domain port accepts model or wallet management commands.
func (session *App) listenHTTP(apps []*App, runner *demoagent.Runner) ([]httpListener, error) {
	i := session.Instance
	ports := i.Ports()
	var listeners []httpListener
	bind := func(port int, handler http.Handler, stop func()) error {
		ln, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			for _, l := range listeners {
				l.Close()
			}
			if runner != nil {
				runner.Close()
			}
			return err
		}
		scoped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Grad-Allocation", i.Allocation)
			handler.ServeHTTP(w, r)
		})
		srv := &http.Server{Handler: scoped, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, WriteTimeout: 2 * time.Minute}
		listeners = append(listeners, httpListener{ln, srv, stop})
		return nil
	}
	for _, app := range apps {
		domain := app.node.Local.Domain
		if err := bind(ports[domain], procurement.HTTPDomain(domain, app.node, &app.Gateway, session.admin), nil); err != nil {
			return nil, err
		}
	}
	if runner != nil {
		view := web.InstanceView{Name: i.Name, Channel: i.Channel, Ports: ports}
		page := web.Handler(session.Client, view, session.Gateway.EventLog, consoleToken(session.admin), runner)
		if err := bind(i.ConsolePort(), page, runner.Close); err != nil {
			return nil, err
		}
	}
	return listeners, nil
}

// net/http gives a newly accepted connection several seconds to send its first
// header during Shutdown. Close preconnections promptly and drain active requests.
func serveHTTP(ctx context.Context, listeners []httpListener, use func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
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
		go func() {
			err := bound.server.Serve(bound.Listener)
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			statuses <- err
			cancel()
		}()
	}
	err := use(ctx)
	// The runner may still need all four HTTP listeners to finish an admitted order.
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
	for range listeners {
		err = errors.Join(err, <-statuses)
	}
	return err
}
