package bootstrap

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/adapter/fabricauthority"
	"grad/platform/adapter/fabricregistry"
	"grad/platform/adapter/gatewayclient"
	"grad/platform/adapter/password"
	"grad/platform/agent/llm"
	"grad/platform/bootstrap/prepare"
	"grad/platform/core/dao"
	"grad/platform/core/domain/auth"
	"grad/platform/core/domain/dispatch"
	"grad/platform/core/domain/evidence"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/policy"
	"grad/platform/core/domain/procurement"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger"
	"grad/platform/core/ledger/fabric"
	"grad/platform/core/ledger/provision"
	"grad/platform/internal/workbenchmodel"
	"grad/platform/seed"
	apigw "grad/platform/service/api/gateway"
	"grad/platform/service/api/interdomain"
	apiwb "grad/platform/service/api/workbench"
	"grad/protocol"
	"grad/protocol/registry"
)

// Workbench exposes distinct browser and mutually authenticated service listeners.
type Workbench struct {
	Browser, Internal         http.Handler
	BrowserAddr, InternalAddr string
	InternalTLS               *tls.Config
	close                     func()
}

// Close stops background loops, state providers, and database pools owned by Workbench.
func (w *Workbench) Close() {
	if w != nil && w.close != nil {
		w.close()
	}
}

// StartWorkbench composes one domain's L2 domain services, L3 HTTP/MCP servers,
// and L4 agent adapters from a local workbench config.json file.
func StartWorkbench(parent context.Context, configPath string) (*Workbench, error) {
	var cfg prepare.Config
	if err := provision.ReadJSON(configPath, &cfg); err != nil {
		return nil, fmt.Errorf("read workbench configuration: %w", err)
	}
	localRoles := prepare.LocalRoles(cfg.DomainID)
	if len(localRoles) == 0 || !registry.IsDigest(cfg.DeploymentID) || cfg.FabricDir == "" || cfg.BrowserAddr == "" || cfg.InternalAddr == "" {
		return nil, fmt.Errorf("invalid workbench deployment, domain, or listeners")
	}
	if len(cfg.Peers) != 3 {
		return nil, fmt.Errorf("A, B and C peer bindings are required")
	}
	dir := filepath.Dir(configPath)
	inst, err := seed.OpenInstance(filepath.Join(dir, cfg.FabricDir))
	if err != nil {
		return nil, err
	}
	reader := "domain" + cfg.DomainID
	if cfg.DomainID == "C" {
		reader = "read"
	}
	inst, err = inst.ForDomain(cfg.DomainID, reader, os.Getenv("WORKBENCH_PEER_ENDPOINT"))
	if err != nil {
		return nil, err
	}
	dep, err := inst.LoadDeployment()
	if err != nil {
		return nil, err
	}
	if dep.DeploymentID != cfg.DeploymentID {
		return nil, fmt.Errorf("%w: workbench deployment pin", ledger.ErrDeploymentMismatch)
	}

	ctx, cancel := context.WithCancel(parent)
	out := &Workbench{BrowserAddr: cfg.BrowserAddr, InternalAddr: cfg.InternalAddr}
	var wg sync.WaitGroup
	var cleanup []func()
	out.close = sync.OnceFunc(func() {
		cancel()
		wg.Wait()
		for i := len(cleanup) - 1; i >= 0; i-- {
			cleanup[i]()
		}
	})
	started := false
	defer func() {
		if !started {
			out.Close()
		}
	}()

	setup, stopSetup := context.WithTimeout(ctx, 45*time.Second)
	defer stopSetup()

	db, err := openWorkbenchDB(setup, dir, cfg)
	if err != nil {
		return nil, err
	}
	cleanup = append(cleanup, db.Close)
	if err := dao.Up(setup, db); err != nil {
		return nil, err
	}
	if err := dao.BindWorkbenchStore(setup, db, dep.DeploymentID, cfg.DomainID); err != nil {
		return nil, err
	}
	syncFn := func(callCtx context.Context) error {
		return inst.SyncCommittedRegistry(callCtx, db, dep)
	}
	if err := syncFn(setup); err != nil {
		return nil, err
	}

	mgmt, err := newFabricManagement(db, inst, dep, localRoles)
	if err != nil {
		return nil, err
	}
	actors, err := readLocalActors(setup, inst, cfg)
	if err != nil {
		return nil, err
	}
	rawCerts, err := loadRawCertifications(inst)
	if err != nil {
		return nil, err
	}
	grantLedger := fabricregistry.NewGrantLedger(db, dep)
	delivery := domreg.NewDeliveryService(dao.NewRegistryStore(db), dep.DeploymentID)
	certifications, err := domreg.SyncCertifications(setup, grantLedger, delivery, dep.DeploymentID, dep.Bootstrap.Root, cfg.DomainID, rawCerts, time.Now())
	if err != nil {
		return nil, err
	}
	grants, err := domreg.NewGrantOperations(domreg.GrantOperationsConfig{
		DeploymentID:   dep.DeploymentID,
		Bootstrap:      dep.Bootstrap,
		DomainID:       cfg.DomainID,
		Store:          dao.NewGrantStore(db, dep.DeploymentID, cfg.DomainID),
		Ledger:         grantLedger,
		Delivery:       delivery,
		Management:     mgmt,
		Actors:         actors,
		Certifications: certifications,
		Sync:           syncFn,
	})
	if err != nil {
		return nil, err
	}

	root := dep.Bootstrap.Root
	rootDocRaw, err := os.ReadFile(inst.RegistryPath(provision.DIDRelPath(root.DID)))
	if err != nil {
		return nil, err
	}
	internalTLS, clients, resolver, err := interdomain.BuildSecureTransport(interdomain.TransportConfig{
		DomainID: cfg.DomainID,
		CertPath: filepath.Join(dir, "internal.crt"),
		KeyPath:  filepath.Join(dir, "internal.key"),
		CAPath:   filepath.Join(dir, "internal-ca.crt"),
		Peers:    cfg.Peers,
		RootPreseed: protocol.RootPreseed{
			DID:               root.DID,
			KeyID:             root.KeyID,
			KeyVersion:        root.KeyVersion,
			PublicKeyHex:      root.PublicKey,
			DIDDocumentDigest: root.DocumentDigest,
			RawDocument:       rootDocRaw,
		},
	})
	if err != nil {
		return nil, err
	}
	out.InternalTLS = internalTLS
	peerClient := interdomain.NewPeerClient(cfg.Peers, clients)

	recipients := make(map[string]procurement.GrantRecipient, len(cfg.Actors))
	for name, ref := range cfg.Actors {
		recipients[name] = procurement.GrantRecipient{DID: ref.DID, CredentialID: ref.CredentialID}
	}

	var (
		gwSvc       *domgw.Service
		gwServer    *apigw.Server
		walletCtx   *wallet.WalletContext
		runnerCfg   llm.RunnerConfig
		supplier    *domgw.SupplierWorkbench
		browserProc *procurement.Service
		dispatchSvc *dispatch.DispatchService
	)

	if cfg.DomainID == "C" {
		var closeGateway func()
		gwSvc, gwServer, closeGateway, err = startWorkbenchGateway(ctx, setup, inst, dep, db, resolver)
		if err != nil {
			return nil, err
		}
		cleanup = append(cleanup, closeGateway)
	} else {
		runnerCfg, err = loadWorkbenchRunnerConfig(cfg.DomainID)
		if err != nil {
			return nil, err
		}
		walletCtx, err = newWorkbenchWallet(dep, cfg, db, clients["C"], grants, actors, recipients)
		if err != nil {
			return nil, err
		}
	}

	authority := procurement.RegistryAuthority{
		Registry:       fabricauthority.Registry{Instance: inst},
		DeploymentID:   dep.DeploymentID,
		TaskCreator:    dep.Bootstrap.TaskCreator,
		RootKeyVersion: dep.Bootstrap.Root.KeyVersion,
	}
	switch cfg.DomainID {
	case "A":
		authority.EligibleServiceIDs = []string{cfg.Actors["PA"].DID}
		browserProc, err = procurement.NewService(procurement.ServiceConfig{
			Store:          dao.NewProcurementStore(db, dep.DeploymentID, cfg.DomainID),
			DeploymentID:   dep.DeploymentID,
			TaskCreatorDID: dep.Bootstrap.TaskCreator.Subject,
			ResourceID:     dep.Bootstrap.ResourceID,
			ReadGrant:      readWorkbenchRecord[registry.Grant](inst, registry.KeyKindGrant),
			DomainID:       cfg.DomainID,
			DelegateDID:    cfg.Actors["A1"].DID,
			Actors:         actors,
			Recipients:     recipients,
			Management:     mgmt,
			Grants:         grants,
			Wallet:         walletCtx,
			Advisor:        &draftAdvisorAdapter{runner: runnerCfg, delegateDID: cfg.Actors["A1"].DID},
			Delegator:      &delegateRunnerAdapter{runner: runnerCfg},
			Peers:          peerClient,
			ReportFailure:  workbenchRunFailures(slog.With("domain", "A", "worker", "procurement")),
		})
		if err != nil {
			return nil, err
		}
	case "B":
		authority.EligibleServiceIDs = []string{prepare.BPurchasingAuthorityDID}
		dispatchSvc, err = dispatch.NewDispatchService(dispatch.DispatchConfig{
			Store:         dao.NewDispatchStore(db, dep.DeploymentID),
			DeploymentID:  dep.DeploymentID,
			DomainID:      cfg.DomainID,
			DelegateDID:   cfg.Actors["A1"].DID,
			ActorB1:       recipients["B1"],
			Grants:        grants,
			Wallet:        walletCtx,
			Executor:      &executeRunnerAdapter{runner: runnerCfg},
			Peers:         peerClient,
			ReportFailure: workbenchRunFailures(slog.With("domain", "B", "worker", "dispatch")),
		})
		if err != nil {
			return nil, err
		}
	case "C":
		authority.EligibleServiceIDs = []string{dep.Bootstrap.ResourceOwner}
		supplier = &domgw.SupplierWorkbench{
			Access:       gwSvc,
			Tasks:        supplierTaskReader{instance: inst, db: db, deployment: dep},
			Grants:       grants,
			DeploymentID: dep.DeploymentID,
			Buyer:        recipients["U"],
			OwnerDID:     dep.Bootstrap.ResourceOwner,
			BrokerDID:    cfg.Actors["B1"].DID,
		}
	}

	authSvc := procurement.NewAuthorityService(dep.DeploymentID, authority, mgmt)
	sessionSvc, err := auth.NewSessionService(dao.NewSessionStore(db, dep.DeploymentID, cfg.DomainID), cfg.DomainID, authSvc, password.Bcrypt{})
	if err != nil {
		return nil, err
	}
	evidenceSvc := evidence.NewService(evidence.Config{
		Procurement: browserProc,
		Grants:      grants,
		Gateway:     gwSvc,
		Peers:       peerClient,
		ReadGrant:   readWorkbenchRecord[registry.Grant](inst, registry.KeyKindGrant),
	})

	readyFn := func(callCtx context.Context) error {
		if err := db.Ping(callCtx); err != nil {
			return err
		}
		peer, err := inst.ReadPeer()
		if err != nil {
			return err
		}
		defer peer.Close()
		if err := dep.ValidatePeer(callCtx, peer); err != nil {
			return err
		}
		if gwSvc != nil {
			if _, err := gwSvc.CheckReady(callCtx); err != nil {
				return err
			}
		}
		return nil
	}

	browserServer, err := apiwb.NewServer(apiwb.Config{
		DeploymentID: dep.DeploymentID,
		DomainID:     cfg.DomainID,
		Sessions:     sessionSvc,
		Authority:    authSvc,
		Procurement:  browserProc,
		Evidence:     evidenceSvc,
		Ready:        readyFn,
	})
	if err != nil {
		return nil, err
	}
	accounts, err := accountSeeds(dir, inst, cfg)
	if err != nil {
		return nil, err
	}
	if err := sessionSvc.SeedAccounts(setup, accounts); err != nil {
		return nil, err
	}
	out.Browser = browserServer.Handler()

	docs, err := provision.LoadAllDIDDocs(inst)
	if err != nil {
		return nil, err
	}
	bindings := interdomain.Bindings{Peers: cfg.Peers, DIDDocs: docs}
	switch cfg.DomainID {
	case "A":
		out.Internal, err = interdomain.NewDIDDocHandler("A", bindings)
	case "B":
		var server *interdomain.DomainBServer
		server, err = interdomain.NewDomainBServer(bindings, dispatchSvc, walletCtx)
		if err == nil {
			out.Internal = server.Handler()
		}
	case "C":
		var server *interdomain.DomainCServer
		server, err = interdomain.NewDomainCServer(bindings, supplier, gwSvc, cfg.Actors["B1"].DID, gwServer.Handler())
		if err == nil {
			out.Internal = server.Handler()
		}
	}
	if err != nil {
		return nil, err
	}

	startWorker := func(name string, run func(context.Context) error) {
		wg.Go(func() {
			runWorkbenchWorker(ctx, slog.With("domain", cfg.DomainID, "worker", name), run)
		})
	}
	startWorker("management recovery", mgmt.RunRecovery)
	if browserProc != nil {
		startWorker("procurement", browserProc.ProcessPending)
	}
	if dispatchSvc != nil {
		startWorker("dispatch", dispatchSvc.ProcessPending)
	}
	if gwSvc != nil {
		sender := gatewayclient.NewHTTPReceiptSender(clients["B"], cfg.Peers["B"].URL+interdomain.PathOrderOutcomeReceipts)
		startWorker("order receipts", func(callCtx context.Context) error {
			_, err := gwSvc.DeliverPendingReceipts(callCtx, sender)
			return err
		})
	}
	started = true
	return out, nil
}

// workbenchRunFailures logs resolved attempt faults without backing off other
// runs in the same worker. The worker reports failed iterations separately.
func workbenchRunFailures(logger *slog.Logger) workbenchmodel.RunFailureReporter {
	return func(ctx context.Context, failure workbenchmodel.RunFailure) {
		logger.WarnContext(ctx, "workbench run attempt failed", "runId", failure.RunID, "stage", failure.Stage, "code", failure.Code)
	}
}

// runWorkbenchWorker retries failed iterations with capped exponential backoff.
func runWorkbenchWorker(ctx context.Context, logger *slog.Logger, run func(context.Context) error) {
	const interval, maxDelay = time.Second, 30 * time.Second
	delay := interval
	for ctx.Err() == nil {
		err := run(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			delay = interval
		} else {
			code := workbenchmodel.FailureCode(err, registry.ErrCodeStateUnavailable)
			logger.WarnContext(ctx, "workbench background operation failed", "code", code, "retryIn", delay)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if err != nil {
			delay = min(2*delay, maxDelay)
		}
	}
}

func openWorkbenchDB(ctx context.Context, dir string, cfg prepare.Config) (*pgxpool.Pool, error) {
	pwd, err := os.ReadFile(filepath.Join(dir, "postgres-password"))
	if err != nil {
		return nil, err
	}
	host := os.Getenv("WORKBENCH_DATABASE_HOST")
	if host == "" {
		host = cfg.DatabaseHost
	}
	if _, _, err := net.SplitHostPort(host); err != nil {
		return nil, fmt.Errorf("invalid workbench database address")
	}
	dsn := url.URL{
		Scheme:   "postgres",
		Host:     host,
		User:     url.UserPassword("workbench", strings.TrimSpace(string(pwd))),
		Path:     "/workbench",
		RawQuery: "sslmode=disable",
	}
	poolConfig, err := pgxpool.ParseConfig(dsn.String())
	if err != nil {
		return nil, fmt.Errorf("invalid workbench database configuration")
	}
	poolConfig.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("open workbench database")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("workbench database unavailable")
	}
	return pool, nil
}

func loadRawCertifications(inst *fabric.Instance) (map[string]string, error) {
	certs := make(map[string]string, 3)
	for _, dom := range []string{"A", "B", "C"} {
		raw, err := os.ReadFile(inst.RegistryPath("certifications", dom+".jws"))
		if err != nil {
			return nil, err
		}
		certs[dom] = string(raw)
	}
	return certs, nil
}

func accountSeeds(dir string, inst *fabric.Instance, cfg prepare.Config) ([]auth.AccountSeed, error) {
	var out []auth.AccountSeed
	for _, acct := range cfg.Accounts {
		if !slices.Contains(prepare.LocalRoles(cfg.DomainID), acct.FabricRole) ||
			acct.PasswordFile == "" || filepath.Base(acct.PasswordFile) != acct.PasswordFile {
			return nil, fmt.Errorf("invalid local workbench account configuration")
		}
		mgmt, _, err := inst.Role(acct.FabricRole)
		if err != nil {
			return nil, err
		}
		pwd, err := os.ReadFile(filepath.Join(dir, acct.PasswordFile))
		if err != nil {
			return nil, err
		}
		out = append(out, auth.AccountSeed{
			Username: acct.Username,
			Password: strings.TrimSpace(string(pwd)),
			Principal: auth.Principal{
				DomainID:   cfg.DomainID,
				SubjectID:  acct.Subject,
				Role:       acct.Role,
				Management: mgmt,
			},
		})
	}
	return out, nil
}

func readLocalActors(ctx context.Context, inst *fabric.Instance, cfg prepare.Config) (map[string]domreg.GrantActor, error) {
	peer, err := inst.ReadPeer()
	if err != nil {
		return nil, err
	}
	defer peer.Close()
	out := make(map[string]domreg.GrantActor)
	for _, role := range prepare.LocalActors(cfg.DomainID) {
		ref := cfg.Actors[role]
		identity, err := fabric.ReadLedgerRecord[registry.Identity](ctx, peer, "identity", ref.DID)
		if err != nil {
			return nil, err
		}
		cred, err := fabric.ReadLedgerRecord[registry.Credential](ctx, peer, "credential", ref.CredentialID)
		if err != nil {
			return nil, err
		}
		management, _, err := inst.Role(role)
		if err != nil {
			return nil, err
		}
		if identity.Domain != cfg.DomainID || identity.Management != management || cred.Subject != identity.ID ||
			identity.Status != registry.Active || cred.Status != registry.Active || cred.SubjectKeyVersion != identity.KeyVersion ||
			!cred.Interval.Current(time.Now(), registry.ClockError) {
			return nil, fmt.Errorf("workbench actor %s lacks active local binding", role)
		}
		private, err := provision.LoadECPrivateKeyPEM(inst.PrivatePath("app", role+".key.pem"))
		if err != nil {
			return nil, err
		}
		key, err := protocol.FormatAppPublicKey(&private.PublicKey)
		if err != nil || key != identity.PublicKey {
			return nil, fmt.Errorf("workbench actor %s application key mismatch", role)
		}
		presentation, err := os.ReadFile(inst.RegistryPath("credentials", role+".sdjwt"))
		if err != nil {
			return nil, err
		}
		out[role] = domreg.GrantActor{
			Signer: wallet.Signer{
				Actor:             role,
				DID:               identity.ID,
				KeyID:             identity.KeyID,
				KeyVersion:        identity.KeyVersion,
				DomainID:          identity.Domain,
				EntityType:        identity.Kind,
				CredentialID:      cred.ID,
				PrivateKey:        private,
				SDJWTPresentation: string(presentation),
			},
			Management: management,
		}
	}
	return out, nil
}

func loadWorkbenchRunnerConfig(domainID string) (llm.RunnerConfig, error) {
	runner := llm.LoadRunnerConfigFromEnv()
	if keyFile := os.Getenv("LLM_API_KEY_FILE"); keyFile != "" {
		key, err := os.ReadFile(keyFile)
		if err != nil && (!os.IsNotExist(err) || runner.APIKey == "") {
			return llm.RunnerConfig{}, fmt.Errorf("read mounted model credential")
		}
		if err == nil {
			runner.APIKey = strings.TrimSpace(string(key))
		}
	}
	if runner.Model == "" || runner.APIKey == "" {
		return llm.RunnerConfig{}, fmt.Errorf("workbench domain %s requires model configuration", domainID)
	}
	return runner, nil
}

func startWorkbenchGateway(
	ctx, setup context.Context,
	inst *fabric.Instance,
	dep *fabric.Deployment,
	db *pgxpool.Pool,
	resolver protocol.DIDResolver,
) (*domgw.Service, *apigw.Server, func(), error) {
	if err := PrepareGatewayDatabase(setup, db, dep.DeploymentID, defaultSupplierID); err != nil {
		return nil, nil, nil, err
	}
	src, stop, err := inst.StartStateProvider(ctx, db, dep, "probe1", "")
	if err != nil {
		return nil, nil, nil, err
	}
	service := dep.Bootstrap.ResourceOwner
	pol, digest, err := policy.BuildDefaultBundle(dep.DeploymentID, service, policy.DefaultPolicyVersion, dep.Bootstrap.Root, nil)
	if err != nil {
		stop()
		return nil, nil, nil, err
	}
	bundle, err := policy.VerifyAndLoadBundle(setup, pol, dep.DeploymentID, service, dep.Bootstrap.Root, digest)
	if err != nil {
		stop()
		return nil, nil, nil, err
	}
	gwSvc, err := domgw.NewService(domgw.Config{
		Store:                   dao.NewGatewayRepository(db, dep.DeploymentID),
		ReceiptStore:            dao.NewGatewayReceipts(db),
		State:                   src,
		DIDs:                    resolver,
		Policy:                  bundle,
		DeploymentID:            dep.DeploymentID,
		ServiceDID:              service,
		CertChecker:             domreg.NewDeliveryService(dao.NewRegistryStore(db), dep.DeploymentID),
		Audience:                defaultAudience,
		SupplierID:              defaultSupplierID,
		AuditorDIDs:             []string{defaultAuditorDID},
		VerifierID:              defaultAuditorDID,
		RecordWorkbenchEvidence: true,
	})
	if err != nil {
		stop()
		return nil, nil, nil, err
	}
	gwServer, err := apigw.NewServer(gwSvc)
	if err != nil {
		stop()
		return nil, nil, nil, err
	}
	return gwSvc, gwServer, stop, nil
}

func newWorkbenchWallet(
	dep *fabric.Deployment,
	cfg prepare.Config,
	db *pgxpool.Pool,
	clientC *http.Client,
	grants *domreg.GrantOperations,
	actors map[string]domreg.GrantActor,
	recipients map[string]procurement.GrantRecipient,
) (*wallet.WalletContext, error) {
	w, err := wallet.NewWalletContext(wallet.WalletConfig{
		DeploymentID: dep.DeploymentID,

		Audience:    defaultAudience,
		SupplierID:  defaultSupplierID,
		SupplierDID: dep.Bootstrap.ResourceOwner,
		Currency:    defaultCurrency,

		ActionRepo: dao.NewActionRepository(db, dep.DeploymentID, nil),
		Gateway: gatewayclient.New(gatewayclient.Config{
			BaseURL: cfg.Peers["C"].URL, HTTPClient: clientC,
			RecoveryClient: clientC, AuditClient: clientC,
		}),
		AuditorDID:      defaultAuditorDID,
		RecoveryDID:     defaultRecoveryDID,
		AnchorChildFunc: grants.AnchorChild,
		ResolveGrantRecipient: func(ctx context.Context, did string) (wallet.GrantRecipient, error) {
			for _, name := range []string{"A1", "B1"} {
				if cfg.Actors[name].DID == did {
					return grants.ResolveRecipient(ctx, recipients[name])
				}
			}
			return wallet.GrantRecipient{}, registry.NewError(registry.ErrCodeBindingMismatch, "recipient outside workbench delegation path")
		},
	})
	if err != nil {
		return nil, err
	}
	for _, actor := range actors {
		if err := w.RegisterActor(actor.Signer); err != nil {
			return nil, err
		}
	}
	return w, nil
}
