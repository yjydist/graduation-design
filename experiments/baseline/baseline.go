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
	"grad/platform/bootstrap"
	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/policy"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger"
	"grad/platform/core/ledger/central"
	"grad/platform/core/ledger/fabric"
	platformseed "grad/platform/seed"
	apigw "grad/platform/service/api/gateway"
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
	fixtures                        *platformseed.Fixtures
	fabricDatabase, centralDatabase *dao.Database
	centralState                    *central.Source
	resolver                        protocol.DIDResolver
	readFabricRegistry              func(context.Context, []string) (*ledger.RegistryReadback, error)
}

var exportScan = harness.ScanProfile{PublicFiles: []string{
	"manifest.json", "summary.json", "requests.csv", "order_checks.csv",
}}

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
	e, err := NewEvidence(opts.OutDir, runID, in)
	if err != nil {
		return nil, err
	}
	r := &baselineRun{
		options:  opts,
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

	didServer, resolver, err := bootstrap.StartRegistryDIDResolver(r.instance, r.deployment)
	if err != nil {
		return nil, err
	}
	defer didServer.Close()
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

	commit, _, err := harness.GitHeadRevision(repoRoot)
	if err != nil {
		return err
	}
	e.Manifest["source_commit"] = commit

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
		"platform/go.mod",
		"platform/go.sum",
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
		if err != nil {
			return err
		}
		locks[rel] = digest
	}
	// Pin the actual working source tree as well as HEAD.
	for _, tree := range []string{
		"protocol",
		"chaincode",
		"platform",
		"experiments/cmd",
		"experiments/harness",
		"experiments/baseline",
		"experiments/e1",
		"experiments/e6",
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
			if strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".sql") {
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

	d, err := platformseed.DeployInstance(ctx, i, false)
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

	setup := baselineProcurement(d.DeploymentID, r.inputs)
	report, err := platformseed.SeedProcurement(ctx, i, db, d, setup)
	if err != nil {
		return err
	}
	r.fixtures = report.Fixtures
	centralInput, err := prepareRegistration(r.dir, d, report, setup)
	if err != nil {
		return err
	}
	e.Manifest["material_digest"] = centralInput.MaterialDigest
	e.Manifest["registry_input_digest"] = centralInput.InputDigest

	c0db, err := dao.CreateDatabase(ctx, db, r.options.C0Database)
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

	if err = bootstrap.PrepareGatewayDatabase(ctx, c0db, d.DeploymentID, r.inputs.Fixture.Supplier); err != nil {
		return err
	}
	if err = bootstrap.PrepareGatewayDatabase(ctx, db, d.DeploymentID, r.inputs.Fixture.Supplier); err != nil {
		return err
	}
	if err = platformseed.SyncSeedDeliveries(ctx, i, c0db, d, report); err != nil {
		return err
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
	inst, err := platformseed.OpenInstance(dir)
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
	db := r.fabricDatabase
	var src ledger.StateSource
	if name == "C0" {
		db = r.centralDatabase
		src = r.centralState
	} else {
		role := "probe1"
		if name == "B1" {
			role = "probe2"
		}
		provider, stop, err := r.instance.StartStateProvider(ctx, db, r.deployment, role, r.fixtures.BMG2.ID)
		if err != nil {
			return err
		}
		defer stop()
		src = provider
	}

	bundle, err := r.inputs.Policy(ctx, r.deployment.DeploymentID, r.fixtures.Identities["C"].ID, r.deployment.Bootstrap.Root, r.fixtures.RPTask.EXP, r.fixtures.BMTask.EXP)
	if err != nil {
		return err
	}
	if old := r.evidence.Manifest["policy_digest"]; old != nil && old != bundle.Digest() {
		return fmt.Errorf("policy digest differs across groups")
	}
	r.evidence.Manifest["policy_digest"] = bundle.Digest()

	cache := profile.NewSignatureCache()
	repository := dao.NewGatewayRepository(db, r.deployment.DeploymentID)
	gwSvc, err := domgw.NewService(domgw.Config{
		Store:          repository,
		ReceiptStore:   dao.NewGatewayReceipts(db),
		State:          src,
		CertChecker:    domreg.NewDeliveryService(dao.NewRegistryStore(db), r.deployment.DeploymentID),
		DIDs:           r.resolver,
		Policy:         bundle,
		SignatureCache: cache,
		DeploymentID:   r.deployment.DeploymentID,
		ServiceDID:     r.fixtures.Identities["C"].ID,
		Audience:       domgw.DefaultAudience,
		SupplierID:     r.inputs.Fixture.Supplier,
		VerifierID:     r.runID + "-" + name,
	})
	if err != nil {
		return err
	}
	srv, err := apigw.NewServer(gwSvc)
	if err != nil {
		return err
	}

	meta := map[string]any{
		"configuration":          name,
		"state_source":           profile.StateSource,
		"database":               db.Config().ConnConfig.Database,
		"gateway_instance":       r.runID + "-" + name,
		"signature_cache":        profile.SignatureCache,
		"probe_interval_seconds": nil,
		"probe_lifetime_seconds": nil,
	}
	if name != "C0" {
		meta["probe_interval_seconds"] = int64(registry.ProbeInterval.Seconds())
		meta["probe_lifetime_seconds"] = int64(registry.ProbeLifetime.Seconds())
	}
	r.evidence.Manifest["configurations"] = append(r.evidence.Manifest["configurations"].([]any), meta)

	// A fresh wallet keeps intents and quotes isolated while sharing the exact signed chain.
	observer := gwSvc.Observations()
	w, err := bootstrap.BuildWallet(ctx, r.instance, r.deployment, r.fixtures, db, harness.GatewayObserver(srv.Handler()))
	if err != nil {
		return err
	}

	for n, c := range r.inputs.Cases {
		if c.Configuration != name {
			continue
		}
		r.stage = "case-prepare"
		task, leaf := r.fixtures.RPTask, r.fixtures.RPG2
		if c.Mode == registry.BM {
			task, leaf = r.fixtures.BMTask, r.fixtures.BMG2
		}
		qrow := &r.evidence.Requests[2*n]
		orow := &r.evidence.Requests[2*n+1]
		check := &r.evidence.Orders[n]
		qkey := r.runID + "-" + name + "-" + c.CaseID + "-q"
		okey := r.runID + "-" + name + "-" + c.CaseID + "-o"

		qrow.TaskID = someString(task.ID)
		qrow.Actor = someString(r.fixtures.Identities["B1"].ID)
		qrow.IdempotencyKey = someString(qkey)

		orow.TaskID = someString(task.ID)
		orow.Actor = someString(r.fixtures.Identities["B1"].ID)
		orow.IdempotencyKey = someString(okey)
		orow.QuoteID = nullString{}

		check.TaskID = someString(task.ID)
		check.IdempotencyKey = someString(okey)

		if time.Now().Unix() >= min(task.EXP, r.fixtures.Certifications["B"].Certification.EXP) {
			return fmt.Errorf("baseline materials expired")
		}
		if err := domgw.SetCatalogPrice(ctx, repository, r.inputs.Fixture.Product, c.AmountMinor); err != nil {
			return err
		}
		prices, err := observer.ListCatalogPrices(ctx)
		if err != nil {
			return fmt.Errorf("read back catalog price: %w", err)
		}
		if !slices.ContainsFunc(prices, func(price domgw.CatalogPrice) bool {
			return price.ProductID == r.inputs.Fixture.Product && price.UnitPriceMinor == c.AmountMinor
		}) {
			return fmt.Errorf("catalog price readback did not match planned price %d", c.AmountMinor)
		}
		current, err := observer.GetTrustedContext(ctx, task.ID)
		if err != nil {
			return err
		}
		var contextVersion int64
		if current != nil {
			contextVersion = current.ContextVersion
		}
		if _, err = gwSvc.UpdateContext(ctx, task.ID, domgw.ContextUpdateRequest{
			ExpectedContextVersion: contextVersion,
			SourceID:               domgw.DefaultContextSourceID,
			ObservedAt:             time.Now().UTC().Unix(),
			RiskLevel:              policy.RiskNormal,
			AccessDeadline:         min(r.fixtures.RPTask.EXP, r.fixtures.BMTask.EXP),
		}); err != nil {
			return err
		}
		orders, err := observer.ListOrders(ctx, task.ID)
		if err != nil {
			return err
		}
		before := int64(len(orders))
		check.OrderRowsBefore = someInt64(before)

		var quoted wallet.RequestQuoteOutput
		r.action(ctx, qrow, cache, func(call context.Context) error {
			var err error
			quoted, err = w.RequestQuote(call, wallet.RequestQuoteInput{
				Actor:             "B1",
				GrantID:           leaf.ID,
				TaskID:            task.ID,
				AuthorizationMode: c.Mode,
				ProductID:         r.inputs.Fixture.Product,
				Quantity:          1,
				IdempotencyKey:    qkey,
			})
			return err
		})
		quoteID := r.checkQuote(ctx, observer, qrow, orow, check)
		if quoteID == "" {

			continue
		}

		orow.QuoteID = someString(quoteID)
		orow.AmountMinor = quoted.TotalAmountMinor
		r.action(ctx, orow, cache, func(call context.Context) error {
			_, err := w.CreateOrder(call, wallet.CreateOrderInput{
				Actor:             "B1",
				GrantID:           leaf.ID,
				TaskID:            task.ID,
				AuthorizationMode: c.Mode,
				QuoteID:           quoteID,
				ProductID:         r.inputs.Fixture.Product,
				Quantity:          1,
				AmountMinor:       quoted.TotalAmountMinor,
				Currency:          r.inputs.Fixture.Currency,
				IdempotencyKey:    okey,
			})
			return err
		})
		r.checkDecision(ctx, observer, orow, "order-decision")
		r.checkOrder(ctx, observer, c, orow, check, before, quoteID)

		if err = r.evidence.Save(); err != nil {
			return err
		}
	}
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
	}
}

// observeGateway attaches public gateway facts to one planned wallet action.
func (row *RequestRow) observeGateway(exchange harness.GatewayExchange) {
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

func (r *baselineRun) checkDecision(ctx context.Context, observer domgw.Observer, row *RequestRow, stage string) {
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

func (r *baselineRun) checkQuote(ctx context.Context, observer domgw.Observer, quote, order *RequestRow, check *OrderCheckRow) string {
	r.checkDecision(ctx, observer, quote, "quote-check")
	if quote.Disposition == "allowed" && !quote.FailureStage.Valid && quote.QuoteID.Valid && quote.QuoteID.Value != "" {
		return quote.QuoteID.Value
	}
	order.FailureStage = someString("quote-dependency")
	check.FailureReason = someString("quote dependency failed")
	return ""
}

func (r *baselineRun) checkOrder(ctx context.Context, observer domgw.Observer, c Case, row *RequestRow, check *OrderCheckRow, before int64, quoteID string) {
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
