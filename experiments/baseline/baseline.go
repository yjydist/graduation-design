package baseline

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"grad/experiments/harness"
	"grad/framework/gateway"
	"grad/framework/policy"
	"grad/framework/storage/postgres"

	"grad/framework/ledger"
	"grad/framework/storage/central"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/transport/gatewayhttp"
	"grad/framework/transport/httpx"
	"grad/framework/transport/mtls"
	"grad/framework/wallet"
	"grad/procurement/domain"
	"grad/procurement/seed"
	appdb "grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	// DefaultSeed is the default paired fixture seed for the three-group baseline.
	DefaultSeed = 1109
	// DefaultRequestTimeout is the default timeout per deterministic wallet action.
	DefaultRequestTimeout = 15 * time.Second
	// DefaultTimeout is the default total preparation and execution timeout.
	DefaultTimeout = 10 * time.Minute
)

var c0DatabaseRe = regexp.MustCompile(`^baseline_[a-z0-9_]{1,48}$`)

// Options configures a three-group (C0/B0/B1) paired procurement baseline run.
type Options struct {
	Dir            string
	C0Database     string
	OutDir         string
	Seed           int
	RequestTimeout time.Duration
	Timeout        time.Duration
}

// RunResult returns the evidence directory and final summary for a baseline run.
type RunResult struct {
	EvidenceDirectory string  `json:"evidence_directory"`
	Summary           Summary `json:"summary"`
}

type baselineRun struct {
	options                         Options
	repoRoot                        string
	inputs                          *Inputs
	evidence                        *Evidence
	runID                           string
	stage                           string
	instance                        *fabric.Instance
	dir                             string
	deployment                      *fabric.Deployment
	fixtures                        *seed.Fixtures
	paths                           map[string]pathMaterial
	fabricDatabase, centralDatabase *postgres.Database
	centralState                    *central.Source
	resolver                        protocol.DIDResolver
	readFabricRegistry              func(context.Context, []string) (*ledger.RegistryReadback, error)
}

var exportScan = harness.ScanProfile{PublicFiles: []string{
	"manifest.json", "summary.json", "requests.csv", "order_checks.csv", "registry_writes.csv",
}}

func resolveRepoPath(repoRoot, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(repoRoot, p))
}

// Validate checks CLI-level baseline options before creating the output directory.
func (o Options) Validate() error {
	if strings.TrimSpace(o.Dir) == "" || strings.TrimSpace(o.C0Database) == "" || strings.TrimSpace(o.OutDir) == "" ||
		o.RequestTimeout <= 0 || o.Timeout <= 0 {
		return fmt.Errorf("explicit dir, c0-database, out and positive timeouts required")
	}
	if !c0DatabaseRe.MatchString(o.C0Database) {
		return fmt.Errorf("C0 database must be a new name matching baseline_[a-z0-9_]{1,48}")
	}
	return nil
}

// Run executes the C0/B0/B1 paired procurement baseline and exports manifest.json,
// requests.csv, order_checks.csv, and summary.json into opts.OutDir.
func Run(ctx context.Context, opts Options) (res *RunResult, err error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	in, err := Baseline(opts.Seed)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	runID, err := harness.NewRunID()
	if err != nil {
		return nil, err
	}
	repoRoot, err := harness.RepoRoot()
	if err != nil {
		return nil, err
	}
	outDir := resolveRepoPath(repoRoot, opts.OutDir)
	e, err := NewEvidence(outDir, runID, in)
	if err != nil {
		return nil, err
	}
	opts.OutDir = outDir
	r := &baselineRun{
		options:  opts,
		repoRoot: repoRoot,
		inputs:   in,
		evidence: e,
		runID:    runID,
		stage:    "preparation",
	}
	defer func() {
		res, err = r.finalize(err)
	}()
	defer func() {
		if r.centralDatabase != nil {
			r.centralDatabase.Close()
		}
		if r.fabricDatabase != nil {
			r.fabricDatabase.Close()
		}
	}()

	if err = e.Save(); err != nil {
		return nil, err
	}
	if err = r.prepare(ctx); err != nil {
		return nil, err
	}

	resolver, err := resolverFor(r.instance, r.deployment.Bootstrap.Root)
	if err != nil {
		return nil, err
	}
	r.resolver = resolver

	for _, name := range in.Fixture.Configurations {
		if err = r.configuration(ctx, name); err != nil {
			return nil, err
		}
	}
	r.stage = "comparison"
	return nil, nil
}

func (r *baselineRun) finalize(runErr error) (*RunResult, error) {
	evidence := r.evidence
	if runErr != nil {
		r.failure("run", r.stage, runErr)
		for index := range evidence.Requests {
			row := &evidence.Requests[index]
			if row.Disposition == "dropped" && row.FailureStage == someString("preparation") {
				row.FailureStage = someString(r.stage)
			}
		}
	}
	passed := r.compare()
	if !passed && runErr == nil {
		runErr = fmt.Errorf("baseline business or paired checks failed")
	}
	evidence.Summary.Passed = passed && runErr == nil
	saveErr := evidence.Save()

	secrets, secretErr := harness.CollectInstanceSecrets(r.dir)
	scan, scanErr := exportScan.ScanExports(evidence.Directory, secrets...)
	scanErr = errors.Join(secretErr, scanErr)
	if len(scan.Findings) > 0 {
		scanErr = errors.Join(scanErr, fmt.Errorf("sensitive data detected in baseline exports: %s", scan.Findings[0]))
	}
	evidence.Summary.SecretScan = &SecretScanSummary{
		Passed: scanErr == nil && saveErr == nil, Files: scan.Files, Findings: len(scan.Findings),
	}
	if saveErr != nil || scanErr != nil {
		evidence.Summary.Passed = false
		r.failure("run", "secret-scan", errors.Join(saveErr, scanErr))
	}
	summaryErr := harness.WriteJSON(filepath.Join(evidence.Directory, "summary.json"), evidence.Summary)
	return &RunResult{EvidenceDirectory: evidence.Directory, Summary: evidence.Summary},
		errors.Join(runErr, saveErr, scanErr, summaryErr)
}

func (r *baselineRun) prepare(ctx context.Context) error {
	e := r.evidence
	repoRoot, err := harness.RepoRoot()
	if err != nil {
		return err
	}
	r.repoRoot = repoRoot

	e.Manifest["go_version"] = goruntime.Version()
	e.Manifest["host"] = goruntime.GOOS + "/" + goruntime.GOARCH
	e.Manifest["clock"] = "UTC wall clock and per-process monotonic nanoseconds"
	e.Manifest["clock_resolution_ns"] = harness.MeasureClockResolutionNs(2000)

	commit, dirty, err := harness.GitHeadRevision(repoRoot)
	if err != nil {
		return err
	}
	e.Manifest["source_commit"] = commit
	e.Manifest["workspace_dirty"] = dirty

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	binaryDigest, err := harness.SHA256File(exe)
	if err != nil {
		return err
	}
	e.Manifest["binary_sha256"] = binaryDigest

	locks := map[string]string{}
	for _, rel := range []string{
		"go.work",
		"go.work.sum",
		"protocol/go.mod",
		"protocol/go.sum",
		"chaincode/go.mod",
		"chaincode/go.sum",
		"framework/go.mod",
		"framework/go.sum",
		"apps/procurement/go.mod",
		"apps/procurement/go.sum",
		"agent/go.mod",
		"agent/go.sum",
		"experiments/go.mod",
		"experiments/go.sum",
		"mise.toml",
		"infra/fabric/compose.yaml",
		"infra/fabric/channel.sh",
		"infra/fabric/network.sh",
		"protocol/contexts/vc-v2.json",
		"experiments/baseline/baseline.json",
	} {
		digest, err := harness.SHA256File(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if rel == "apps/procurement/go.sum" && errors.Is(err, os.ErrNotExist) {
			// The workspace checksum file still pins all imports when this module has no standalone lock.
			continue
		}
		if err != nil {
			return err
		}
		locks[rel] = digest
	}
	// Pin the actual working source tree as well as HEAD.
	for _, tree := range []string{
		"protocol",
		"chaincode",
		"framework",
		"apps/procurement",
		"agent",
		"experiments/cmd",
		"experiments/harness",
		"experiments/baseline",
		"experiments/runner",
	} {
		absTree := filepath.Join(repoRoot, filepath.FromSlash(tree))
		if _, statErr := os.Stat(absTree); errors.Is(statErr, os.ErrNotExist) && tree == "experiments/cmd" {
			continue
		}
		if err := filepath.WalkDir(absTree, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if d.Name() == "runs" || d.Name() == "analysis" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".sql") || strings.HasSuffix(path, ".rego") {
				digest, err := harness.SHA256File(path)
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(repoRoot, path)
				if err != nil {
					return err
				}
				locks[filepath.ToSlash(rel)] = digest
			}
			return nil
		}); err != nil {
			return err
		}
	}
	e.Manifest["artifact_locks"] = locks
	snapshotPath := filepath.Join(e.Directory, "source.tar.gz")
	snapshotDigest, err := harness.BuildSourceSnapshot(repoRoot, snapshotPath, slices.Sorted(maps.Keys(locks)))
	if err != nil {
		return err
	}
	e.Manifest["source_snapshot"] = struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
	}{Path: filepath.Base(snapshotPath), SHA256: snapshotDigest}

	if err := r.claimInstance(); err != nil {
		return err
	}
	i := r.instance
	if _, err = os.Stat(filepath.Join(r.dir, "registry", "fixtures.json")); err == nil {
		return fmt.Errorf("baseline requires an instance with no existing seed fixtures")
	} else if !os.IsNotExist(err) {
		return err
	}

	d, err := seed.DeployInstance(ctx, i, false)
	if err != nil {
		return err
	}
	r.deployment = d
	e.Manifest["deployment_id"] = d.DeploymentID
	e.Manifest["channel_id"] = d.ChannelID
	e.Manifest["genesis_hash"] = d.GenesisHash
	e.Manifest["chaincode"] = map[string]any{
		"name":          d.RegistryName,
		"version":       fabric.RegistryVersion,
		"sequence":      fabric.RegistrySequence,
		"source_digest": d.SourceDigest,
		"build_digest":  d.BuildDigest,
	}
	e.Manifest["root"] = d.Bootstrap.Root

	db, err := i.Database(ctx)
	if err != nil {
		return err
	}
	r.fabricDatabase = db
	r.readFabricRegistry = func(call context.Context, keys []string) (*ledger.RegistryReadback, error) {
		return fabric.ReadAppliedRegistry(call, db, d, keys)
	}

	fixtures, err := seed.Seed(ctx, i, db, d)
	if err != nil {
		return err
	}
	r.fixtures = fixtures
	centralInput, err := prepareRegistration(ctx, i, d, fabric.NewJournal(i, db, d.DeploymentID), fixtures, r.inputs)
	if err != nil {
		return err
	}
	r.paths = centralInput.Paths
	if err := harness.WriteCSV(filepath.Join(e.Directory, "registry_writes.csv"), centralInput.Writes); err != nil {
		return err
	}

	e.Manifest["material_digest"] = centralInput.MaterialDigest
	e.Manifest["registry_input_digest"] = centralInput.InputDigest

	c0db, err := postgres.CreateDatabase(ctx, db, r.options.C0Database)
	if err != nil {
		return err
	}
	r.centralDatabase = c0db

	e.Manifest["topology"] = map[string]any{
		"fabric_instance":      r.dir,
		"fabric_database":      db.Config().ConnConfig.Database,
		"centralized_database": r.options.C0Database,
		"peer_domains":         []string{"A", "B", "C"},
		"orderers":             4,
	}

	if r.centralState, err = central.Initialize(ctx, c0db, centralInput.Snapshot); err != nil {
		return err
	}
	r.stage = "registry-readback"
	if err = i.ApplyCommittedRegistry(ctx, db, d); err != nil {
		return fmt.Errorf("apply Fabric registry: %w", err)
	}
	if err = r.checkRegistryReadback(ctx, centralInput.Snapshot); err != nil {
		return err
	}
	r.stage = "preparation"

	for _, database := range []*postgres.Database{db, c0db} {
		if err := appdb.ApplySchema(ctx, database); err != nil {
			return err
		}
		if err := appdb.NewActionStore(database, d.DeploymentID).SeedCatalog(ctx); err != nil {
			return err
		}
	}

	e.Manifest["configurations"] = []any{}
	return e.Save()
}

func (r *baselineRun) claimInstance() error {
	repoRoot := r.repoRoot
	if repoRoot == "" {
		var err error
		repoRoot, err = harness.RepoRoot()
		if err != nil {
			wd, wdErr := os.Getwd()
			if wdErr != nil {
				return err
			}
			repoRoot = wd
		}
	}
	dir, err := harness.ValidateIsolatedInstance(repoRoot, r.options.Dir, false)
	if err != nil {
		return err
	}
	inst, err := seed.OpenInstance(dir)
	if err != nil {
		return err
	}
	// Baseline claims an instance permanently (no release) so failed runs cannot reuse it.
	if _, err := harness.ClaimInstance(dir, "baseline-run", r.runID); err != nil {
		return fmt.Errorf("baseline instance is already claimed: %w", err)
	}
	r.instance = inst
	r.dir = dir
	return nil
}

func (r *baselineRun) configuration(ctx context.Context, name string) error {
	r.stage = "configuration-" + name
	profile, err := BaselineConfiguration(name)
	if err != nil {
		return err
	}
	// B0 and B1 reuse the Fabric view but start independent probe sessions.
	db := r.fabricDatabase
	var state ledger.StateSource
	if name == "C0" {
		db = r.centralDatabase
		state = r.centralState
	} else {
		role := "probe1"
		if name == "B1" {
			role = "probe2"
		}
		provider, stop, err := r.instance.StartStateProvider(ctx, db, r.deployment, role, "")
		if err != nil {
			return err
		}
		defer stop()
		state = provider
	}

	deploymentID := r.deployment.DeploymentID
	serviceDID := r.fixtures.Identities["C"].ID
	expiry := min(r.paths[registry.ModeResourcePreauth].Task.EXP, r.paths[registry.ModeDomainAuthority].Task.EXP)
	engine, err := r.inputs.Policy(ctx, deploymentID, serviceDID, r.deployment.Bootstrap.Root, expiry, expiry)
	if err != nil {
		return err
	}
	if old := r.evidence.Manifest["policy_digest"]; old != nil && old != engine.Digest() {
		return fmt.Errorf("policy digest differs across groups")
	}
	r.evidence.Manifest["policy_digest"] = engine.Digest()

	cache := profile.NewSignatureCache()
	gatewayStore, err := postgres.NewGatewayStore(db, deploymentID)
	if err != nil {
		return err
	}
	actions := appdb.NewActionStore(db, deploymentID)
	gw, err := gateway.New(gateway.Config{
		Store: gatewayStore, State: state, DIDs: r.resolver, Policy: engine, SignatureCache: cache,
		DeploymentID: deploymentID, ServiceDID: serviceDID, ServiceRole: r.inputs.Fixture.Identities["C"], Audience: baselineAudience,
		Actions: domain.Actions(actions),
	})
	if err != nil {
		return err
	}
	if err := gw.CheckReady(ctx); err != nil {
		return err
	}
	mux := http.NewServeMux()
	gatewayhttp.Mount(mux, gw, gatewayhttp.Options{ActionErrorStatus: actionErrorStatus})

	actor := r.fixtures.Identities["B1"]
	enrollment := mtls.Identity{DID: actor.ID, Role: r.inputs.Fixture.Identities["B1"], MSPID: actor.Management.MSPID}
	access := mtls.NewLocalClient(harness.GatewayObserver(httpx.JSONRoutes(mux)), enrollment)
	client, err := gatewayhttp.NewClient(baselineAudience, access, nil, nil)
	if err != nil {
		return err
	}
	intents, err := postgres.NewWalletIntentStore(db, deploymentID)
	if err != nil {
		return err
	}
	w, err := wallet.New(wallet.Config{DeploymentID: deploymentID, Audience: baselineAudience, Store: intents, Gateway: client})
	if err != nil {
		return err
	}
	key, err := provision.LoadECPrivateKeyPEM(r.instance.PrivatePath("app", "B1.key.pem"))
	if err != nil {
		return err
	}
	holder := r.paths[registry.ModeResourcePreauth].Bundle.HolderPresentation
	if err := w.RegisterSigner(wallet.Signer{
		DID: actor.ID, KeyID: actor.KeyID, KeyVersion: actor.KeyVersion, CredentialID: r.fixtures.Credentials["B1"].ID,
		PrivateKey: key, Presentation: holder,
	}); err != nil {
		return err
	}
	for _, path := range r.paths {
		if err := w.AddGrant(path.Bundle); err != nil {
			return err
		}
	}

	meta := map[string]any{
		"configuration": name, "state_source": profile.StateSource, "database": db.Config().ConnConfig.Database,
		"gateway_instance": r.runID + "-" + name, "signature_cache": profile.SignatureCache,
		"probe_interval_seconds": nil, "probe_lifetime_seconds": nil,
	}
	if name != "C0" {
		meta["probe_interval_seconds"] = int64(registry.ProbeInterval.Seconds())
		meta["probe_lifetime_seconds"] = int64(registry.ProbeLifetime.Seconds())
	}
	r.evidence.Manifest["configurations"] = append(r.evidence.Manifest["configurations"].([]any), meta)

	observation := caseObserver{gateway: gw, store: gatewayStore, actions: actions}
	for n, planned := range r.inputs.Cases {
		if planned.Configuration != name {
			continue
		}
		r.stage = "case-prepare"
		if err := r.runCase(ctx, w, observation, actor.ID, cache, planned, n); err != nil {
			return err
		}
		if err := r.evidence.Save(); err != nil {
			return err
		}
	}
	return nil
}

func (r *baselineRun) runCase(ctx context.Context, w *wallet.AgentWallet, observation caseObserver, actor string, cache *protocol.SignatureCache, planned Case, n int) error {
	path := r.paths[planned.Mode]
	task := path.Task
	scope, err := w.Bind(wallet.ScopeBinding{
		Actor: actor, GrantID: path.Leaf.ID, TaskID: task.ID, AuthorizationMode: planned.Mode,
		IdempotencyPrefix: r.runID + "-" + planned.Configuration + "-" + planned.CaseID,
	})
	if err != nil {
		return err
	}
	quoteRow, orderRow := &r.evidence.Requests[2*n], &r.evidence.Requests[2*n+1]
	check := &r.evidence.Orders[n]
	for _, row := range []*RequestRow{quoteRow, orderRow} {
		row.TaskID, row.Actor = someString(task.ID), someString(actor)
		row.IdempotencyKey = someString(scope.IdempotencyKey(row.Action))
	}
	check.TaskID, check.IdempotencyKey = orderRow.TaskID, orderRow.IdempotencyKey
	if time.Now().Unix() >= task.EXP {
		return fmt.Errorf("baseline materials expired")
	}
	if err := observation.actions.SetCatalogPrice(ctx, r.inputs.Fixture.Product, planned.AmountMinor); err != nil {
		return err
	}
	current, err := observation.store.Context(ctx, task.ID, false)
	if err != nil && !errors.Is(err, gateway.ErrNotFound) {
		return err
	}
	if _, err := observation.gateway.UpdateContext(ctx, task.ID, gateway.ContextUpdateRequest{
		ExpectedContextVersion: current.ContextVersion,
		SourceID:               r.fixtures.Identities["C"].ID, ObservedAt: time.Now().UTC().Unix(),
		RiskLevel: policy.RiskNormal, AccessDeadline: task.EXP,
	}); err != nil {
		return err
	}
	orders, err := observation.actions.Orders(ctx, task.ID)
	if err != nil {
		return err
	}
	before := int64(len(orders))
	check.OrderRowsBefore = someInt64(before)

	terms := domain.Terms{SupplierID: r.inputs.Fixture.Supplier, ProductID: r.inputs.Fixture.Product, Quantity: r.inputs.Fixture.Quantity, Currency: r.inputs.Fixture.Currency}
	request, err := protocol.MarshalJCS(terms)
	if err != nil {
		return err
	}
	var quote domain.Quote
	r.action(ctx, quoteRow, cache, func(call context.Context) error {
		reply, err := scope.InvokeAction(call, wallet.ActionInput{Resource: domain.QuotesURI, Action: domain.QuoteRead, Payload: request})
		if err != nil {
			return err
		}
		return protocol.DecodeStrictJSON(reply.Result, &quote)
	})
	quoteID := r.checkQuote(ctx, observation, quoteRow, orderRow, check)
	if quoteID == "" {
		return nil
	}
	orderRow.QuoteID = someString(quoteID)
	orderRow.AmountMinor = quote.TotalAmountMinor
	orderRequest, err := protocol.MarshalJCS(domain.OrderInput{Terms: terms, QuoteID: quoteID, AmountMinor: quote.TotalAmountMinor})
	if err != nil {
		return err
	}
	r.action(ctx, orderRow, cache, func(call context.Context) error {
		_, err := scope.InvokeAction(call, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: orderRequest})
		return err
	})
	r.checkDecision(ctx, observation, orderRow, "order-decision")
	r.checkOrder(ctx, observation, planned, orderRow, check, before, quoteID)
	return nil
}

func (r *baselineRun) action(ctx context.Context, row *RequestRow, cache *protocol.SignatureCache, run func(context.Context) error) {
	row.StartedAt = someTime(time.Now().UTC())
	row.Disposition = "error"
	row.FailureStage = someString("wallet")
	hits, misses := cache.Hits(), cache.Misses()
	call, cancel := context.WithTimeout(ctx, r.options.RequestTimeout)
	defer cancel()
	err := run(harness.WithGatewayObservation(call, row.observeGateway))
	row.FinishedAt = someTime(time.Now().UTC())
	row.SignatureCacheHits = someInt64(cache.Hits() - hits)
	row.SignatureCacheMisses = someInt64(cache.Misses() - misses)

	if row.Disposition == "timeout" || errors.Is(call.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		if row.Disposition != "timeout" {
			row.FailureStage = someString("wallet")
		}
		row.Disposition = "timeout"
		err = context.DeadlineExceeded
	}
	stage := ""
	if row.FailureStage.Valid {
		stage = row.FailureStage.Value
	}
	if err != nil && row.Disposition == "denied" && stage == "" {
		return
	}
	if err != nil {
		if stage == "" {
			stage = "wallet"
			row.FailureStage = someString(stage)
		}
		r.failureRow(row, stage, err)
	} else if stage == "challenge" || stage == "execute" {
		code := ""
		if row.Code.Valid {
			code = row.Code.Value
		}
		r.failureRow(row, stage, registry.NewError(code, "gateway request failed"))
	} else if row.observationError != nil && row.Disposition == "allowed" {
		row.FailureStage = someString("response-observation")
		r.failureRow(row, "response-observation", row.observationError)
	}
}

// observeGateway attaches public gateway facts to one planned wallet action.
func (row *RequestRow) observeGateway(exchange harness.GatewayExchange) {
	if exchange.ObservationError != nil {
		row.observationError = exchange.ObservationError
	}
	var stage string
	duration := someInt64(exchange.Finished.Sub(exchange.Started).Nanoseconds())
	switch exchange.Path {
	case harness.ChallengePath:
		stage = "challenge"
		row.ChallengeNs = duration
		if exchange.Status != http.StatusCreated {
			row.HTTPStatus = someInt64(int64(exchange.Status))
			row.Disposition = "error"
			row.FailureStage = someString(stage)
		}
	case harness.ExecutePath:
		stage = "execute"
		row.ExecuteNs = duration
		row.ExecuteRequestBytes = someInt64(int64(exchange.RequestBytes))
		row.HTTPStatus = someInt64(int64(exchange.Status))
		row.FailureStage = someString(stage)
		switch exchange.Status {
		case http.StatusOK:
			row.Disposition = "allowed"
			row.FailureStage = nullString{}
		case http.StatusForbidden:
			row.Disposition = "denied"
			if exchange.DecisionID != "" {
				row.FailureStage = nullString{}
			}
		default:
			row.Disposition = "error"
		}
		if exchange.RequestHash != "" {
			row.RequestHash = someString(exchange.RequestHash)
		}
		if exchange.AmountMinor != 0 {
			row.AmountMinor = exchange.AmountMinor
		}
		if exchange.DecisionID != "" {
			row.DecisionID = someString(exchange.DecisionID)
		}
		if exchange.QuoteID != "" {
			row.QuoteID = someString(exchange.QuoteID)
		}
		if exchange.OrderID != "" {
			row.OrderID = someString(exchange.OrderID)
			row.httpOrderAmountMinor = someInt64(exchange.OrderAmountMinor)
		}
		if exchange.OrderStatus != "" {
			row.httpOrderStatus = someString(exchange.OrderStatus)
		}
	default:
		return
	}
	if exchange.ChallengeID != "" {
		row.ChallengeID = someString(exchange.ChallengeID)
	}
	if exchange.RequestID != "" && (stage != "challenge" || exchange.Status != http.StatusCreated) {
		row.RequestID = someString(exchange.RequestID)
	}
	if exchange.Code != "" {
		row.Code = someString(exchange.Code)
	}
	if errors.Is(exchange.ContextError, context.DeadlineExceeded) {
		row.Disposition = "timeout"
		row.FailureStage = someString(stage)
	}
}

func (r *baselineRun) failure(scope, stage string, err error) {
	code := "operation failed"
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Code != "" {
		code = pe.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		code = "deadline exceeded"
	}
	r.evidence.Summary.Failures = append(r.evidence.Summary.Failures, FailureRecord{
		Scope:        scope,
		FailureStage: stage,
		Reason:       code,
	})
}

func (r *baselineRun) failureRow(row *RequestRow, stage string, err error) {
	r.failure(row.Configuration+"/"+row.CaseID+"/"+row.Action, stage, err)
	entry := &r.evidence.Summary.Failures[len(r.evidence.Summary.Failures)-1]
	entry.Configuration = row.Configuration
	entry.CaseID = row.CaseID
	entry.Action = row.Action
	entry.HTTPStatus = intPointer(row.HTTPStatus)
	entry.Code = row.Code.Pointer()
	entry.RequestID = row.RequestID.Pointer()
	entry.ChallengeID = row.ChallengeID.Pointer()
	entry.DecisionID = row.DecisionID.Pointer()
}

func (r *baselineRun) checkDecision(ctx context.Context, observer caseObserver, row *RequestRow, stage string) {
	if row.FailureStage.Valid && (row.FailureStage.Value == "challenge" || (row.FailureStage.Value == "execute" && !row.DecisionID.Valid)) {
		return
	}
	if err := r.decision(ctx, observer, row); err != nil {
		r.failureRow(row, stage, err)
		if !row.FailureStage.Valid {
			row.FailureStage = someString(stage)
		}
	}
}

func (r *baselineRun) checkQuote(ctx context.Context, observer caseObserver, quote, order *RequestRow, check *OrderCheckRow) string {
	r.checkDecision(ctx, observer, quote, "quote-check")
	if quote.Disposition == "allowed" && !quote.FailureStage.Valid && quote.QuoteID.Valid && quote.QuoteID.Value != "" {
		return quote.QuoteID.Value
	}
	order.FailureStage = someString("quote-dependency")
	check.FailureReason = someString("quote dependency failed")
	return ""
}

func (r *baselineRun) checkOrder(ctx context.Context, observer caseObserver, c Case, row *RequestRow, check *OrderCheckRow, before int64, quoteID string) {
	if row.FailureStage.Valid && row.FailureStage.Value == "challenge" {
		check.QuoteID = someString(quoteID)
		check.FailureReason = someString("order challenge failed")
		return
	}
	if err := r.orderCheck(ctx, observer, c, row, check, before, quoteID); err != nil {
		r.failureRow(row, "primary-check", err)
		check.FailureReason = someString("primary database query failed")
		check.Verdict = "FAIL"
	}
}
