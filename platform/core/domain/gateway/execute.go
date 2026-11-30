package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"grad/platform/core/domain/policy"
	"grad/platform/core/ledger"
	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
	"grad/protocol/registry"
)

// Shared access execution wire protocol DTOs from grad/protocol.
type (
	QuotePayload    = protocol.QuotePayload
	OrderPayload    = protocol.OrderPayload
	ExecuteResponse = protocol.ExecuteResponse
)

type precheckResult struct {
	pkg             *protocol.AccessEvidencePackage
	leafGrantID     string
	reqHash         string
	view            *ledger.StateSnapshot
	verified        *protocol.VerifiedEvidenceResult
	chal            protocol.ChallengeContext
	rootDID         string
	rootKeyVersion  int64
	domainID        string
	certID          string
	certDigest      string
	domainRevision  int64
	identityIssuer  string
	grantPath       []string
	effectiveExpiry int64
}

// ExecuteAccess verifies a raw JSON AccessEvidencePackage, enforces the lock-then-recheck
// protocol with up to three checkpoint-change retries, persists the ALLOW or DENY decision
// atomically, and returns either the ExecuteResponse or a structured error (wrapped in
// *DecisionError when a DENY decision was persisted).
func (s *Service) ExecuteAccess(ctx context.Context, requestID string, rawBody []byte) (*ExecuteResponse, error) {
	if int64(len(rawBody)) > MaxExecuteBodyBytes {
		return nil, registry.NewError(protocol.ErrCodePayloadTooLarge, fmt.Sprintf("request body exceeds %d bytes", MaxExecuteBodyBytes))
	}
	pkg, err := protocol.ParseAccessEvidencePackage(rawBody)
	if err != nil {
		return nil, err
	}
	if err := validateExecuteSchema(pkg, s.cfg.DeploymentID, s.cfg.Audience); err != nil {
		return nil, err
	}
	if strings.TrimSpace(requestID) == "" {
		requestID = "urn:grad:req:" + protocol.NewUUID()
	}

	reqHash, err := pkg.Request.Hash(false)
	if err != nil {
		return nil, err
	}
	leafGrantID, err := extractLeafGrantID(pkg.Grants)
	if err != nil {
		return nil, err
	}

	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		nowTime := s.now()
		pre, err := s.runPrecheck(ctx, pkg, leafGrantID, reqHash, nowTime)
		if err != nil {
			if s.cfg.RecordWorkbenchEvidence && pre != nil {
				if auditErr := s.recordInactiveRejection(ctx, pkg, pre.view, leafGrantID, requestID, nowTime, err); auditErr != nil {
					return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "record supplier rejection", auditErr)
				}
			}
			return nil, err
		}

		outcome, retry, err := s.executeInTx(ctx, requestID, pre, attempt)
		if retry {
			continue
		}
		if err != nil {
			if outcome != nil && outcome.decisionID != "" {
				return nil, &DecisionError{DecisionID: outcome.decisionID, Err: err}
			}
			return nil, err
		}
		resp := outcome.resp
		return &resp, nil
	}

	return nil, registry.NewError(protocol.ErrCodeStateChanged, "checkpoint changed across maximum retries")
}

func validateExecuteSchema(pkg *protocol.AccessEvidencePackage, expectedDepID, expectedAudience string) error {
	if pkg == nil {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "missing AccessEvidencePackage")
	}
	req := pkg.Request
	// Enforce canonical action-to-resource URI mapping strictly before touching challenges or DB state.
	if err := protocol.ValidateCanonicalResource(req.Action, req.Resource); err != nil {
		return err
	}
	if err := req.Validate(false); err != nil {
		return err
	}
	if !idempotencyKeyRe.MatchString(req.IdempotencyKey) {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "idempotencyKey must match ^[A-Za-z0-9_-]{1,64}$")
	}
	if req.Quantity <= 0 {
		return registry.NewError(protocol.ErrCodeInvalidSchema, fmt.Sprintf("%s requires quantity > 0", req.Action))
	}
	if expectedDepID != "" && req.DeploymentID != expectedDepID {
		return registry.NewError(protocol.ErrCodeBindingMismatch, fmt.Sprintf("request deploymentId %q != %q", req.DeploymentID, expectedDepID))
	}
	if expectedAudience != "" && req.Audience != expectedAudience {
		return registry.NewError(protocol.ErrCodeBindingMismatch, fmt.Sprintf("request audience %q != %q", req.Audience, expectedAudience))
	}
	if pkg.ChallengeID == "" || pkg.LeafPresentation == "" || len(pkg.Grants) == 0 || len(pkg.TrustPaths) == 0 {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "challengeId, leafPresentation, grants, and trustPaths are required")
	}
	return nil
}

func extractLeafGrantID(grants []string) (string, error) {
	if len(grants) == 0 {
		return "", registry.NewError(protocol.ErrCodeInvalidSchema, "grants must be non-empty")
	}
	prelim, err := protocol.ParseCompactJWS(grants[len(grants)-1], protocol.TypeGrantJWS)
	if err != nil {
		return "", err
	}
	var claims protocol.GrantClaims
	if err := protocol.DecodeStrictJSON(prelim.PayloadBytes, &claims); err != nil {
		return "", err
	}
	if claims.ID == "" {
		return "", registry.NewError(protocol.ErrCodeInvalidSchema, "leaf grant id is empty")
	}
	return claims.ID, nil
}

func (s *Service) runPrecheck(
	ctx context.Context,
	pkg *protocol.AccessEvidencePackage,
	leafGrantID string,
	reqHash string,
	nowTime time.Time,
) (*precheckResult, error) {
	// 1. Read challenge non-consumingly; never mark consumed on precheck failure.
	challenge, err := s.store.GetChallenge(ctx, pkg.ChallengeID, false)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return nil, registry.NewError(protocol.ErrCodeChallengeUnknown, fmt.Sprintf("challenge %q not found", pkg.ChallengeID))
	}
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "read challenge", err)
	}
	if challenge.ConsumedAt != nil {
		return nil, registry.NewError(protocol.ErrCodeChallengeReplay, fmt.Sprintf("challenge %q already consumed", pkg.ChallengeID))
	}
	if challenge.Actor != pkg.Request.Actor || challenge.TaskID != pkg.Request.TaskID || challenge.RequestHash != reqHash || challenge.Audience != pkg.Request.Audience {
		return nil, registry.NewError(protocol.ErrCodeChallengeMismatch, "challenge binding mismatches request actor/taskId/requestHash/audience")
	}
	nowSec := nowTime.Unix()
	if nowSec >= challenge.ExpiresAt {
		return nil, registry.NewError(protocol.ErrCodeChallengeExpired, fmt.Sprintf("challenge %q expired at %d (now=%d)", pkg.ChallengeID, challenge.ExpiresAt, nowSec))
	}
	chalCtx := challenge.ChallengeContext

	// 2. Assemble fixed-height/fixed-revision consistent snapshot from StateSource.
	view, err := s.cfg.State.AssembleSnapshot(ctx, leafGrantID, nowTime)
	if err != nil {
		return nil, err
	}
	snap := view.Snapshot
	if err := s.cfg.Policy.ValidateBinding(s.cfg.DeploymentID, s.cfg.ServiceDID, snap.Root); err != nil {
		return nil, err
	}

	// 3. Require synced DomainAuthorityCertification JWS for active domains in the snapshot.
	// Inactive (SUSPENDED/REVOKED) domains proceed to step 4 so VerifyAccessEvidencePackageWithCache
	// emits DOMAIN_INACTIVE instead of masking suspension as MATERIAL_NOT_SYNCED.
	if s.cfg.CertChecker != nil {
		for domID, dom := range snap.Domains {
			if dom.Status != registry.Active {
				continue
			}
			if _, ok := snap.Certifications[dom.Certification]; !ok {
				return nil, registry.NewError(protocol.ErrCodeMaterialNotSynced, fmt.Sprintf("active certification %q missing for domain %q", dom.Certification, domID))
			}
			if err := s.checkSyncedCertification(ctx, domID); err != nil {
				return nil, err
			}
		}
	}

	// 4. Verify cryptographic evidence and delegation chain on consistent snapshot (with optional B1 cache).
	verified, err := protocol.VerifyAccessEvidencePackageWithCache(ctx, pkg, snap, s.cfg.DIDs, chalCtx, s.cfg.SignatureCache)
	if err != nil {
		return &precheckResult{view: view}, err
	}

	// 5. Verify root authority according to authorization mode.
	if err := verifyRootAuthority(snap, verified, s.cfg.ServiceDID); err != nil {
		return nil, err
	}
	if pkg.Request.SupplierID != s.cfg.SupplierID || pkg.Request.Quantity > pkg.TaskSpec.MaxQuantity {
		return nil, registry.NewError(protocol.ErrCodeTaskScopeMismatch, "request supplierId or quantity exceeds task/service scope")
	}

	// Compute grantPath and tightest credential/grant/cert/task/policy expiry bound.
	grantPath := make([]string, len(verified.Grants))
	minExp := challenge.ExpiresAt
	if task, ok := snap.Tasks[pkg.Request.TaskID]; ok && task.Interval.EXP < minExp {
		minExp = task.Interval.EXP
	}
	for i, g := range verified.Grants {
		grantPath[i] = g.Claims.ID
		if g.Claims.EXP < minExp {
			minExp = g.Claims.EXP
		}
	}
	if verified.LeafCredential.Claims.EXP < minExp {
		minExp = verified.LeafCredential.Claims.EXP
	}
	for _, anc := range verified.AncestorCreds {
		if anc.Claims.EXP < minExp {
			minExp = anc.Claims.EXP
		}
	}
	for _, cert := range verified.TrustPathCerts {
		if cert.EXP < minExp {
			minExp = cert.EXP
		}
	}
	minExp = s.cfg.Policy.LimitExpiration(minExp)

	dom := snap.Domains[pkg.Request.PrincipalDomain]
	cert := snap.Certifications[dom.Certification]

	return &precheckResult{
		pkg:             pkg,
		leafGrantID:     leafGrantID,
		reqHash:         reqHash,
		view:            view,
		verified:        verified,
		chal:            chalCtx,
		rootDID:         snap.Root.DID,
		rootKeyVersion:  int64(snap.Root.KeyVersion),
		domainID:        dom.ID,
		certID:          cert.ID,
		certDigest:      cert.Digest,
		domainRevision:  int64(dom.Revision),
		identityIssuer:  verified.LeafCredential.Claims.Issuer,
		grantPath:       grantPath,
		effectiveExpiry: minExp,
	}, nil
}

func verifyRootAuthority(snap *protocol.SnapshotView, verified *protocol.VerifiedEvidenceResult, serviceDID string) error {
	if len(verified.Grants) == 0 {
		return registry.NewError(protocol.ErrCodeRootAuthorityInvalid, "missing root grant")
	}
	rootGrant := verified.Grants[0].Claims
	var rootCred *protocol.VerifiedIdentityCredential
	if rootGrant.IssuerCredentialID == verified.LeafCredential.Claims.ID {
		rootCred = verified.LeafCredential
	} else {
		rootCred = verified.AncestorCreds[rootGrant.IssuerCredentialID]
	}
	if rootCred == nil {
		return registry.NewError(protocol.ErrCodeRootAuthorityInvalid, "missing root issuer credential")
	}

	switch rootGrant.AuthorizationMode {
	case protocol.ModeResourcePreauthorized:
		if rootGrant.Issuer != serviceDID {
			return registry.NewError(protocol.ErrCodeRootAuthorityInvalid, fmt.Sprintf("RP root issuer %q != service DID %q", rootGrant.Issuer, serviceDID))
		}
		return nil
	case protocol.ModeBuyerMandate:
		dom, ok := snap.Domains[rootGrant.PrincipalDomain]
		if !ok || dom.Status != registry.Active || dom.PurchasingAuthority != rootGrant.Issuer ||
			rootCred.Domain != dom.ID {
			msg := "BM root issuer does not hold active purchasingAuthority credential in principalDomain"
			return registry.NewErrorWithAliases(protocol.ErrCodePurchasingAuthorityInvalid, msg, protocol.ErrCodeRootAuthorityInvalid)
		}
		return nil
	default:
		return registry.NewError(protocol.ErrCodeRootAuthorityInvalid, fmt.Sprintf("unsupported authorizationMode %q", rootGrant.AuthorizationMode))
	}
}

type txExecOutcome struct {
	decisionID string
	resp       ExecuteResponse
}

func (s *Service) lockOrStartBusinessKey(ctx context.Context, key gatewaymodel.ActionKey, hash string) (gatewaymodel.BusinessKey, bool, error) {
	record, err := s.store.LockBusinessKey(ctx, key)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		inserted, insertErr := s.store.BeginBusinessKey(ctx, key, hash)
		if insertErr != nil {
			return gatewaymodel.BusinessKey{}, false, registry.WrapError(protocol.ErrCodeStateUnavailable, "insert idempotency placeholder", insertErr)
		}
		if inserted {
			return gatewaymodel.BusinessKey{RequestHash: hash, Status: "IN_PROGRESS"}, true, nil
		}
		record, err = s.store.LockBusinessKey(ctx, key)
	}
	if err != nil {
		return gatewaymodel.BusinessKey{}, false, registry.WrapError(protocol.ErrCodeStateUnavailable, "lock business key", err)
	}
	if record.RequestHash != hash {
		return gatewaymodel.BusinessKey{}, false, registry.NewError(protocol.ErrCodeIdempotencyConflict, "idempotencyKey already bound to a different requestHash")
	}
	return record, false, nil
}

// executionRows are the business inputs frozen under ordered locks for one attempt.
type executionRows struct {
	challenge           gatewaymodel.Challenge
	key                 gatewaymodel.ActionKey
	business            gatewaymodel.BusinessKey
	insertedPlaceholder bool
	trusted             TrustedContext
	price               CatalogPrice
	quote               QuotePayload
	isFreshOrder        bool
	quoteFound          bool
}

type executionDecision struct {
	record DecisionRecord
	timing DecisionTiming
}

type rejectedExecution struct {
	code         string
	reason       string
	failedObject *string
}

func deny(code, reason string, failedObject *string) *rejectedExecution {
	return &rejectedExecution{code: code, reason: reason, failedObject: failedObject}
}

func (s *Service) executeInTx(ctx context.Context, reqID string, pre *precheckResult, attempt int) (*txExecOutcome, bool, error) {
	var decision executionDecision
	var outcome txExecOutcome
	var retryCheckpoint bool
	var rejection *rejectedExecution
	txErr := s.store.Write(ctx, func(ctx context.Context) error {
		rows, err := s.lockExecution(ctx, pre)
		if err != nil {
			return err
		}
		unchanged, err := s.cfg.State.LockCheckpoint(ctx, pre.view)
		if err != nil {
			return err
		}
		if !unchanged {
			retryCheckpoint = true
			return registry.NewError(protocol.ErrCodeStateChanged, "state checkpoint changed after precheck")
		}
		decision, err = s.prepareExecutionDecision(ctx, reqID, pre, rows, attempt)
		if err != nil {
			return err
		}
		outcome.decisionID = decision.record.DecisionID
		rejection = validateExecutionBounds(pre, rows, decision.record.DecisionAt)
		if rejection == nil {
			rejection = s.evaluateExecutionPolicy(ctx, pre, decision.record)
		}
		if rejection != nil {
			decision.timing.Outcome, decision.timing.Code = DecisionDeny, rejection.code
			return s.recordExecutionDenial(ctx, rows, decision.record, *rejection)
		}
		outcome.resp, err = s.recordExecutionAllow(ctx, pre, rows, decision.record)
		decision.timing.Outcome, decision.timing.Code = DecisionAllow, DecisionAllow
		return err
	})
	if txErr != nil {
		if registry.CodeOf(txErr) == "" {
			txErr = registry.WrapError(protocol.ErrCodeStateUnavailable, "execute transaction", txErr)
		}
		return nil, retryCheckpoint, txErr
	}
	if s.cfg.DecisionObserver != nil {
		decision.timing.CommittedAt = s.now().UTC()
		s.cfg.DecisionObserver.ObserveCommittedDecision(decision.timing)
	}
	if rejection != nil {
		return &outcome, false, registry.NewError(rejection.code, rejection.reason)
	}
	return &outcome, false, nil
}

func (s *Service) lockExecution(ctx context.Context, pre *precheckResult) (executionRows, error) {
	// Lock challenge and business rows in protocol order.
	challenge, err := s.store.GetChallenge(ctx, pre.pkg.ChallengeID, true)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return executionRows{}, registry.NewError(protocol.ErrCodeChallengeUnknown, "challenge not found in lock tx")
	}
	if err != nil {
		return executionRows{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "lock challenge", err)
	}
	if challenge.ConsumedAt != nil {
		return executionRows{}, registry.NewError(protocol.ErrCodeChallengeReplay, fmt.Sprintf("challenge %q already consumed", pre.pkg.ChallengeID))
	}
	request := pre.pkg.Request
	if challenge.Actor != request.Actor || challenge.TaskID != request.TaskID || challenge.RequestHash != pre.reqHash || challenge.Audience != request.Audience {
		return executionRows{}, registry.NewError(protocol.ErrCodeChallengeMismatch, "locked challenge mismatches request binding")
	}

	// Step 2: Acquire or insert business_keys placeholder BEFORE reading contexts/checkpoint.
	key := gatewaymodel.ActionKey{Actor: request.Actor, TaskID: request.TaskID, Action: request.Action, IdempotencyKey: request.IdempotencyKey}
	business, insertedPlaceholder, err := s.lockOrStartBusinessKey(ctx, key, pre.reqHash)
	if err != nil {
		return executionRows{}, err
	}
	existingStatus, existingResourceID := business.Status, business.ResourceID

	// Step 3: Shared lock trusted_contexts row IN PLACE until transaction end.
	trusted, err := s.store.LockTrustedContext(ctx, request.TaskID)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return executionRows{}, registry.NewError(protocol.ErrCodeContextStale, "trusted context row missing")
	}
	if err != nil {
		return executionRows{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "lock trusted context", err)
	}

	// Step 4: Shared lock catalog_prices row for productId.
	price, err := s.store.LockCatalogPrice(ctx, request.ProductID)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return executionRows{}, registry.NewError(protocol.ErrCodePriceUnavailable, fmt.Sprintf("catalog price missing for %q", request.ProductID))
	}
	if err != nil {
		return executionRows{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "lock catalog price", err)
	}
	if price.SupplierID != request.SupplierID || price.Currency != request.Currency {
		return executionRows{}, registry.NewError(protocol.ErrCodeTaskScopeMismatch, "catalog price supplier/currency mismatches request")
	}

	// Step 4b: For fresh order.create, lock referenced quote row IN PLACE prior to locking checkpoint.
	var lockedQuote QuotePayload
	quoteFound := false
	isFreshOrder := pre.pkg.Request.Action == protocol.ActionOrderCreate && !(existingStatus == BusinessKeyCompleted && existingResourceID != nil && *existingResourceID != "")
	if isFreshOrder {
		targetQuoteID := ""
		if pre.pkg.Request.QuoteID != nil {
			targetQuoteID = *pre.pkg.Request.QuoteID
		}
		var quoteErr error
		lockedQuote, quoteErr = s.store.GetQuote(ctx, targetQuoteID, true)
		if quoteErr == nil {
			quoteFound = true
		} else if !errors.Is(quoteErr, gatewaymodel.ErrNotFound) {
			return executionRows{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "lock referenced quote", quoteErr)
		}
	}

	return executionRows{
		challenge: challenge, key: key, business: business, insertedPlaceholder: insertedPlaceholder,
		trusted: trusted, price: price, quote: lockedQuote, isFreshOrder: isFreshOrder, quoteFound: quoteFound,
	}, nil
}

// prepareExecutionDecision samples freshness only after every lock is acquired.
func (s *Service) prepareExecutionDecision(ctx context.Context, reqID string, pre *precheckResult, rows executionRows, attempt int) (executionDecision, error) {
	// Post-lock explicit clock_timestamp() query and monotonic probe freshness verification.
	dbClockSec, err := s.store.ClockEpochSeconds(ctx)
	if err != nil {
		return executionDecision{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "query clock_timestamp()", err)
	}
	decisionTime := time.Now().UTC()
	decisionSec := dbClockSec
	if s.cfg.NowFn != nil {
		decisionTime = s.cfg.NowFn().UTC()
		decisionSec = decisionTime.Unix()
	}
	decisionAtNs := decisionTime.UnixNano()

	fresh, err := s.cfg.State.CheckFresh(ctx, pre.view)
	if err != nil {
		return executionDecision{}, err
	}
	var probe ledger.ProbeLease
	if fresh.FabricProbe != nil {
		probe = *fresh.FabricProbe
	}
	blockNo, blockHash := fabricCoords(pre.view)

	effectiveDeadline := pre.effectiveExpiry
	if rows.trusted.AccessDeadline < effectiveDeadline {
		effectiveDeadline = rows.trusted.AccessDeadline
	}

	// Transient/staleness failures abort via rollback without consuming the challenge or writing DENY.
	if decisionSec >= rows.challenge.ExpiresAt {
		return executionDecision{}, registry.NewError(protocol.ErrCodeChallengeExpired, fmt.Sprintf("challenge expired at %d (decisionAt=%d)", rows.challenge.ExpiresAt, decisionSec))
	}
	if rows.trusted.ObservedAt > decisionSec || decisionSec >= rows.trusted.AccessDeadline {
		return executionDecision{}, registry.NewError(protocol.ErrCodeContextStale, fmt.Sprintf("trusted context stale/expired at %d (decisionAt=%d)", rows.trusted.AccessDeadline, decisionSec))
	}

	decID := "urn:grad:decision:" + protocol.NewUUID()
	var fabric *FabricCheckpoint
	var central *CentralCheckpoint
	if pre.view.StateSource == ledger.SourceCentralized {
		central = &CentralCheckpoint{Revision: centralRevision(pre.view), StateReadAt: centralReadAt(pre.view)}
	} else {
		fabric = &FabricCheckpoint{
			BlockNumber:         blockNo,
			BlockHash:           blockHash,
			ProbeTxID:           probe.TxID,
			ProbeBlock:          int64(probe.ProbeBlock),
			ProbeSentAt:         probe.SentAt.Unix(),
			ProbeDeadline:       probe.Deadline.Unix(),
			ProbeSentAtNs:       probeTimeNs(pre.view, probe.SentAt),
			ProbeDeadlineNs:     probeTimeNs(pre.view, probe.Deadline),
			ProbeSentMonoNs:     probe.SentMonoNs,
			ProbeDeadlineMonoNs: probe.DeadlineMonoNs,
		}
	}
	return executionDecision{
		record: DecisionRecord{FabricCheckpoint: fabric, CentralCheckpoint: central,
			StateSource:           pre.view.StateSource,
			StateRechecks:         attempt,
			DeploymentID:          s.cfg.DeploymentID,
			DecisionID:            decID,
			RequestID:             reqID,
			ChallengeID:           pre.pkg.ChallengeID,
			Actor:                 pre.pkg.Request.Actor,
			TaskID:                pre.pkg.Request.TaskID,
			Action:                pre.pkg.Request.Action,
			IdempotencyKey:        pre.pkg.Request.IdempotencyKey,
			ProbeCheckedMonoNs:    checkedProbe(pre.view, probe),
			DecisionAt:            decisionSec,
			DecisionAtNs:          &decisionAtNs,
			RootDID:               pre.rootDID,
			RootKeyVersion:        pre.rootKeyVersion,
			DomainID:              pre.domainID,
			CertificationID:       pre.certID,
			CertificationDigest:   pre.certDigest,
			DomainRevision:        pre.domainRevision,
			IdentityIssuer:        pre.identityIssuer,
			PolicyDigest:          s.cfg.Policy.Digest(),
			ContextVersion:        rows.trusted.ContextVersion,
			ContextRiskLevel:      rows.trusted.RiskLevel,
			ContextObservedAt:     rows.trusted.ObservedAt,
			ContextAccessDeadline: rows.trusted.AccessDeadline,
			EffectiveDeadline:     effectiveDeadline,
			GrantPath:             pre.grantPath,
		},
		timing: DecisionTiming{
			DecisionID:          decID,
			RequestID:           reqID,
			ChallengeID:         pre.pkg.ChallengeID,
			Action:              pre.pkg.Request.Action,
			StateSource:         pre.view.StateSource,
			BlockNumber:         blockNo,
			BlockHash:           blockHash,
			ProbeTxID:           probe.TxID,
			ProbeBlock:          int64(probe.ProbeBlock),
			ProbeSentAt:         probe.SentAt.UTC(),
			ProbeDeadline:       probe.Deadline.UTC(),
			ProbeSentMonoNs:     probe.SentMonoNs,
			ProbeDeadlineMonoNs: probe.DeadlineMonoNs,
			ProbeCheckedMonoNs:  probe.CheckedMonoNs,
			DecisionAtSec:       decisionSec,
			DecisionAt:          decisionTime},
	}, nil
}

// validateExecutionBounds checks verified-holder hard constraints before evaluating OPA.
func validateExecutionBounds(pre *precheckResult, rows executionRows, decisionSec int64) *rejectedExecution {
	task := pre.view.Snapshot.Tasks[pre.pkg.Request.TaskID]
	if decisionSec >= task.Interval.EXP {
		taskIDCopy := task.ID
		return deny(protocol.ErrCodeTaskInactive, fmt.Sprintf("task %q reached deadline %d (decisionAt=%d)", task.ID, task.Interval.EXP, decisionSec), &taskIDCopy)
	}
	for _, g := range pre.verified.Grants {
		if decisionSec >= g.Claims.EXP {
			gid := g.Claims.ID
			return deny(protocol.ErrCodeGrantExpired, fmt.Sprintf("grant %q expired at %d (decisionAt=%d)", gid, g.Claims.EXP, decisionSec), &gid)
		}
	}
	if decisionSec >= pre.verified.LeafCredential.Claims.EXP {
		cid := pre.verified.LeafCredential.Claims.ID
		return deny(protocol.ErrCodeCredentialStatusInvalid, fmt.Sprintf("leaf credential %q expired at %d (decisionAt=%d)", cid, pre.verified.LeafCredential.Claims.EXP, decisionSec), &cid)
	}
	for _, cid := range slices.Sorted(maps.Keys(pre.verified.AncestorCreds)) {
		anc := pre.verified.AncestorCreds[cid]
		if decisionSec >= anc.Claims.EXP {
			idCopy := cid
			return deny(protocol.ErrCodeCredentialStatusInvalid, fmt.Sprintf("ancestor credential %q expired at %d (decisionAt=%d)", cid, anc.Claims.EXP, decisionSec), &idCopy)
		}
	}
	for _, issuer := range slices.Sorted(maps.Keys(pre.verified.TrustPathCerts)) {
		cert := pre.verified.TrustPathCerts[issuer]
		if decisionSec >= cert.EXP {
			idCopy := cert.ID
			return deny(protocol.ErrCodeDomainCertificationInvalid, fmt.Sprintf("domain certification %q expired at %d (decisionAt=%d)", cert.ID, cert.EXP, decisionSec), &idCopy)
		}
	}

	if rows.isFreshOrder {
		req := pre.pkg.Request
		var failedQ string
		if req.QuoteID != nil {
			failedQ = *req.QuoteID
		}
		if !rows.quoteFound || rows.quote.TaskID != req.TaskID || rows.quote.Actor != req.Actor ||
			rows.quote.SupplierID != req.SupplierID || rows.quote.ProductID != req.ProductID ||
			rows.quote.Quantity != req.Quantity || rows.quote.Currency != req.Currency {
			return deny(protocol.ErrCodeQuoteScopeMismatch, fmt.Sprintf("quote %q missing or scope mismatches actor/task/product/quantity/currency", failedQ), &failedQ)
		}
		if decisionSec >= rows.quote.ValidUntil {
			return deny(protocol.ErrCodeQuoteExpired, fmt.Sprintf("quote %q expired at %d (decisionAt=%d)", rows.quote.QuoteID, rows.quote.ValidUntil, decisionSec), &rows.quote.QuoteID)
		}
		if req.AmountMinor != rows.quote.TotalAmountMinor {
			return deny(protocol.ErrCodeAmountMismatch, fmt.Sprintf("request amountMinor %d != quote %q totalAmountMinor %d", req.AmountMinor, rows.quote.QuoteID, rows.quote.TotalAmountMinor), &rows.quote.QuoteID)
		}
		if req.AmountMinor > pre.verified.MinMaxAmountMinor {
			leafID := pre.verified.Grants[len(pre.verified.Grants)-1].Claims.ID
			return deny(protocol.ErrCodeAmountLimitExceeded, fmt.Sprintf("order amountMinor %d exceeds grant path maxAmountMinor %d", req.AmountMinor, pre.verified.MinMaxAmountMinor), &leafID)
		}
	}

	return nil
}

func (s *Service) evaluateExecutionPolicy(ctx context.Context, pre *precheckResult, decision DecisionRecord) *rejectedExecution {
	authorityRole := pre.verified.RootAuthorityRole
	serviceRole := authorityRole
	if pre.pkg.Request.AuthorizationMode == protocol.ModeBuyerMandate {
		serviceRole = policy.SupplierServiceRole
	}
	var disclosedAttrs map[string]string
	for k, v := range pre.verified.LeafCredential.Disclosed {
		if k == "domain" || k == "role" {
			continue
		}
		if disclosedAttrs == nil {
			disclosedAttrs = make(map[string]string)
		}
		disclosedAttrs[k] = v
	}
	facts := policy.SupplierFacts{
		AuthorizationMode:   pre.pkg.Request.AuthorizationMode,
		BuyerDomain:         pre.pkg.Request.PrincipalDomain,
		AuthorityRole:       authorityRole,
		ServiceDID:          s.cfg.ServiceDID,
		ServiceRole:         serviceRole,
		Resource:            pre.pkg.Request.Resource,
		ProductID:           pre.pkg.Request.ProductID,
		Quantity:            pre.pkg.Request.Quantity,
		Action:              pre.pkg.Request.Action,
		AmountMinor:         pre.pkg.Request.AmountMinor,
		MaxPathAmountMinor:  pre.verified.MinMaxAmountMinor,
		NowUnix:             decision.DecisionAt,
		VerifiedCrypto:      true,
		TaskActive:          true,
		PathActive:          true,
		ContextFresh:        decision.DecisionAt < decision.ContextAccessDeadline,
		ContextRiskLevel:    decision.ContextRiskLevel,
		WithinTimeAndBounds: decision.DecisionAt < decision.EffectiveDeadline,
		Attributes:          disclosedAttrs,
	}
	policyDec, policyErr := s.cfg.Policy.EvaluateFacts(ctx, facts)
	if !policyDec.Allow || policyErr != nil {
		denyCode := policyDec.Code
		if denyCode == "" || denyCode == "OK" {
			denyCode = protocol.ErrCodePolicyDenied
		}
		return deny(denyCode, policyDec.Reason, nil)
	}

	return nil
}

func (s *Service) recordExecutionDenial(ctx context.Context, rows executionRows, record DecisionRecord, rejection rejectedExecution) error {
	if err := s.store.ConsumeChallenge(ctx, record.ChallengeID, record.DecisionID, record.DecisionAt); err != nil {
		return registry.WrapError(protocol.ErrCodeStateUnavailable, "consume challenge on deny", err)
	}
	if rows.insertedPlaceholder {
		if err := s.store.DiscardBusinessKey(ctx, rows.key); err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "cleanup placeholder business key on deny", err)
		}
	}
	record.Outcome, record.Code, record.Reason, record.FailedObjectID = DecisionDeny, rejection.code, rejection.reason, rejection.failedObject
	return s.store.InsertDecision(ctx, record)
}

func (s *Service) recordExecutionAllow(ctx context.Context, pre *precheckResult, rows executionRows, decision DecisionRecord) (ExecuteResponse, error) {
	decID, decisionSec := decision.DecisionID, decision.DecisionAt
	var (
		quotePayload      *QuotePayload
		orderPayload      *OrderPayload
		quoteIDPtr        *string
		orderIDPtr        *string
		createdResourceID string
	)
	switch pre.pkg.Request.Action {
	case protocol.ActionQuoteRead:
		var quote QuotePayload
		if rows.business.Status == BusinessKeyCompleted && rows.business.ResourceID != nil && *rows.business.ResourceID != "" {
			var qErr error
			quote, qErr = s.store.GetQuote(ctx, *rows.business.ResourceID, false)
			if qErr != nil {
				return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "scan idempotent existing quote", qErr)
			}
		} else {
			qty := pre.pkg.Request.Quantity
			if rows.price.UnitPriceMinor > 0 && qty > math.MaxInt64/rows.price.UnitPriceMinor {
				return ExecuteResponse{}, registry.NewError(protocol.ErrCodeInvalidSchema, "quote total amount overflow")
			}
			totalAmount := rows.price.UnitPriceMinor * qty
			validUntil := decisionSec + 300
			if pre.view.Snapshot.Tasks[pre.pkg.Request.TaskID].Interval.EXP < validUntil {
				validUntil = pre.view.Snapshot.Tasks[pre.pkg.Request.TaskID].Interval.EXP
			}
			quote = QuotePayload{
				QuoteID:          "urn:grad:quote:" + protocol.NewUUID(),
				TaskID:           pre.pkg.Request.TaskID,
				Actor:            pre.pkg.Request.Actor,
				SupplierID:       pre.pkg.Request.SupplierID,
				ProductID:        pre.pkg.Request.ProductID,
				Quantity:         qty,
				Currency:         rows.price.Currency,
				UnitPriceMinor:   rows.price.UnitPriceMinor,
				TotalAmountMinor: totalAmount,
				IssuedAt:         decisionSec,
				ValidUntil:       validUntil,
			}
			if err := s.store.InsertQuote(ctx, quote, decID); err != nil {
				return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "insert quote", err)
			}
		}
		quotePayload = &quote
		createdResourceID = quote.QuoteID
		quoteIDCopy := quote.QuoteID
		quoteIDPtr = &quoteIDCopy
	case protocol.ActionOrderCreate:
		var order OrderPayload
		if rows.business.Status == BusinessKeyCompleted && rows.business.ResourceID != nil && *rows.business.ResourceID != "" {
			var oErr error
			order, oErr = s.store.GetOrder(ctx, *rows.business.ResourceID)
			if oErr != nil {
				return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "scan idempotent existing order", oErr)
			}
		} else {
			order = OrderPayload{
				OrderID:          "urn:grad:order:" + protocol.NewUUID(),
				QuoteID:          rows.quote.QuoteID,
				TaskID:           pre.pkg.Request.TaskID,
				Actor:            pre.pkg.Request.Actor,
				SupplierID:       pre.pkg.Request.SupplierID,
				ProductID:        pre.pkg.Request.ProductID,
				Quantity:         pre.pkg.Request.Quantity,
				Currency:         rows.quote.Currency,
				TotalAmountMinor: rows.quote.TotalAmountMinor,
				IdempotencyKey:   pre.pkg.Request.IdempotencyKey,
				Status:           OrderCreated,
				CreatedAt:        decisionSec,
			}
			if err := s.store.InsertOrder(ctx, order, decID); err != nil {
				return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "insert order", err)
			}
		}
		orderPayload = &order
		createdResourceID = order.OrderID
		orderIDCopy := order.OrderID
		orderIDPtr = &orderIDCopy
		qIDCopy := order.QuoteID
		quoteIDPtr = &qIDCopy
	}

	if err := s.store.ConsumeChallenge(ctx, pre.pkg.ChallengeID, decID, decisionSec); err != nil {
		return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "consume challenge on allow", err)
	}

	decision.Outcome, decision.Code = DecisionAllow, DecisionAllow
	decision.QuoteID, decision.OrderID = quoteIDPtr, orderIDPtr
	if err := s.store.InsertDecision(ctx, decision); err != nil {
		return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "insert allow decision", err)
	}

	if s.cfg.RecordWorkbenchEvidence {
		if err := s.recordWorkbenchProof(ctx, pre, decID); err != nil {
			return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "record allow evidence", err)
		}
	}

	// Archive the original verified inputs atomically with the decision and order.
	evidenceJSON, err := json.Marshal(pre.pkg)
	if err != nil {
		return ExecuteResponse{}, err
	}
	docsJSON, err := json.Marshal(pre.verified.DIDDocuments)
	if err != nil {
		return ExecuteResponse{}, err
	}
	if err := s.store.InsertDecisionEvidence(ctx, decID, gatewaymodel.DecisionEvidence{
		PackageJSON: evidenceJSON, DIDDocuments: docsJSON, CheckedMonoNs: decision.ProbeCheckedMonoNs,
	}); err != nil {
		return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "insert decision_evidence", err)
	}

	if err := s.store.CompleteBusinessKey(ctx, rows.key, createdResourceID, decID); err != nil {
		return ExecuteResponse{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "finalize business key", err)
	}

	return ExecuteResponse{DecisionID: decID, Code: DecisionAllow, Quote: quotePayload, Order: orderPayload}, nil
}

func fabricCoords(view *ledger.StateSnapshot) (int64, string) {
	if view == nil || view.Fabric == nil {
		return 0, ""
	}
	return view.Fabric.BlockNumber, view.Fabric.BlockHash
}

func centralRevision(view *ledger.StateSnapshot) *int64 {
	if view == nil || view.StateSource != ledger.SourceCentralized || view.Centralized == nil {
		return nil
	}
	v := view.Centralized.Revision
	return &v
}

func centralReadAt(view *ledger.StateSnapshot) *time.Time {
	if view == nil || view.StateSource != ledger.SourceCentralized || view.Centralized == nil {
		return nil
	}
	v := view.Centralized.StateReadAt
	return &v
}

func checkedProbe(view *ledger.StateSnapshot, p ledger.ProbeLease) *int64 {
	if view.StateSource != ledger.SourceFabric {
		return nil
	}
	v := p.CheckedMonoNs
	return &v
}

func probeTimeNs(view *ledger.StateSnapshot, t time.Time) *int64 {
	if view.StateSource != ledger.SourceFabric || t.IsZero() {
		return nil
	}
	v := t.UTC().UnixNano()
	return &v
}
