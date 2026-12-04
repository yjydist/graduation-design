package node

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"grad/framework/delegation"
	"grad/framework/gateway"
	"grad/framework/identity"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	frameworkdb "grad/framework/storage/postgres"
	"grad/framework/transport/gatewayhttp"
	"grad/framework/transport/mtls"
	"grad/framework/wallet"
	"grad/procurement/api"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/mcp"
	"grad/procurement/seed"
	appdb "grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

type runtime struct {
	binarySHA256    string
	cfg             seed.Config
	fixtures        *seed.Fixtures
	state           *state
	dids            protocol.DIDResolver
	database        *pgxpool.Pool
	journal         fabric.Journal
	writes          *identity.Service
	delegation      *delegation.Service
	wallet          *wallet.AgentWallet
	gateway         *gateway.AuthGateway
	gatewayStore    *frameworkdb.GatewayStore
	workflow        *appdb.WorkflowStore
	proposals       *appdb.ProposalStore
	actions         *appdb.ActionStore
	traces          *appdb.ToolTraceStore
	sessions        *auth.SessionService
	tokens          *auth.TokenService
	accounts        *appdb.SessionStore
	clients         map[string]*http.Client
	peerTLS         *tls.Config
	registryClients map[string]registry.Management
	access          *gatewayhttp.Client
	actorRoles      map[string]string
	stop            func()
}

func open(ctx context.Context, configFile string, startGateway bool) (*runtime, error) {
	var cfg seed.Config
	if err := provision.ReadJSON(configFile, &cfg); err != nil {
		return nil, err
	}
	if cfg.DomainID != "A" && cfg.DomainID != "B" && cfg.DomainID != "C" {
		return nil, errors.New("invalid local domain")
	}
	root := filepath.Dir(configFile)
	inst, err := seed.OpenInstance(filepath.Join(root, cfg.FabricDir))
	if err != nil {
		return nil, err
	}
	readRole := "domain" + cfg.DomainID
	if cfg.DomainID == "C" {
		readRole = "read"
	}
	inst, err = inst.ForDomain(cfg.DomainID, readRole, os.Getenv("WORKBENCH_PEER_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	deploy, err := inst.LoadDeployment()
	if err != nil {
		return nil, err
	}
	if deploy.DeploymentID != cfg.DeploymentID {
		return nil, ledger.ErrDeploymentMismatch
	}
	fixtures, err := seed.LoadFixtures(inst)
	if err != nil || fixtures.DeploymentID != cfg.DeploymentID {
		return nil, ledger.ErrDeploymentMismatch
	}
	dids, err := provision.LoadDIDArchive(inst, deploy.Bootstrap.Root)
	if err != nil {
		return nil, err
	}
	password, err := readSecret(filepath.Join(root, "postgres-password"))
	if err != nil {
		return nil, err
	}
	dbHost := cfg.DatabaseHost
	if override := os.Getenv("WORKBENCH_DATABASE_HOST"); override != "" {
		dbHost = override
	}
	dsn := url.URL{Scheme: "postgres", User: url.UserPassword("workbench", password), Host: dbHost, Path: "workbench", RawQuery: "sslmode=disable"}
	database, err := frameworkdb.OpenDatabase(ctx, dsn.String())
	if err != nil {
		return nil, err
	}
	rt := &runtime{
		cfg: cfg, fixtures: fixtures, database: database,
		state:   &state{instance: inst, deploy: deploy, db: database},
		journal: fabric.NewJournal(inst, database, cfg.DeploymentID),
		dids:    dids, actorRoles: map[string]string{},
		stop: database.Close,
	}
	if err := rt.configure(ctx, root, startGateway); err != nil {
		rt.stop()
		return nil, err
	}
	return rt, nil
}

func (rt *runtime) configure(ctx context.Context, dir string, startGateway bool) error {
	if err := rt.state.instance.ApplyCommittedRegistry(ctx, rt.database, rt.state.deploy); err != nil {
		return err
	}
	rt.state.provider = fabric.NewStateProvider(rt.database, rt.state.deploy, nil)
	if startGateway && rt.cfg.DomainID == "C" {
		provider, stop, err := rt.state.instance.StartStateProvider(ctx, rt.database, rt.state.deploy, "probe1", "")
		if err != nil {
			return err
		}
		rt.state.provider, rt.state.online = provider, true
		rt.stop = func() { stop(); rt.database.Close() }
	}
	if err := appdb.ApplySchema(ctx, rt.database); err != nil {
		return err
	}
	rt.actions = appdb.NewActionStore(rt.database, rt.cfg.DeploymentID)
	rt.workflow = appdb.NewWorkflowStore(rt.database, rt.cfg.DeploymentID)
	rt.proposals = appdb.NewProposalStore(rt.database, rt.cfg.DeploymentID, rt.cfg.DomainID)
	rt.traces = appdb.NewToolTraceStore(rt.database, rt.cfg.DeploymentID, rt.cfg.DomainID)
	rt.accounts = appdb.NewSessionStore(rt.database, rt.cfg.DeploymentID, rt.cfg.DomainID)
	for _, role := range seed.LocalActors(rt.cfg.DomainID) {
		if actor := rt.fixtures.Identities[role]; actor.Kind == registry.EntityAgent {
			rt.actorRoles[actor.ID] = role
		}
	}
	authority := authority{state: rt.state, domain: rt.cfg.DomainID, actors: rt.actorRoles}
	session, err := auth.NewSessionService(rt.accounts, rt.cfg.DomainID, authority, passwords{})
	if err != nil {
		return err
	}
	rt.sessions = session
	rt.tokens, err = auth.NewTokenService(appdb.NewTokenStore(rt.database, rt.cfg.DeploymentID, rt.cfg.DomainID),
		rt.cfg.DeploymentID, rt.cfg.DomainID, authority, authority)
	if err != nil {
		return err
	}
	accounts := make([]auth.AccountSeed, 0, len(rt.cfg.Accounts))
	for _, account := range rt.cfg.Accounts {
		management, _, err := rt.state.instance.Role(account.FabricRole)
		if err != nil {
			return err
		}
		password, err := readSecret(filepath.Join(dir, account.PasswordFile))
		if err != nil {
			return err
		}
		accounts = append(accounts, auth.AccountSeed{
			Principal: auth.Principal{DomainID: rt.cfg.DomainID, SubjectID: account.Subject, Role: account.Role, Management: management},
			Username:  account.Username, Password: password,
		})
	}
	if err := rt.sessions.SeedAccounts(ctx, accounts); err != nil {
		return err
	}
	if !startGateway {
		return nil
	}

	if err := rt.buildTransport(dir); err != nil {
		return err
	}
	if err := rt.bindRegistryClients(); err != nil {
		return err
	}
	repository := frameworkdb.NewRegistryStore(rt.database)
	rt.writes = identity.NewService(repository, rt.cfg.DeploymentID, rt.state.deploy.Bootstrap.Root.Management, rt.journal)
	rt.delegation, err = delegation.New(delegation.Config{
		DeploymentID: rt.cfg.DeploymentID, State: rt.state,
		Initiation: rt.state.full, Materials: repository, DIDs: rt.dids, Write: rt.writeGrant,
	})
	if err != nil {
		return err
	}
	intents, err := frameworkdb.NewWalletIntentStore(rt.database, rt.cfg.DeploymentID)
	if err != nil {
		return err
	}
	rt.wallet, err = wallet.New(wallet.Config{
		DeploymentID: rt.cfg.DeploymentID, Audience: rt.cfg.Peers["C"].URL,
		Store: intents, Gateway: rt.access, ValidateScope: rt.verifyWalletScope,
		ValidateActionResult: domain.ValidateActionResult, ExemptConstraints: domain.ExemptActionConstraints,
		RetryCommittedDenial: func(req protocol.AccessRequest, code string) bool {
			return req.Action == domain.OrderCreate && domain.RetryOrderDenial(code)
		},
		ResolveRecipient: rt.recipient, SubmitGrant: rt.submitWalletGrant,
	})
	if err != nil {
		return err
	}
	for _, role := range seed.LocalActors(rt.cfg.DomainID) {
		record := rt.fixtures.Identities[role]
		credential := rt.fixtures.Credentials[role]
		key, err := provision.LoadECPrivateKeyPEM(rt.state.instance.PrivatePath("app", role+".key.pem"))
		if err != nil {
			return err
		}
		presentation, err := rt.presentation(role)
		if err != nil {
			return err
		}
		if err := rt.wallet.RegisterSigner(wallet.Signer{
			DID: record.ID, KeyID: record.KeyID, KeyVersion: record.KeyVersion, CredentialID: credential.ID,
			PrivateKey: key, Presentation: presentation,
		}); err != nil {
			return err
		}
	}
	if rt.cfg.DomainID == "C" {
		return rt.configureGateway(ctx)
	}
	return nil
}

// bindRegistryClients connects approved transport leaves to local signing
// enrollments. A peer or auditor transport key grants no management authority.
func (rt *runtime) bindRegistryClients() error {
	rt.registryClients = make(map[string]registry.Management, len(rt.cfg.RegistryClients))
	for role, fingerprint := range rt.cfg.RegistryClients {
		if !registry.IsDigest(fingerprint) || fingerprint == rt.cfg.AuditorFingerprint ||
			!slices.Contains(seed.LocalRoles(rt.cfg.DomainID), role) || role == "read" || role == "probe1" {
			return fmt.Errorf("invalid registry client binding for %s", role)
		}
		for _, peer := range rt.cfg.Peers {
			if fingerprint == peer.Fingerprint {
				return errors.New("registry client and peer transport certificates must be distinct")
			}
		}
		caller, _, err := rt.state.instance.Role(role)
		if err != nil {
			return err
		}
		if !caller.Valid() || caller.MSPID != rt.cfg.DomainID+"Msp" || rt.registryClients[fingerprint].Valid() {
			return fmt.Errorf("invalid or duplicate registry client binding for %s", role)
		}
		rt.registryClients[fingerprint] = caller
	}
	return nil
}

func (rt *runtime) buildTransport(dir string) error {
	if fingerprint := rt.cfg.AuditorFingerprint; fingerprint != "" {
		if rt.cfg.DomainID != "C" || !registry.IsDigest(fingerprint) {
			return errors.New("invalid auditor certificate binding")
		}
		for _, peer := range rt.cfg.Peers {
			if fingerprint == peer.Fingerprint {
				return errors.New("auditor and peer transport certificates must be distinct")
			}
		}
	}
	material, err := mtls.LoadMaterial(filepath.Join(dir, "internal.crt"), filepath.Join(dir, "internal.key"), filepath.Join(dir, "internal-ca.crt"))
	if err != nil {
		return err
	}
	if len(material.Certificate.Certificate) == 0 || registry.Digest(material.Certificate.Certificate[0]) != rt.cfg.Peers[rt.cfg.DomainID].Fingerprint {
		return errors.New("internal certificate does not match domain binding")
	}
	rt.peerTLS = &tls.Config{
		MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs: material.RootCAs, Certificates: []tls.Certificate{material.Certificate},
	}
	rt.clients = make(map[string]*http.Client, 3)
	for _, domain := range []string{"A", "B", "C"} {
		peer := rt.cfg.Peers[domain]
		endpoint, err := url.Parse(peer.URL)
		if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil ||
			endpoint.Path != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" || !registry.IsDigest(peer.Fingerprint) {
			return fmt.Errorf("invalid transport configuration for %s", domain)
		}
		rt.clients[domain] = mtls.NewClient(&tls.Config{
			MinVersion: tls.VersionTLS13, RootCAs: material.RootCAs, Certificates: []tls.Certificate{material.Certificate},
			VerifyConnection: func(connection tls.ConnectionState) error {
				if len(connection.PeerCertificates) == 0 || registry.Digest(connection.PeerCertificates[0].Raw) != peer.Fingerprint {
					return errors.New("peer does not match approved leaf certificate")
				}
				return nil
			},
		}, 25*time.Second)
	}
	rt.access, err = gatewayhttp.NewClient(rt.cfg.Peers["C"].URL, rt.clients["C"], rt.clients["C"], nil)
	return err
}

func (rt *runtime) configureGateway(ctx context.Context) error {
	if err := rt.actions.SeedCatalog(ctx); err != nil {
		return err
	}
	rt.gatewayStore, _ = frameworkdb.NewGatewayStore(rt.database, rt.cfg.DeploymentID)
	root := rt.state.deploy.Bootstrap.Root
	files, digest, err := domain.PolicyBundle(policy.Manifest{
		DeploymentID: rt.cfg.DeploymentID, ServiceDID: seed.SubjectC, PolicyID: "procurement", PolicyVersion: "1",
	}, root, nil)
	if err != nil {
		return err
	}
	engine, err := policy.Load(ctx, files, digest, rt.cfg.DeploymentID, seed.SubjectC, root)
	if err != nil {
		return err
	}
	role, did := seed.TransportRole("C")
	roleA, didA := seed.TransportRole("A")
	roleB, didB := seed.TransportRole("B")
	rt.gateway, err = gateway.New(gateway.Config{
		DeploymentID: rt.cfg.DeploymentID, Audience: rt.cfg.Peers["C"].URL, ServiceDID: seed.SubjectC,
		ServiceRole: "supplier-service", State: rt.state.provider,
		Store: proposalAuditStore{GatewayStore: rt.gatewayStore, proposals: rt.proposals}, DIDs: rt.dids, Policy: engine,
		Actions: domain.Actions(rt.actions), Auditors: []gateway.CallerIdentity{
			rt.auditorIdentity(),
			reconciliationVerifier,
		},
		ContextUpdaters: []gateway.CallerIdentity{{DID: didA, Role: roleA}, {DID: did, Role: role}},
		AuthorizeRecovery: func(c gateway.CallerIdentity, actor string) bool {
			return c.DID == didB && c.Role == roleB && (actor == rt.fixtures.Identities["B1"].ID || actor == rt.fixtures.Identities["B2"].ID)
		},
	})
	return err
}

func (rt *runtime) writeGrant(ctx context.Context, key string, caller registry.Management, method string, input json.RawMessage) (*ledger.OperationReceipt, error) {
	role, found := rt.state.instance.RoleForManagement(caller)
	if !found {
		return nil, registry.NewError(protocol.ErrCodeRootAuthorityInvalid, "no local signing enrollment")
	}
	operation, err := rt.journal.Write(ctx, key, role, method, input)
	if err != nil {
		return nil, err
	}
	if operation != nil && operation.Status == "FAILED" && operation.FailureCode != nil {
		return operation.Receipt(), registry.NewError(*operation.FailureCode, "ledger rejected the original operation")
	}
	expectedErr := fabric.ExpectOperation(operation, "VALID")
	return operation.Receipt(), expectedErr
}

func (rt *runtime) presentation(role string) (string, error) {
	return readSecret(rt.state.instance.PrivatePath("credentials", role+".sdjwt"))
}

type passwords struct{}

func (passwords) Hash(secret string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(secret), bcrypt.DefaultCost)
}

func (passwords) Matches(hash []byte, secret string) bool {
	registered := len(hash) > 0
	if !registered {
		hash = []byte("$2a$10$aiXbteZD6qKoEZVF8MKsS.Y5HQFohkKgsP3kBG9j5qZl3GuO/I7lO")
	}
	return bcrypt.CompareHashAndPassword(hash, []byte(secret)) == nil && registered
}

func Serve(ctx context.Context, configFile string) error {
	rt, err := open(ctx, configFile, true)
	if err != nil {
		return err
	}
	defer rt.stop()

	rt.binarySHA256, err = executableSHA256()
	if err != nil {
		return fmt.Errorf("measure procurement-node executable: %w", err)
	}

	assistant, err := api.NewAssistant(os.Getenv("AGENT_ASSISTANT_URL"), os.Getenv("AGENT_MCP_URL"), os.Getenv("AGENT_ASSISTANT_READY_URL"))
	if err != nil {
		return err
	}
	workflow := rt.workbenchWorkflow()
	mcpHandler, err := mcp.NewServer(rt.tokens, workflow, rt.traces, slog.Default())
	if err != nil {
		return err
	}
	actors := make([]string, 0, len(rt.actorRoles))
	for did := range rt.actorRoles {
		actors = append(actors, did)
	}
	sort.Strings(actors)
	browser := api.Browser{
		Domain: rt.cfg.DomainID, Session: rt.sessions, Tokens: rt.tokens, Workflow: workflow,
		Management: rt, MCP: mcpHandler, Assistant: assistant, LocalActors: actors, ToolTraces: rt.runToolTraces, DispatchTraces: rt.traces.ToolTracesForRuns,
		BuildIdentity: rt.buildIdentity, ConfirmProposal: rt.proposalService().Confirm,
		ChatProposals:        rt.proposals.ProposalsForRequest,
		PresentedProposals:   rt.proposals.PresentedProposals,
		EditPurchaseProposal: rt.editPurchaseProposal,
		Ready: func(ctx context.Context) error {
			if rt.gateway != nil {
				return rt.gateway.CheckReady(ctx)
			}
			return rt.state.refresh(ctx)
		},
	}
	server := func(address string, handler http.Handler) *http.Server {
		return &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout: 30 * time.Second, WriteTimeout: 65 * time.Second, IdleTimeout: time.Minute}
	}
	internal := server(rt.cfg.InternalAddr, rt.internalHandler())
	internal.TLSConfig = rt.peerTLS
	public := server(rt.cfg.BrowserAddr, browser.Handler())
	return serveHTTP(ctx, public, internal, rt.runBackground)
}

// serveHTTP couples the listeners and background work to one cancellation
// scope and gives them a shared deadline to drain before releasing resources.
func serveHTTP(ctx context.Context, public, internal *http.Server, background func(context.Context)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	requestContext := func(net.Listener) context.Context { return ctx }
	public.BaseContext, internal.BaseContext = requestContext, requestContext

	peer, err := net.Listen("tcp", internal.Addr)
	if err != nil {
		return err
	}
	defer peer.Close()
	entry, err := net.Listen("tcp", public.Addr)
	if err != nil {
		return err
	}
	defer entry.Close()
	failed := make(chan error, 2)
	go func() { failed <- internal.ServeTLS(peer, "", "") }()
	go func() { failed <- public.Serve(entry) }()
	workers := make(chan struct{})
	go func() {
		defer close(workers)
		background(ctx)
	}()
	var runErr error
	select {
	case <-ctx.Done():
	case err := <-failed:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}
	cancel()
	stop, stopCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer stopCancel()
	drained := make(chan error, 2)
	for _, server := range []*http.Server{public, internal} {
		go func() {
			err := server.Shutdown(stop)
			if err != nil {
				err = errors.Join(err, server.Close())
			}
			drained <- err
		}()
	}
	return errors.Join(runErr, <-drained, <-drained, awaitWorkers(stop, workers))
}

func awaitWorkers(ctx context.Context, workers <-chan struct{}) error {
	select {
	case <-workers:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func IssueActorToken(ctx context.Context, configFile, subject, output string) error {
	rt, err := open(ctx, configFile, false)
	if err != nil {
		return err
	}
	defer rt.stop()
	admin, err := rt.accounts.Account(ctx, "admin")
	if err != nil || admin == nil {
		return errors.New("active local admin account required")
	}
	issued, err := rt.tokens.Issue(ctx, admin.Principal, auth.TokenRequest{
		Kind: auth.TokenActor, SubjectDID: subject, Lifetime: 24 * time.Hour,
	})
	if err != nil {
		return err
	}
	return provision.WritePrivateFile(output, []byte(issued.Bearer+"\n"))
}
