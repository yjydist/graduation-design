package e6

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"grad/experiments/harness"
	"grad/platform/adapter/gatewayclient"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger"
	"grad/platform/core/ledger/fabric"
	apigw "grad/platform/service/api/gateway"
	"grad/protocol"
	"grad/protocol/registry"
)

type probeSlotRecord struct {
	Phase               string
	InstanceID          string
	ProbeRole           string
	Seq                 int64
	PlannedAtNs         int64
	ActualIntervalNs    *int64
	SubmittedAtNs       *int64
	DecisionAtNs        *int64
	CommittedAtNs       *int64
	RespondedAtNs       *int64
	DecisionAtSec       *int64
	IdempotencyKey      string
	RequestID           string
	ChallengeID         string
	DecisionID          string
	OrderID             string
	HTTPStatus          *int
	Code                string
	Outcome             string
	Disposition         string // allowed, denied, error, missed, timeout
	BlockNumber         *int64
	BlockHash           string
	G1StatusAtBlock     string
	ProbeTxID           string
	ProbeBlock          *int64
	ProbeSentAtNs       *int64
	ProbeDeadlineNs     *int64
	ProbeSentMonoNs     *int64
	ProbeCheckedMonoNs  *int64
	ProbeDeadlineMonoNs *int64
	UnobservedReason    string
}

type ctxKeySnapshotCapture struct{}

type snapshotCapture struct {
	mu   sync.Mutex
	snap *ledger.StateSnapshot
}

func (c *snapshotCapture) set(s *ledger.StateSnapshot) {
	c.mu.Lock()
	c.snap = s
	c.mu.Unlock()
}

func (c *snapshotCapture) get() *ledger.StateSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snap
}

type observingStateSource struct {
	ledger.StateSource
}

func (o *observingStateSource) AssembleSnapshot(ctx context.Context, leafGrantID string, now time.Time) (*ledger.StateSnapshot, error) {
	snap, err := o.StateSource.AssembleSnapshot(ctx, leafGrantID, now)
	if err == nil && snap != nil {
		if capObj, ok := ctx.Value(ctxKeySnapshotCapture{}).(*snapshotCapture); ok && capObj != nil {
			capObj.set(snap)
		}
	}
	return snap, err
}

type instanceTracker struct {
	service   *domgw.Service
	client    *gatewayclient.Client
	id        string
	probeRole string
	provider  *fabric.StateProvider
	stop      func()
	server    *apigw.Server

	mu            sync.Mutex
	timings       map[string]domgw.DecisionTiming
	firstAdoptRAt *time.Time
	firstAdoptRH  *int64
	adopts        []fabric.AdoptEvent
}

func (t *instanceTracker) ObserveCommittedDecision(dt domgw.DecisionTiming) {
	t.mu.Lock()
	t.timings[dt.DecisionID] = dt
	t.mu.Unlock()
}

func (t *instanceTracker) lookupTiming(decisionID string) (domgw.DecisionTiming, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	dt, ok := t.timings[decisionID]
	return dt, ok
}

func (t *instanceTracker) recordAdopt(ev fabric.AdoptEvent, revBlock int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.adopts = append(t.adopts, ev)
	if revBlock > 0 && int64(ev.BlockNumber) >= revBlock && t.firstAdoptRAt == nil {
		at := ev.AdoptedAt.UTC()
		h := int64(ev.BlockNumber)
		t.firstAdoptRAt = &at
		t.firstAdoptRH = &h
	}
}

func (t *instanceTracker) resolveFirstAdopt(revBlock int64) (*time.Time, *int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.firstAdoptRAt != nil {
		return t.firstAdoptRAt, t.firstAdoptRH
	}
	for _, ev := range t.adopts {
		if int64(ev.BlockNumber) >= revBlock {
			at := ev.AdoptedAt.UTC()
			h := int64(ev.BlockNumber)
			t.firstAdoptRAt = &at
			t.firstAdoptRH = &h
			return t.firstAdoptRAt, t.firstAdoptRH
		}
	}
	return nil, nil
}

type probeMaterial struct {
	actorDID       string
	actorKeyID     string
	actorPriv      *ecdsa.PrivateKey
	leafPresPrefix string
	taskID         string
	taskSpec       protocol.TaskSpec
	authMode       string
	quoteID        string
	ancestors      []protocol.AncestorCredential
	grants         []string
	trustPaths     []protocol.TrustPathEntry
	deploymentID   string
}

func runInstanceProber(ctx context.Context, tr *instanceTracker, mat *probeMaterial, interval time.Duration, record func(probeSlotRecord)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Allow up to 4 concurrent probes per instance so 20ms cadence is maintained;
	// if all slots are busy when a tick fires, record a missed_probe_slot.
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var seq int64
	var lastSentNs int64

	for {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case tickTime := <-ticker.C:
			seq++
			curSeq := seq
			plannedNs := tickTime.UTC().UnixNano()
			select {
			case sem <- struct{}{}:
				var actualInterval *int64
				if lastSentNs > 0 {
					d := plannedNs - lastSentNs
					actualInterval = &d
				}
				lastSentNs = plannedNs
				wg.Add(1)
				go func(s int64, pNs int64, aInt *int64) {
					defer wg.Done()
					defer func() { <-sem }()
					key := fmt.Sprintf("e6-%s-%06d", tr.id, s)
					rec := executeOrderProbe(ctx, tr, mat, "probe", s, pNs, aInt, key)
					record(rec)
				}(curSeq, plannedNs, actualInterval)
			default:
				record(probeSlotRecord{
					Phase:            "probe",
					InstanceID:       tr.id,
					ProbeRole:        tr.probeRole,
					Seq:              curSeq,
					PlannedAtNs:      plannedNs,
					IdempotencyKey:   fmt.Sprintf("e6-%s-%06d", tr.id, curSeq),
					Disposition:      "missed",
					UnobservedReason: "missed_probe_slot",
				})
			}
		}
	}
}

func applyProbeLease(rec *probeSlotRecord, lease ledger.ProbeLease) {
	pb := int64(lease.ProbeBlock)
	rec.ProbeTxID = lease.TxID
	rec.ProbeBlock = &pb
	if !lease.SentAt.IsZero() {
		v := lease.SentAt.UTC().UnixNano()
		rec.ProbeSentAtNs = &v
	}
	if !lease.Deadline.IsZero() {
		v := lease.Deadline.UTC().UnixNano()
		rec.ProbeDeadlineNs = &v
	}
	sm := lease.SentMonoNs
	dm := lease.DeadlineMonoNs
	rec.ProbeSentMonoNs = &sm
	rec.ProbeDeadlineMonoNs = &dm
	if lease.CheckedMonoNs != 0 {
		cm := lease.CheckedMonoNs
		rec.ProbeCheckedMonoNs = &cm
	}
}

func applyDecisionTiming(rec *probeSlotRecord, dt domgw.DecisionTiming) {
	dNs := dt.DecisionAt.UTC().UnixNano()
	cNs := dt.CommittedAt.UTC().UnixNano()
	dSec := dt.DecisionAtSec
	bn := dt.BlockNumber
	pb := dt.ProbeBlock
	psNs := dt.ProbeSentAt.UTC().UnixNano()
	pdNs := dt.ProbeDeadline.UTC().UnixNano()
	sm := dt.ProbeSentMonoNs
	cm := dt.ProbeCheckedMonoNs
	dm := dt.ProbeDeadlineMonoNs
	rec.DecisionAtNs = &dNs
	rec.CommittedAtNs = &cNs
	rec.DecisionAtSec = &dSec
	rec.BlockNumber = &bn
	rec.BlockHash = dt.BlockHash
	rec.ProbeTxID = dt.ProbeTxID
	rec.ProbeBlock = &pb
	rec.ProbeSentAtNs = &psNs
	rec.ProbeDeadlineNs = &pdNs
	rec.ProbeSentMonoNs = &sm
	rec.ProbeCheckedMonoNs = &cm
	rec.ProbeDeadlineMonoNs = &dm
}

func executeOrderProbe(parentCtx context.Context, tr *instanceTracker, mat *probeMaterial, phase string, seq int64, plannedNs int64, actualInterval *int64, idempKey string) probeSlotRecord {
	rec := probeSlotRecord{
		Phase:            phase,
		InstanceID:       tr.id,
		ProbeRole:        tr.probeRole,
		Seq:              seq,
		PlannedAtNs:      plannedNs,
		ActualIntervalNs: actualInterval,
		IdempotencyKey:   idempKey,
		Disposition:      "error",
	}

	callCtx, cancel := context.WithTimeout(parentCtx, 5*time.Second)
	defer cancel()

	orderReq := protocol.AccessRequest{
		SchemaVersion:     registry.Schema,
		DeploymentID:      mat.deploymentID,
		Actor:             mat.actorDID,
		PrincipalDomain:   "A",
		AuthorizationMode: mat.authMode,
		TaskID:            mat.taskID,
		Audience:          defaultAudience,
		Resource:          registry.ResourceOrders,
		Action:            registry.ActionOrderCreate,
		SupplierID:        defaultSupplierID,
		QuoteID:           &mat.quoteID,
		ProductID:         domgw.DefaultProductID,
		Quantity:          1,
		Currency:          domgw.DefaultCurrency,
		AmountMinor:       80000,
		IdempotencyKey:    idempKey,
	}
	reqHash, err := orderReq.Hash(false)
	if err != nil {
		rec.UnobservedReason = "request_hash_failed"
		return rec
	}

	// Scope HTTP observations to this probe's request without copying raw evidence.
	callCtx = harness.WithGatewayObservation(callCtx, func(exchange harness.GatewayExchange) {
		rec.HTTPStatus = &exchange.Status
		rec.RequestID, rec.Code = exchange.RequestID, exchange.Code
		if exchange.ChallengeID != "" {
			rec.ChallengeID = exchange.ChallengeID
		}
		if exchange.Path == harness.ExecutePath {
			rec.DecisionID, rec.OrderID = exchange.DecisionID, exchange.OrderID
		}
	})
	chal, err := tr.client.CreateChallenge(callCtx, protocol.ChallengeRequest{
		Actor: mat.actorDID, TaskID: mat.taskID, RequestHash: reqHash,
	})
	if err != nil {
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
			rec.Disposition = "timeout"
			rec.UnobservedReason = "challenge_timeout"
		} else if rec.HTTPStatus != nil && *rec.HTTPStatus != http.StatusCreated {
			rec.UnobservedReason = fmt.Sprintf("challenge_http_%d", *rec.HTTPStatus)
		} else {
			rec.UnobservedReason = "challenge_request_failed"
		}
		return rec
	}
	rec.ChallengeID = chal.ChallengeID

	// Step 2: Assemble fresh KB-JWT signed access evidence package.
	pkg := protocol.AccessEvidencePackage{
		Request:             orderReq,
		TaskSpec:            mat.taskSpec,
		ChallengeID:         chal.ChallengeID,
		AncestorCredentials: mat.ancestors,
		Grants:              mat.grants,
		TrustPaths:          mat.trustPaths,
	}
	if _, _, err := protocol.AssembleAccessEvidencePackage(&pkg, mat.leafPresPrefix, mat.actorKeyID, mat.actorPriv, protocol.ChallengeContext{
		ChallengeID: chal.ChallengeID,
		Nonce:       chal.Nonce,
		Audience:    chal.Audience,
		IssuedAt:    chal.IssuedAt,
		ExpiresAt:   chal.ExpiresAt,
	}, time.Now().UTC().Unix(), false); err != nil {
		rec.UnobservedReason = "assemble_package_failed"
		return rec
	}
	// Execute a bound order and capture the snapshot and local decision timing.
	snapshot := &snapshotCapture{}
	execCtx := context.WithValue(callCtx, ctxKeySnapshotCapture{}, snapshot)
	// The successful challenge's status does not describe the execute attempt.
	rec.HTTPStatus, rec.RequestID, rec.Code = nil, "", ""
	submitted := time.Now().UTC().UnixNano()
	rec.SubmittedAtNs = &submitted
	_, executeErr := tr.client.ExecuteAccess(execCtx, pkg)
	responded := time.Now().UTC().UnixNano()
	rec.RespondedAtNs = &responded

	if snap := snapshot.get(); snap != nil && snap.Fabric != nil {
		bn := snap.Fabric.BlockNumber
		rec.BlockNumber = &bn
		rec.BlockHash = snap.Fabric.BlockHash
		if snap.Fabric.Probe != nil {
			applyProbeLease(&rec, *snap.Fabric.Probe)
		}
	}

	if errors.Is(callCtx.Err(), context.DeadlineExceeded) {
		rec.Disposition = "timeout"
		rec.UnobservedReason = "execute_timeout"
		return rec
	}
	var failure *wallet.GatewayFailure
	if rec.HTTPStatus == nil || executeErr != nil && !errors.As(executeErr, &failure) {
		rec.UnobservedReason = "execute_request_failed"
		return rec
	}
	switch *rec.HTTPStatus {
	case http.StatusOK:
		rec.Disposition = "allowed"
		rec.Outcome = "ALLOW"
	case http.StatusForbidden, http.StatusConflict, http.StatusUnauthorized, http.StatusServiceUnavailable:
		rec.Disposition = "denied"
		rec.Outcome = "DENY"
	default:
		rec.Disposition = "error"
		rec.UnobservedReason = fmt.Sprintf("unexpected_http_%d", *rec.HTTPStatus)
	}

	if rec.DecisionID != "" {
		if dt, ok := tr.lookupTiming(rec.DecisionID); ok {
			applyDecisionTiming(&rec, dt)
		}
	} else if rec.Disposition == "denied" && rec.UnobservedReason == "" {
		rec.UnobservedReason = "precheck_deny_no_decision_row"
	}
	return rec
}

func enrichProbeRecords(ctx context.Context, observer domgw.Observer, view fabric.View, taskID, grantID string, records []probeSlotRecord) error {
	decisions := map[string]domgw.DecisionRecord{}
	if slices.ContainsFunc(records, func(record probeSlotRecord) bool { return record.DecisionID != "" }) {
		observed, err := observer.ListDecisions(ctx, taskID)
		if err != nil {
			return fmt.Errorf("read task decisions: %w", err)
		}
		for _, decision := range observed {
			decisions[decision.DecisionID] = decision
		}
	}
	grantKey := registry.Key(registry.KeyKindGrant, grantID)
	statusAtBlock := map[int64]string{}
	for index := range records {
		record := &records[index]
		if record.DecisionID != "" {
			decision, found := decisions[record.DecisionID]
			checkpoint := decision.FabricCheckpoint
			if !found || checkpoint == nil {
				return fmt.Errorf("decision %s lacks a committed Fabric checkpoint", record.DecisionID)
			}
			record.BlockNumber, record.BlockHash = &checkpoint.BlockNumber, checkpoint.BlockHash
			record.ProbeTxID, record.ProbeBlock = checkpoint.ProbeTxID, &checkpoint.ProbeBlock
			record.DecisionAtSec = &decision.DecisionAt
			if decision.DecisionAtNs != nil {
				record.DecisionAtNs = decision.DecisionAtNs
			}
			if checkpoint.ProbeSentAtNs != nil {
				record.ProbeSentAtNs = checkpoint.ProbeSentAtNs
			}
			if checkpoint.ProbeDeadlineNs != nil {
				record.ProbeDeadlineNs = checkpoint.ProbeDeadlineNs
			}
			record.ProbeSentMonoNs, record.ProbeDeadlineMonoNs = &checkpoint.ProbeSentMonoNs, &checkpoint.ProbeDeadlineMonoNs
			if decision.ProbeCheckedMonoNs != nil {
				record.ProbeCheckedMonoNs = decision.ProbeCheckedMonoNs
			}
		}
		if record.BlockNumber == nil {
			continue
		}
		height := *record.BlockNumber
		if height < 0 {
			return fmt.Errorf("negative Fabric block height %d", height)
		}
		status, found := statusAtBlock[height]
		if !found {
			version, err := view.ReadAppliedVersion(ctx, grantKey, uint64(height))
			if err != nil {
				return fmt.Errorf("read grant %s at block %d: %w", grantID, height, err)
			}
			status = "ABSENT"
			if version != nil && !version.Deleted {
				var grant registry.Grant
				if err := protocol.DecodeStrictJSON(version.Value, &grant); err != nil {
					return fmt.Errorf("decode grant %s at block %d: %w", grantID, height, err)
				}
				if grant.ID != grantID || grant.Status == "" {
					return fmt.Errorf("invalid grant %s at block %d", grantID, height)
				}
				status = grant.Status
			}
			statusAtBlock[height] = status
		}
		record.G1StatusAtBlock = status
	}
	return nil
}
