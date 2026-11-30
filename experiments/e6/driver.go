package e6

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"grad/experiments/harness"
	"grad/platform/adapter/gatewayclient"
	"grad/platform/bootstrap"
	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/policy"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger/fabric"
	platformseed "grad/platform/seed"
	apigw "grad/platform/service/api/gateway"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	clockTimebaseHostUTC = "host-utc-unix-ns"
	defaultSupplierID    = domgw.DefaultSupplierID
	defaultAudience      = domgw.DefaultAudience
)

// Run executes the E6 acquisition workflow in the configured Fabric instance.
func Run(ctx context.Context, cfg Config) (retErr error) {
	selection, err := cfg.Validate()
	if err != nil {
		return err
	}
	cfg.Configuration = selection.Configuration
	modeShort, authMode := selection.Mode, selection.AuthorizationMode

	runID := filepath.Base(cfg.OutputDir)
	startedAt := time.Now().UTC()
	clockResNs := harness.MeasureClockResolutionNs(2000)

	eventPath := filepath.Join(cfg.OutputDir, "events.jsonl")
	eventFile, err := os.Create(eventPath)
	if err != nil {
		return err
	}
	var eventMu sync.Mutex
	var eventErr error
	emitEvent := func(kind string, at time.Time, details any) {
		eventMu.Lock()
		defer eventMu.Unlock()
		if eventErr != nil {
			return
		}
		eventErr = json.NewEncoder(eventFile).Encode(map[string]any{
			"at":      at.UTC().Format(time.RFC3339Nano),
			"atNs":    at.UTC().UnixNano(),
			"event":   kind,
			"details": details,
		})
	}
	defer func() {
		eventMu.Lock()
		retErr = errors.Join(retErr, eventErr, eventFile.Close())
		eventMu.Unlock()
	}()

	inst, err := platformseed.OpenInstance(cfg.InstanceDir)
	if err != nil {
		return fmt.Errorf("open Fabric instance: %w", err)
	}
	d, err := platformseed.DeployInstance(ctx, inst, false)
	if err != nil {
		return fmt.Errorf("deploy registry chaincode: %w", err)
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return fmt.Errorf("connect view database: %w", err)
	}
	defer db.Close()

	setup := e6ProcurementSetup(d.DeploymentID, runID, cfg.Seed)
	seedReport, err := platformseed.SeedProcurement(ctx, inst, db, d, setup)
	if err != nil {
		return fmt.Errorf("seed procurement fixtures: %w", err)
	}
	fx := seedReport.Fixtures
	if err := inst.ApplyCommittedRegistry(ctx, db, d); err != nil {
		return fmt.Errorf("apply committed registry: %w", err)
	}
	if err := bootstrap.PrepareGatewayDatabase(ctx, db, d.DeploymentID, defaultSupplierID); err != nil {
		return fmt.Errorf("ensure gateway schema: %w", err)
	}
	if err := platformseed.SyncSeedDeliveries(ctx, inst, db, d, seedReport); err != nil {
		return fmt.Errorf("sync seed deliveries: %w", err)
	}
	didServer, resolver, err := bootstrap.StartRegistryDIDResolver(inst, d)
	if err != nil {
		return fmt.Errorf("start registry DID resolver: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, didServer.Close()) }()

	var task registry.Task
	var g0, g1, g2 registry.Grant
	if authMode == registry.RP {
		task, g0, g1, g2 = fx.RPTask, fx.RPG0, fx.RPG1, fx.RPG2
	} else {
		task, g0, g1, g2 = fx.BMTask, fx.BMG0, fx.BMG1, fx.BMG2
	}

	// Verify G1 and G2 are active and well before deadlines.
	nowSec := time.Now().UTC().Unix()
	minExp := min(task.EXP, min(g0.EXP, min(g1.EXP, min(g2.EXP, fx.Certifications["B"].Certification.EXP))))
	if nowSec+120 >= minExp {
		return fmt.Errorf("fixtures expire too soon: now=%d minExp=%d", nowSec, minExp)
	}

	policyDeadline := minExp
	bundleFiles, bundleDigest, err := policy.BuildDefaultBundle(d.DeploymentID, fx.Identities["C"].ID, policy.DefaultPolicyVersion, d.Bootstrap.Root, &policyDeadline)
	if err != nil {
		return fmt.Errorf("build policy bundle: %w", err)
	}
	bundle, err := policy.VerifyAndLoadBundle(ctx, bundleFiles, d.DeploymentID, fx.Identities["C"].ID, d.Bootstrap.Root, bundleDigest)
	if err != nil {
		return fmt.Errorf("verify policy bundle: %w", err)
	}

	fixtureDigest, err := harness.SHA256File(inst.RegistryPath("fixtures.json"))
	if err != nil {
		return fmt.Errorf("hash E6 fixtures: %w", err)
	}
	metadata := DriverMetadata{
		Deployment: DeploymentMetadata{
			DeploymentID: d.DeploymentID, ChannelID: d.ChannelID, GenesisHash: d.GenesisHash,
			InstanceID: d.InstanceID, RegistryName: d.RegistryName,
			ChaincodeSourceSHA256: d.SourceDigest, ChaincodeBuildSHA256: d.BuildDigest,
		},
		PolicyDigest: bundle.Digest(), FixtureDigest: fixtureDigest,
		ClockTimebase: clockTimebaseHostUTC, ClockResolutionNs: clockResNs,
		EffectiveSampling: EffectiveSampling{
			ModeShort: modeShort, AuthorizationMode: authMode, Configuration: cfg.Configuration,
			TaskID: task.ID, RootGrantID: g0.ID, RevokedGrantID: g1.ID, LeafGrantID: g2.ID,
			GatewayInstances: cfg.Instances, ProbeIntervalMs: cfg.ProbeInterval.Milliseconds(),
			ProbeLifetimeMs: cfg.ProbeLifetime.Milliseconds(), DetectIntervalMs: cfg.DetectInterval.Milliseconds(),
			RevokeAfterMs: cfg.RevokeAfter.Milliseconds(), PostRevokeDurationMs: cfg.Duration.Milliseconds(),
		},
	}
	if err := harness.WriteJSON(filepath.Join(cfg.OutputDir, DriverMetadataFile), metadata); err != nil {
		return err
	}

	// Shared block_applied map across instances (first time C's shared view applies each block).
	var applyMu sync.Mutex
	blockAppliedAt := map[uint64]time.Time{}
	var revBlockAtomic atomic.Int64

	probeRoles := []string{"probe1", "probe2"}[:cfg.Instances]
	trackers := make([]*instanceTracker, 0, cfg.Instances)
	defer func() {
		for _, tr := range trackers {
			if tr.stop != nil {
				tr.stop()
			}
		}
	}()

	for idx, role := range probeRoles {
		instID := fmt.Sprintf("gw-%d", idx+1)
		tr := &instanceTracker{
			id:        instID,
			probeRole: role,
			timings:   map[string]domgw.DecisionTiming{},
		}
		provider, stopFn, err := inst.StartObservedStateProvider(ctx, db, d, role, g2.ID, cfg.ProbeInterval, cfg.ProbeLifetime, func(ev string, at time.Time, details any) {
			emitEvent(ev, at, map[string]any{"instanceId": instID, "probeRole": role, "data": details})
			switch v := details.(type) {
			case fabric.BlockAppliedEvent:
				applyMu.Lock()
				if _, exists := blockAppliedAt[v.BlockNumber]; !exists {
					blockAppliedAt[v.BlockNumber] = v.AppliedAt
				}
				applyMu.Unlock()
			case fabric.AdoptEvent:
				tr.recordAdopt(v, revBlockAtomic.Load())
			}
		})
		if err != nil {
			return fmt.Errorf("start continuous StateProvider for %s (%s): %w", instID, role, err)
		}
		tr.provider = provider
		tr.stop = stopFn
		trackers = append(trackers, tr)

		var sigCache *protocol.SignatureCache
		if strings.EqualFold(cfg.Configuration, "B1") {
			sigCache = protocol.NewSignatureCache()
		}
		gwSvc, err := domgw.NewService(domgw.Config{
			Store:            dao.NewGatewayRepository(db, d.DeploymentID),
			ReceiptStore:     dao.NewGatewayReceipts(db),
			State:            &observingStateSource{StateSource: provider},
			CertChecker:      domreg.NewDeliveryService(dao.NewRegistryStore(db), d.DeploymentID),
			DIDs:             resolver,
			Policy:           bundle,
			SignatureCache:   sigCache,
			DeploymentID:     d.DeploymentID,
			ServiceDID:       fx.Identities["C"].ID,
			Audience:         defaultAudience,
			SupplierID:       defaultSupplierID,
			VerifierID:       runID + "-" + instID,
			DecisionObserver: tr,
		})
		if err != nil {
			return fmt.Errorf("create gateway service %s: %w", instID, err)
		}
		srv, err := apigw.NewServer(gwSvc)
		if err != nil {
			return fmt.Errorf("create gateway server %s: %w", instID, err)
		}
		tr.server = srv
		tr.service = gwSvc
		tr.client = gatewayclient.New(gatewayclient.Config{Handler: harness.GatewayObserver(srv.Handler())})
	}

	// Set Q800 catalog price and NORMAL trusted context.
	if err := domgw.SetCatalogPrice(ctx, dao.NewGatewayRepository(db, d.DeploymentID), domgw.DefaultProductID, domgw.DefaultProductPriceMinor); err != nil {
		return fmt.Errorf("set Q800 catalog price: %w", err)
	}
	if err := ensureNormalContext(ctx, trackers[0].service, task.ID, minExp); err != nil {
		return fmt.Errorf("set NORMAL context: %w", err)
	}

	// Use real deterministic wallet to request a real Q800 quote for B1.
	w, err := bootstrap.BuildWallet(ctx, inst, d, fx, db, trackers[0].server.Handler())
	if err != nil {
		return fmt.Errorf("build deterministic wallet: %w", err)
	}
	quoteOut, err := w.RequestQuote(ctx, wallet.RequestQuoteInput{
		Actor:             "B1",
		GrantID:           g2.ID,
		TaskID:            task.ID,
		AuthorizationMode: authMode,
		ProductID:         domgw.DefaultProductID,
		Quantity:          1,
		IdempotencyKey:    runID + "-q800",
	})
	if err != nil || quoteOut.Decision != domgw.DecisionAllow || quoteOut.QuoteID == "" || quoteOut.TotalAmountMinor != domgw.DefaultProductPriceMinor {
		return fmt.Errorf("prepare Q800 quote failed: err=%v out=%+v", err, quoteOut)
	}

	// Load immutable signed material for lock-free concurrent probing per instance.
	mat, err := loadProbeMaterial(inst, d.DeploymentID, fx, task, g0, g1, g2, quoteOut.QuoteID)
	if err != nil {
		return fmt.Errorf("load probe material: %w", err)
	}

	var recordsMu sync.Mutex
	var records []probeSlotRecord
	appendRecord := func(r probeSlotRecord) {
		recordsMu.Lock()
		records = append(records, r)
		recordsMu.Unlock()
	}

	// Warm-up: verify at least one real Q800 order succeeds on EVERY gateway instance before revocation.
	for _, tr := range trackers {
		warmKey := fmt.Sprintf("e6-%s-warmup", tr.id)
		rec := executeOrderProbe(ctx, tr, mat, "warmup", 0, time.Now().UTC().UnixNano(), nil, warmKey)
		appendRecord(rec)
		if rec.Disposition != "allowed" || rec.OrderID == "" {
			return fmt.Errorf("warm-up order failed on %s: disposition=%s status=%v code=%s reason=%s",
				tr.id, rec.Disposition, rec.HTTPStatus, rec.Code, rec.UnobservedReason)
		}
	}
	emitEvent("warmup_complete", time.Now().UTC(), map[string]any{"quoteId": quoteOut.QuoteID, "instances": len(trackers)})

	// Launch planned periodic probing on every instance.
	probeCtx, cancelProbing := context.WithCancel(ctx)
	var probeWG sync.WaitGroup
	for _, tracker := range trackers {
		probeWG.Go(func() {
			runInstanceProber(probeCtx, tracker, mat, cfg.DetectInterval, appendRecord)
		})
	}

	// Wait pre-revocation baseline, then revoke G1 as U with original txID.
	select {
	case <-time.After(cfg.RevokeAfter):
	case <-ctx.Done():
		cancelProbing()
		probeWG.Wait()
		return ctx.Err()
	}

	emitEvent("revocation_submit_start", time.Now().UTC(), map[string]any{"grantId": g1.ID, "role": "U"})
	revEvent, revErr := revokeGrantOnFabric(ctx, inst, db, d, runID+"-revoke-g1", "U", g1.ID, "E6 short-run revocation")
	if revErr != nil {
		cancelProbing()
		probeWG.Wait()
		return fmt.Errorf("revoke G1: %w", revErr)
	}
	revBlockAtomic.Store(int64(revEvent.BlockNumber))
	emitEvent("revocation_valid", revEvent.ValidObservedAt, revEvent)

	// Continue probing for configured post-revocation duration.
	select {
	case <-time.After(cfg.Duration):
	case <-ctx.Done():
	}
	cancelProbing()
	probeWG.Wait()

	// Resolve t_apply for block r and t_adopt,j for each instance.
	applyMu.Lock()
	tApply, hasApply := blockAppliedAt[revEvent.BlockNumber]
	applyMu.Unlock()
	var tApplyNs *int64
	if hasApply {
		v := tApply.UTC().UnixNano()
		tApplyNs = &v
	}

	// Enrich every probe record with its decision and the G1 version at that block.
	enrichCtx, enrichCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer enrichCancel()
	view := fabric.View{DB: db, Deployment: d}
	enrichErr := enrichProbeRecords(enrichCtx, trackers[0].service.Observations(), view, task.ID, g1.ID, records)
	if enrichErr != nil {
		enrichErr = fmt.Errorf("enrich probe records: %w", enrichErr)
	}

	// Sort records deterministically by instance, phase, seq.
	sort.Slice(records, func(i, j int) bool {
		if records[i].InstanceID != records[j].InstanceID {
			return records[i].InstanceID < records[j].InstanceID
		}
		if records[i].Phase != records[j].Phase {
			return records[i].Phase == "warmup"
		}
		return records[i].Seq < records[j].Seq
	})

	// Write revocations.csv
	revocationRows := buildRevocationCSVRows(runID, authMode, cfg, revEvent, tApplyNs, trackers, clockResNs)
	requestRows := buildRequestCSVRows(runID, authMode, cfg.Configuration, clockResNs, records)
	evidenceErr := errors.Join(
		harness.WriteCSV(filepath.Join(cfg.OutputDir, "revocations.csv"), revocationRows),
		harness.WriteCSV(filepath.Join(cfg.OutputDir, "requests.csv"), requestRows),
	)

	summary := DriverSummary{
		RunID: runID, Status: "PASS", Stage: "execution", DeploymentID: d.DeploymentID,
		Mode: authMode, ModeShort: modeShort, Configuration: cfg.Configuration, StartedAt: startedAt, FinishedAt: time.Now().UTC(),
		ClockTimebase: clockTimebaseHostUTC, ClockResolutionNs: clockResNs,
		Instances: map[string]InstanceSummary{}, RequestAccounting: accountProbeRows(requestRows),
		Revocation: &RevocationSummary{
			GrantID: g1.ID, TxID: revEvent.TxID, BlockNumber: revEvent.BlockNumber,
			BlockHash: revEvent.BlockHash, TxIndex: revEvent.TxIndex, ValidationCode: revEvent.ValidationCode,
			TSubmitNs: revEvent.SubmittedAt.UnixNano(), TValidNs: revEvent.ValidObservedAt.UnixNano(), TApplyNs: tApplyNs,
		},
	}
	for _, tracker := range trackers {
		adoptedAt, height := tracker.resolveFirstAdopt(int64(revEvent.BlockNumber))
		var adoptedNs *int64
		if adoptedAt != nil {
			value := adoptedAt.UnixNano()
			adoptedNs = &value
		}
		summary.Instances[tracker.id] = InstanceSummary{ProbeRole: tracker.probeRole, TAdoptNs: adoptedNs, AdoptBlockH: height}
	}
	runErr := errors.Join(ctx.Err(), enrichErr, evidenceErr)
	if runErr != nil {
		summary.Status = "FAIL"
		if ctx.Err() != nil {
			summary.Status = "ABORTED"
		}
		summary.Error = runErr.Error()
	}
	return errors.Join(runErr, harness.WriteJSON(filepath.Join(cfg.OutputDir, DriverSummaryFile), summary))
}

func ensureNormalContext(ctx context.Context, gateway *domgw.Service, taskID string, deadline int64) error {
	current, err := gateway.Observations().GetTrustedContext(ctx, taskID)
	if err != nil {
		return err
	}
	var version int64
	if current != nil {
		version = current.ContextVersion
	}
	_, err = gateway.UpdateContext(ctx, taskID, domgw.ContextUpdateRequest{
		ExpectedContextVersion: version,
		SourceID:               "ctx-e6-c", ObservedAt: time.Now().UTC().Unix() - 1,
		RiskLevel: policy.RiskNormal, AccessDeadline: deadline,
	})
	return err
}
