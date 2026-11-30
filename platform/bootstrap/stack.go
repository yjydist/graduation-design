package bootstrap

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/policy"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger"
	"grad/platform/core/ledger/central"
	"grad/platform/core/ledger/fabric"
	"grad/platform/internal/mtls"
	"grad/platform/seed"
	apigw "grad/platform/service/api/gateway"
	"grad/platform/service/api/interdomain"
	apireg "grad/platform/service/api/registry"
	svcmcp "grad/platform/service/mcp"
	"grad/protocol"
)

const (
	defaultAudience     = "https://c.local"
	defaultSupplierID   = "urn:grad:supplier:C"
	defaultCurrency     = "CNY"
	defaultGatewayURL   = "http://127.0.0.1:8103"
	defaultAuditorDID   = domgw.DefaultAuditorDID
	defaultRecoveryDID  = "did:web:b.local:services:recovery"
	defaultAuditSvcDID  = "did:web:c.local:services:audit"
	receiptEndpointPath = "https://c.local" + interdomain.PathOrderOutcomeReceipts
)

// localMTLSClient creates an in-process HTTP client authenticated with a host-bound
// mTLS identity (DID, role, MSPID).
func localMTLSClient(handler http.Handler, did, role, mspID string) *http.Client {
	return mtls.NewLocalClient(handler, mtls.Identity{
		DID:   did,
		Role:  role,
		MSPID: mspID,
	})
}

// RunMCP loads instance materials, composes a wallet, and serves JSON-RPC over in/out.
// If both streams are nil, it uses the SDK's stdio transport.
func (l *Ledger) RunMCP(
	ctx context.Context,
	offline bool,
	gatewayURL string,
	in io.Reader,
	out io.Writer,
) error {
	inst := l.instance
	dep, err := inst.LoadDeployment()
	if err != nil {
		return err
	}
	if strings.TrimSpace(gatewayURL) == "" {
		gatewayURL = os.Getenv("GATEWAY_URL")
	}
	if strings.TrimSpace(gatewayURL) == "" {
		gatewayURL = defaultGatewayURL
	}
	var db *pgxpool.Pool
	if !offline {
		db, err = inst.Database(ctx)
		if err != nil {
			return err
		}
		defer db.Close()
	}
	w, err := BuildWallet(ctx, inst, dep, nil, db, nil, WithGatewayURL(gatewayURL))
	if err != nil {
		return err
	}
	srv, err := svcmcp.NewMCPServer(w)
	if err != nil {
		return err
	}
	return svcmcp.RunMCPServer(ctx, srv, in, out)
}

// Stack holds a fully wired procurement runtime combining state source, DID resolver,
// OPA policy bundle, delivery service, optional management service + HTTP API, supplier gateway,
// and isolated wallet context.
type Stack struct {
	Instance      *fabric.Instance
	Deployment    *fabric.Deployment
	Fixtures      *seed.Fixtures
	DB            *pgxpool.Pool
	State         ledger.StateSource
	FabricSP      *fabric.StateProvider
	Central       *central.Source
	DIDServer     *RegistryDIDServer
	DIDs          *RegistryDIDResolver
	Policy        *policy.VerifiedBundle
	Delivery      *domreg.DeliveryService
	Management    *domreg.Service
	ManagementAPI *apireg.Server
	Gateway       *apigw.Server
	Wallet        *wallet.WalletContext

	closeFns []func()
}

// Close releases background goroutines, streams, and local DID servers owned by the Stack.
func (s *Stack) Close() {
	if s == nil {
		return
	}
	for i := len(s.closeFns) - 1; i >= 0; i-- {
		if s.closeFns[i] != nil {
			s.closeFns[i]()
		}
	}
	s.closeFns = nil
}

type stackOptions struct {
	probeRole     string
	probeGrant    string
	probeInterval time.Duration
	probeLifetime time.Duration
	observe       func(event string, at time.Time, details any)
	policyBundle  *policy.VerifiedBundle
	sigCache      *protocol.SignatureCache
	nowFn         func() time.Time
	auditorDIDs   []string
}

// StackOption customizes StartFabricGatewayStack and StartCentralGatewayStack.
type StackOption func(*stackOptions)

// WithProbeRole selects the dedicated Fabric probe role ("probe1" or "probe2").
func WithProbeRole(role string) StackOption {
	return func(o *stackOptions) { o.probeRole = role }
}

// WithProbeCadence sets the Fabric liveness probe interval and original probe lifetime.
func WithProbeCadence(interval, lifetime time.Duration) StackOption {
	return func(o *stackOptions) {
		o.probeInterval = interval
		o.probeLifetime = lifetime
	}
}

// WithProbeGrant overrides the grant ID awaited when starting the online Fabric state view.
func WithProbeGrant(grantID string) StackOption {
	return func(o *stackOptions) { o.probeGrant = grantID }
}

// WithStateObserver installs an observer callback for Fabric block_applied, adopt, and probe events.
func WithStateObserver(fn func(event string, at time.Time, details any)) StackOption {
	return func(o *stackOptions) { o.observe = fn }
}

// WithPolicyBundle overrides the default compiled procurement OPA policy bundle.
func WithPolicyBundle(b *policy.VerifiedBundle) StackOption {
	return func(o *stackOptions) { o.policyBundle = b }
}

// WithSignatureCache installs a B1 static JWS signature verification cache on the gateway.
func WithSignatureCache(c *protocol.SignatureCache) StackOption {
	return func(o *stackOptions) { o.sigCache = c }
}

// WithStackNow overrides the wall-clock source shared by gateway and wallet.
func WithStackNow(fn func() time.Time) StackOption {
	return func(o *stackOptions) { o.nowFn = fn }
}

// WithAuditorDIDs overrides the authorized C auditor DID allowlist on the gateway.
func WithAuditorDIDs(dids ...string) StackOption {
	return func(o *stackOptions) { o.auditorDIDs = append([]string(nil), dids...) }
}

// StartFabricGatewayStack assembles a live Fabric-backed Stack (core/ledger + core/domain/policy +
// core/domain/registry + core/domain/gateway + service/api/{gateway,registry} + core/domain/wallet).
func StartFabricGatewayStack(
	ctx context.Context,
	inst *fabric.Instance,
	db *pgxpool.Pool,
	d *fabric.Deployment,
	f *seed.Fixtures,
	opts ...StackOption,
) (*Stack, error) {
	if inst == nil || db == nil || d == nil {
		return nil, fmt.Errorf("instance, database pool, and deployment are required")
	}
	var cfg stackOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if f == nil {
		var err error
		f, err = seed.LoadFixtures(inst)
		if err != nil {
			return nil, err
		}
	}
	if err := PrepareGatewayDatabase(ctx, db, d.DeploymentID, defaultSupplierID); err != nil {
		return nil, err
	}
	probeRole := cfg.probeRole
	if probeRole == "" {
		probeRole = "probe1"
	}
	probeGrant := cfg.probeGrant
	if probeGrant == "" {
		probeGrant = f.RPG2.ID
		if probeGrant == "" {
			probeGrant = f.G1.ID
		}
	}
	sp, stopSP, err := inst.StartObservedStateProvider(ctx, db, d, probeRole, probeGrant, cfg.probeInterval, cfg.probeLifetime, cfg.observe)
	if err != nil {
		return nil, err
	}
	mgmtSvc, err := newFabricManagement(db, inst, d, inst.Roles())
	if err != nil {
		stopSP()
		return nil, err
	}
	st, err := assembleGatewayStack(ctx, inst, db, d, f, sp, sp, nil, mgmtSvc, cfg, stopSP)
	if err != nil {
		stopSP()
		return nil, err
	}
	return st, nil
}

// StartCentralGatewayStack assembles a PostgreSQL centralized-registry Stack
// (core/ledger/central + core/domain/policy + core/domain/registry + core/domain/gateway +
// service/api/gateway + core/domain/wallet).
func StartCentralGatewayStack(
	ctx context.Context,
	inst *fabric.Instance,
	db *pgxpool.Pool,
	d *fabric.Deployment,
	f *seed.Fixtures,
	opts ...StackOption,
) (*Stack, error) {
	if inst == nil || db == nil || d == nil {
		return nil, fmt.Errorf("instance, database pool, and deployment are required")
	}
	var cfg stackOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if f == nil {
		var err error
		f, err = seed.LoadFixtures(inst)
		if err != nil {
			return nil, err
		}
	}
	if err := PrepareGatewayDatabase(ctx, db, d.DeploymentID, defaultSupplierID); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if cfg.nowFn != nil {
		now = cfg.nowFn().UTC()
	}
	snap := seed.BuildFixtureSnapshot(d, f, now)
	src, err := central.Initialize(ctx, db, snap)
	if err != nil {
		return nil, err
	}
	return assembleGatewayStack(ctx, inst, db, d, f, src, nil, src, nil, cfg, nil)
}

func assembleGatewayStack(
	ctx context.Context,
	inst *fabric.Instance,
	db *pgxpool.Pool,
	d *fabric.Deployment,
	f *seed.Fixtures,
	src ledger.StateSource,
	fabricSP *fabric.StateProvider,
	centralSrc *central.Source,
	mgmtSvc *domreg.Service,
	cfg stackOptions,
	stopState func(),
) (*Stack, error) {
	pol := cfg.policyBundle
	serviceDID := f.Identities["C"].ID
	if pol == nil {
		files, digest, err := policy.BuildDefaultBundle(d.DeploymentID, serviceDID, policy.DefaultPolicyVersion, d.Bootstrap.Root, nil)
		if err != nil {
			return nil, err
		}
		pol, err = policy.VerifyAndLoadBundle(ctx, files, d.DeploymentID, serviceDID, d.Bootstrap.Root, digest)
		if err != nil {
			return nil, err
		}
	} else if err := pol.ValidateBinding(d.DeploymentID, serviceDID, d.Bootstrap.Root); err != nil {
		return nil, err
	}

	didSrv, resolver, err := StartRegistryDIDResolver(inst, d)
	if err != nil {
		return nil, err
	}
	cleanup := []func(){func() { _ = didSrv.Close() }}
	if stopState != nil {
		cleanup = append([]func(){stopState}, cleanup...)
	}

	auditors := cfg.auditorDIDs
	if len(auditors) == 0 {
		auditors = []string{defaultAuditorDID}
	}
	ds := domreg.NewDeliveryService(dao.NewRegistryStore(db), d.DeploymentID)
	gwSvc, err := domgw.NewService(domgw.Config{
		Store:          dao.NewGatewayRepository(db, d.DeploymentID),
		ReceiptStore:   dao.NewGatewayReceipts(db),
		State:          src,
		CertChecker:    ds,
		DIDs:           resolver,
		Policy:         pol,
		SignatureCache: cfg.sigCache,
		AuditorDIDs:    auditors,
		VerifierID:     auditors[0],
		DeploymentID:   d.DeploymentID,
		ServiceDID:     serviceDID,
		Audience:       defaultAudience,
		SupplierID:     defaultSupplierID,
		NowFn:          cfg.nowFn,
	})
	if err != nil {
		_ = didSrv.Close()
		return nil, err
	}
	gw, err := apigw.NewServer(gwSvc)
	if err != nil {
		_ = didSrv.Close()
		return nil, err
	}

	var mgmtAPI *apireg.Server
	if mgmtSvc != nil {
		mgmtAPI, err = apireg.NewServer(mgmtSvc)
		if err != nil {
			_ = didSrv.Close()
			return nil, err
		}
	}

	walletCtx, err := BuildWallet(ctx, inst, d, f, db, gw.Handler(), WithNow(cfg.nowFn))
	if err != nil {
		_ = didSrv.Close()
		return nil, err
	}

	if mgmtSvc != nil {
		workerCtx, cancel := context.WithCancel(ctx)
		var worker sync.WaitGroup
		worker.Go(func() {
			if err := mgmtSvc.RunRecovery(workerCtx); err != nil && workerCtx.Err() == nil {
				slog.ErrorContext(workerCtx, "management recovery stopped", "error", err)
			}
		})
		cleanup = append(cleanup, func() {
			cancel()
			worker.Wait()
		})
	}

	return &Stack{
		Instance:      inst,
		Deployment:    d,
		Fixtures:      f,
		DB:            db,
		State:         src,
		FabricSP:      fabricSP,
		Central:       centralSrc,
		DIDServer:     didSrv,
		DIDs:          resolver,
		Policy:        pol,
		Delivery:      ds,
		Management:    mgmtSvc,
		ManagementAPI: mgmtAPI,
		Gateway:       gw,
		Wallet:        walletCtx,
		closeFns:      cleanup,
	}, nil
}
