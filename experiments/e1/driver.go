package e1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"grad/experiments/harness"
	"grad/platform/agent/llm"
	platformrt "grad/platform/bootstrap"
	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/policy"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger"
	"grad/platform/core/ledger/fabric"
	platformseed "grad/platform/seed"
	apigw "grad/platform/service/api/gateway"
	"grad/protocol"
	"grad/protocol/registry"
)

var e1ManifestInputFiles = []string{
	"go.work",
	"platform/go.mod",
	"experiments/go.mod",
	"infra/fabric/compose.yaml",
}

// Config identifies the pinned executable and isolated experimental inputs.
type Config struct {
	Revision      string
	OutputDir     string
	LedgerctlPath string
	InstanceDir   string
}

func (cfg Config) Validate() error {
	if strings.TrimSpace(cfg.OutputDir) == "" || strings.TrimSpace(cfg.LedgerctlPath) == "" ||
		strings.TrimSpace(cfg.Revision) == "" || strings.TrimSpace(cfg.InstanceDir) == "" {
		return fmt.Errorf("revision, out, ledgerctl and dir are required")
	}
	return nil
}

type e1Trial struct {
	config           Config
	runID            string
	instance         *fabric.Instance
	fabricDeployment *fabric.Deployment
	modelConfig      llm.RunnerConfig
	configuredURL    string
	deployment       deployment
	database         *dao.Database
	fixtures         platformseed.Fixtures
	seedReport       seedReport
	stateProvider    *fabric.StateProvider
	state            ledger.StateSource
	didServer        *platformrt.RegistryDIDServer
	resolver         *platformrt.RegistryDIDResolver
	gatewayServer    *apigw.Server
	gatewayService   *domgw.Service
	policyBundle     *policy.VerifiedBundle
	modes            []*e1Mode
	requestMu        sync.Mutex
	requests         []e1HTTPRecord
	traces           []e1Trace
	caseName         string
	eventMu          sync.Mutex
	eventFile        *os.File
	eventErr         error
}

type e1Mode struct {
	tag                    string
	task                   registry.Task
	rootGrant, parentGrant registry.Grant
	leafID                 string
	wallet                 *wallet.WalletContext
	artifacts              ModeArtifacts
}

// ModeArtifacts carries authorization and evidence forward from completed
// cases. Full signed packages and challenge nonces stay in memory.
type ModeArtifacts struct {
	Delegated       bool
	Quote800        string
	EvidencePackage *protocol.AccessEvidencePackage
	Challenge       protocol.ChallengeContext
}

// Run executes E1 against an isolated Fabric instance and writes driver evidence.
func Run(ctx context.Context, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	trial := &e1Trial{config: cfg, modelConfig: llm.LoadRunnerConfigFromEnv(), traces: []e1Trace{}}
	if err := trial.run(ctx); err != nil {
		return llm.SanitizeError(err, trial.modelConfig.APIKey)
	}
	return nil
}

func (e *e1Trial) run(ctx context.Context) (err error) {
	e.runID = filepath.Base(e.config.OutputDir)
	r := DriverSummary{RunID: e.runID, Status: "FAIL", Stage: "preparation", Started: time.Now().UTC(), Cases: []CaseResult{}}
	defer func() {
		r.Finished = time.Now().UTC()
		if err != nil {
			r.Error = e.redact(err.Error())
		} else {
			r.Status = "PASS"
		}
		err = errors.Join(err, writePublicJSON(filepath.Join(e.config.OutputDir, DriverSummaryFile), r))
	}()
	e.configuredURL = e.modelConfig.BaseURL
	base, err := url.Parse(e.modelConfig.BaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" || e.modelConfig.APIKey == "" || e.modelConfig.Model == "" {
		return fmt.Errorf("invalid LLM endpoint, model or API key configuration")
	}
	if e.modelConfig.Provider == llm.ProviderOpenAI && (base.Path == "" || base.Path == "/") {
		base.Path = "/v1"
		e.modelConfig.BaseURL = base.String()
	}
	e.modelConfig.MaxSteps = max(e.modelConfig.MaxSteps, 10)
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	e.eventFile, err = os.Create(filepath.Join(e.config.OutputDir, "events.jsonl"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, e.eventErr, e.eventFile.Close()) }()
	defer func() { err = errors.Join(err, e.finish()) }()
	if err := e.setup(ctx); err != nil {
		return err
	}
	r.DeploymentID = e.deployment.DeploymentID
	r.Stage = "cases"
	for _, item := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"F01", e.bootstrap}, {"F02", e.link}, {"F03", e.credentials}, {"F04", e.trust},
		{"F05", func(ctx context.Context) error {
			return e.forModes(ctx, func(ctx context.Context, mode *e1Mode) error {
				delegatedWallet, err := e.delegate(ctx, mode)
				if err == nil {
					mode.wallet, mode.artifacts.Delegated = delegatedWallet, true
				}
				return err
			})
		}},
		{"F06", func(ctx context.Context) error {
			return e.forModes(ctx, func(ctx context.Context, mode *e1Mode) error {
				artifacts, err := e.acceptOrder(ctx, mode)
				if err == nil {
					mode.artifacts = artifacts
				}
				return err
			})
		}},
		{"F07", func(ctx context.Context) error { return e.forModes(ctx, e.overLimit) }},
		{"F08", func(ctx context.Context) error { return e.forModes(ctx, e.retryOrder) }},
		{"F09", e.decisions}, {"F10", e.buyerRoot},
		{"F11", func(ctx context.Context) error { return e.forModes(ctx, e.supplierPolicy) }},
		{"F12", e.didBinding},
		{"F13", func(ctx context.Context) error { return e.forModes(ctx, e.modeBinding) }},
		{"F14", e.offlineRoot}, {"F15", e.renewAuthority}, {"F16", e.evidenceBindings},
	} {
		e.caseName = item.name
		entry := CaseResult{Name: item.name, Category: CasePass}
		if ctx.Err() != nil {
			entry.Category = CaseNotExecuted
			entry.MissingReason = fmt.Sprintf("aborted before %s: %v", item.name, ctx.Err())
			err = errors.Join(err, ctx.Err())
		} else {
			e.event("case_start", item.name)
			caseErr := item.run(ctx)
			if caseErr != nil {
				entry.Category = CaseFail
				entry.Error = e.redact(caseErr.Error())
				var blocked *caseDependency
				if errors.As(caseErr, &blocked) {
					entry.Category = CaseUpstreamBlocked
					entry.BlockedByCase = blocked.Case
					entry.MissingReason = blocked.Error()
				}
				err = errors.Join(err, fmt.Errorf("%s: %s", item.name, entry.Error))
			}
		}
		r.Cases = append(r.Cases, entry)
		e.event("case_result", entry)
	}
	return err
}

func (e *e1Trial) setup(ctx context.Context) error {
	if err := e.command(ctx, &e.deployment, "deploy"); err != nil {
		return err
	}
	inst, err := platformseed.OpenInstance(e.config.InstanceDir)
	if err != nil {
		return err
	}
	e.instance = inst
	dep, err := inst.LoadDeployment()
	if err != nil {
		return err
	}
	e.fabricDeployment = dep
	if err := e.saveManifest(); err != nil {
		return err
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return err
	}
	e.database = db
	if err := e.prepareRegistry(ctx); err != nil {
		return err
	}

	provider := fabric.NewStateProviderFromBootstrap(db, e.deployment.DeploymentID, e.deployment.Bootstrap, nil)
	e.stateProvider = provider
	e.state = &liveState{StateSource: provider, trial: e}
	if _, err := e.refresh(ctx, e.fixtures.RPG2.ID); err != nil {
		return err
	}
	e.didServer, e.resolver, err = platformrt.StartRegistryDIDResolver(inst, dep)
	if err != nil {
		return err
	}
	if err := platformrt.PrepareGatewayDatabase(ctx, db, e.deployment.DeploymentID, domgw.DefaultSupplierID); err != nil {
		return err
	}
	c := e.fixtures.Identities["C"].ID
	files, digest, err := policy.BuildDefaultBundle(e.deployment.DeploymentID, c, policy.DefaultPolicyVersion, e.deployment.Bootstrap.Root, nil)
	if err != nil {
		return err
	}
	e.policyBundle, err = policy.VerifyAndLoadBundle(ctx, files, e.deployment.DeploymentID, c, e.deployment.Bootstrap.Root, digest)
	if err != nil {
		return err
	}
	e.gatewayService, err = e.newGateway(e.resolver, e.policyBundle, time.Now)
	if err != nil {
		return err
	}
	e.gatewayServer, err = apigw.NewServer(e.gatewayService)
	if err != nil {
		return err
	}
	e.modes = []*e1Mode{
		{tag: "rp", task: e.fixtures.RPTask, rootGrant: e.fixtures.RPG0, parentGrant: e.fixtures.RPG1},
		{tag: "bm", task: e.fixtures.BMTask, rootGrant: e.fixtures.BMG0, parentGrant: e.fixtures.BMG1},
	}
	for _, mode := range e.modes {
		mode.leafID = registry.Digest([]byte(e.runID + "/E1/" + mode.tag + "/G2"))
	}
	return e.saveManifest()
}

func (e *e1Trial) modelMetadata() ModelMetadata {
	var models []string
	for _, trace := range e.traces {
		if trace.Result != nil {
			models = append(models, trace.Result.ResponseModels...)
		}
	}
	slices.Sort(models)
	return ModelMetadata{
		Provider: e.modelConfig.Provider, RequestedModel: e.modelConfig.Model, ResponseModels: slices.Compact(models),
		ConfiguredBaseURL: e.configuredURL, BaseURL: e.modelConfig.BaseURL, MaxSteps: e.modelConfig.MaxSteps,
	}
}

func (e *e1Trial) saveManifest() error {
	driverPath, err := os.Executable()
	if err != nil {
		return err
	}
	binaries := map[string]string{}
	for name, path := range map[string]string{"ledgerctl": e.config.LedgerctlPath, "driver": driverPath} {
		value, err := harness.SHA256File(path)
		if err != nil {
			return err
		}
		binaries[name] = value
	}
	repoRoot, err := harness.RepoRoot()
	if err != nil {
		return err
	}
	inputs := map[string]string{}
	for _, name := range e1ManifestInputFiles {
		hash, err := harness.SHA256File(filepath.Join(repoRoot, filepath.FromSlash(name)))
		if err != nil {
			return err
		}
		inputs[name] = hash
	}
	manifest := DriverMetadata{
		Deployment: e.deployment.Raw, DeploymentID: e.deployment.DeploymentID, BinarySHA256: binaries,
		FileSHA256: inputs, Host: runtime.GOOS + "/" + runtime.GOARCH, Go: runtime.Version(),
		Model: e.modelMetadata(),
	}
	if e.policyBundle != nil {
		manifest.PolicyDigest = e.policyBundle.Digest()
		fixtureSum, err := harness.SHA256File(e.instance.RegistryPath("fixtures.json"))
		if err != nil {
			return err
		}
		manifest.FixtureDigest = fixtureSum
	}
	return writePublicJSON(filepath.Join(e.config.OutputDir, DriverMetadataFile), manifest)
}

func (e *e1Trial) event(name string, value any) {
	e.eventMu.Lock()
	defer e.eventMu.Unlock()
	if e.eventErr == nil {
		e.eventErr = json.NewEncoder(e.eventFile).Encode(map[string]any{"at": time.Now().UTC(), "event": name, "details": value})
	}
}

func (e *e1Trial) save(name string, value any) error {
	return writePublicJSON(filepath.Join(e.config.OutputDir, name+".json"), value)
}

func (e *e1Trial) redact(value string) string {
	return harness.RedactSecrets(value, e.modelConfig.APIKey)
}

func (e *e1Trial) forModes(ctx context.Context, run func(context.Context, *e1Mode) error) error {
	var failed, blocked error
	for _, mode := range e.modes {
		err := run(ctx, mode)
		e.event("mode_result", map[string]any{"case": e.caseName, "mode": mode.task.Mode, "passed": err == nil})
		if err == nil {
			continue
		}
		var upstream *caseDependency
		if errors.As(err, &upstream) {
			blocked = errors.Join(blocked, fmt.Errorf("%s: %w", mode.tag, err))
		} else {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", mode.tag, err))
		}
	}
	if failed != nil {
		if blocked != nil {
			return fmt.Errorf("%w (blocked mode: %s)", failed, blocked)
		}
		return failed
	}
	return blocked
}

func (e *e1Trial) newGateway(resolver protocol.DIDResolver, bundle *policy.VerifiedBundle, now func() time.Time) (*domgw.Service, error) {
	return domgw.NewService(domgw.Config{
		Store:        dao.NewGatewayRepository(e.database, e.deployment.DeploymentID),
		ReceiptStore: dao.NewGatewayReceipts(e.database),
		State:        e.state,
		CertChecker:  domreg.NewDeliveryService(dao.NewRegistryStore(e.database), e.deployment.DeploymentID),
		DIDs:         resolver,
		Policy:       bundle,
		DeploymentID: e.deployment.DeploymentID,
		ServiceDID:   e.fixtures.Identities["C"].ID,
		Audience:     domgw.DefaultAudience,
		SupplierID:   domgw.DefaultSupplierID,
		NowFn:        now,
	})
}

func (e *e1Trial) gatewayFor(resolver protocol.DIDResolver, bundle *policy.VerifiedBundle, now func() time.Time) (http.Handler, error) {
	service, err := e.newGateway(resolver, bundle, now)
	if err != nil {
		return nil, err
	}
	server, err := apigw.NewServer(service)
	if err != nil {
		return nil, err
	}
	return server.Handler(), nil
}
