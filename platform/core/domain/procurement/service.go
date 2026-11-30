package procurement

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"grad/platform/core/domain/auth"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	m "grad/platform/internal/workbenchmodel"
	preg "grad/protocol/registry"
)

// ServiceConfig binds the procurement coordinator to its deployment and the
// parties authorized to register tasks and control their delegations.
type ServiceConfig struct {
	Store          RunStore
	DeploymentID   string
	TaskCreatorDID string
	ResourceID     string
	ReadGrant      GrantReader
	DomainID       string
	DelegateDID    string
	Actors         map[string]GrantActor
	Recipients     map[string]GrantRecipient
	Management     *domreg.Service
	Grants         ProcurementGrants
	Wallet         *wallet.WalletContext
	Advisor        DraftAdvisor
	Delegator      DelegateRunner
	Peers          PeerClient
	Now            func() time.Time
	ReportFailure  m.RunFailureReporter
}

// Service owns buyer drafts, runs, grant controls, and procurement stage progression.
type Service struct {
	cfg ServiceConfig
}

// NewService constructs a procurement Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.Store == nil || cfg.DeploymentID == "" ||
		(cfg.DomainID != "A" && cfg.DomainID != "B" && cfg.DomainID != "C") {
		return nil, errors.New("procurement service requires database, deployment, and domainId (A/B/C)")
	}
	cfg.Actors = maps.Clone(cfg.Actors)
	cfg.Recipients = maps.Clone(cfg.Recipients)
	if cfg.Now == nil {
		if cfg.Grants != nil {
			cfg.Now = cfg.Grants.Now
		} else {
			cfg.Now = time.Now
		}
	}
	if cfg.DelegateDID == "" {
		if a1, ok := cfg.Recipients["A1"]; ok {
			cfg.DelegateDID = a1.DID
		}
	}
	return &Service{cfg: cfg}, nil
}

func (s *Service) deploymentID() string { return s.cfg.DeploymentID }
func (s *Service) now() time.Time       { return s.cfg.Now() }

func (s *Service) recipient(actor string) GrantRecipient {
	if r, ok := s.cfg.Recipients[actor]; ok {
		return r
	}
	if a, ok := s.cfg.Actors[actor]; ok {
		return GrantRecipient{DID: a.Signer.DID, CredentialID: a.Signer.CredentialID}
	}
	return GrantRecipient{}
}

func newObjectID() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ChatDraft invokes the configured DraftAdvisor and persists or updates the buyer's draft.
func (s *Service) ChatDraft(ctx context.Context, principal auth.Principal, message, draftID string) (string, Draft, error) {
	msg := strings.TrimSpace(message)
	if msg == "" || utf8.RuneCountInString(message) > MaxChatMessageLength {
		return "", Draft{}, preg.NewError(preg.ErrCodeInvalidSchema, "invalid message")
	}
	if s.cfg.Advisor == nil {
		return "", Draft{}, ErrUnavailable
	}
	var previous *Draft
	if draftID != "" {
		d, err := s.GetDraft(ctx, principal.SubjectID, draftID)
		if err != nil {
			return "", Draft{}, err
		}
		previous = &d
	}
	d, reply, err := s.cfg.Advisor.SuggestDraft(ctx, msg, previous)
	if err != nil {
		return "", Draft{}, err
	}
	if err := d.Validate(s.cfg.DelegateDID, s.now()); err != nil {
		return "", Draft{}, err
	}
	if previous == nil {
		d.DraftID, err = newObjectID()
		if err != nil {
			return "", Draft{}, err
		}
		d.Version = 1
		if err := s.cfg.Store.AddDraft(ctx, principal.SubjectID, d); err != nil {
			return "", Draft{}, err
		}
	} else {
		d.DraftID = previous.DraftID
		d.Version = previous.Version
		d, err = s.saveDraftRevision(ctx, principal.SubjectID, d)
		if err != nil {
			return "", Draft{}, err
		}
	}
	return reply, d, nil
}

// GetDraft reads an owner-scoped procurement draft.
func (s *Service) GetDraft(ctx context.Context, owner, draftID string) (Draft, error) {
	return s.cfg.Store.Draft(ctx, owner, draftID)
}

// UpdateDraft validates and saves an unconfirmed draft with optimistic version checking.
func (s *Service) UpdateDraft(ctx context.Context, owner string, draft Draft) (Draft, error) {
	if err := draft.Validate(s.cfg.DelegateDID, s.now()); err != nil {
		return Draft{}, err
	}
	return s.saveDraftRevision(ctx, owner, draft)
}

func (s *Service) saveDraftRevision(ctx context.Context, owner string, draft Draft) (Draft, error) {
	version := draft.Version
	draft.Version++
	updated, err := s.cfg.Store.UpdateDraft(ctx, owner, version, draft)
	if err != nil {
		return Draft{}, err
	}
	if !updated {
		if _, err := s.GetDraft(ctx, owner, draft.DraftID); err != nil {
			return Draft{}, err
		}
		return Draft{}, ErrDraftVersionConflict
	}
	return draft, nil
}

// ConfirmDraft atomically converts a version-matched draft into a persisted procurement Run,
// returning the existing Run idempotently on repeated confirmations of the same version.
func (s *Service) ConfirmDraft(ctx context.Context, owner, draftID string, version int64) (Run, error) {
	var out Run
	now := s.now()
	err := s.cfg.Store.Write(ctx, func(writeCtx context.Context) error {
		d, existing, err := s.cfg.Store.LockDraft(writeCtx, owner, draftID)
		if err != nil {
			return err
		}
		if version != d.Version {
			return ErrDraftVersionConflict
		}
		if existing != nil {
			out, err = s.cfg.Store.Run(writeCtx, owner, *existing)
			return err
		}
		if err := d.Validate(s.cfg.DelegateDID, now); err != nil {
			return err
		}
		runID, err := newObjectID()
		if err != nil {
			return err
		}
		run := Run{
			RunID:          runID,
			TaskID:         preg.Digest([]byte(s.deploymentID() + "/workbench/" + runID)),
			DraftID:        draftID,
			Stage:          StageTask,
			Status:         RunPending,
			ConfirmedAt:    now.Unix(),
			Task:           d,
			AllowedActions: []string{},
			Steps:          []RunStep{{Stage: StageTask, Status: RunPending, At: now.Unix()}},
			Traces:         []ToolTrace{},
		}
		if err := s.cfg.Store.AddRun(writeCtx, owner, run); err != nil {
			return err
		}
		out = run
		return nil
	})
	return out, err
}

// GetRunRecord returns the persisted Run record without remote B1 trace queries (used by evidence).
func (s *Service) GetRunRecord(ctx context.Context, owner, runID string) (Run, error) {
	return s.cfg.Store.Run(ctx, owner, runID)
}

// ListRuns lists all runs owned by owner in reverse chronological order.
func (s *Service) ListRuns(ctx context.Context, owner string) ([]Run, error) {
	runs, err := s.cfg.Store.Runs(ctx, owner)
	if err != nil {
		return nil, err
	}
	if runs == nil {
		runs = []Run{}
	}
	return runs, nil
}

// GetRun returns the owner-scoped Run enriched with local A1 tool traces and live B1 dispatch traces.
func (s *Service) GetRun(ctx context.Context, owner, runID string) (Run, error) {
	run, err := s.GetRunRecord(ctx, owner, runID)
	if err != nil {
		return Run{}, err
	}
	return s.addToolTraces(ctx, run)
}

func (s *Service) addToolTraces(ctx context.Context, run Run) (Run, error) {
	local, err := s.cfg.Store.Traces(ctx, run.RunID)
	if err != nil {
		return run, err
	}
	if run.Stage == StageDispatch && s.cfg.Peers != nil {
		readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		// Keep the last observed B1 traces available during a peer outage.
		if status, err := s.cfg.Peers.GetDispatch(readCtx, run.RunID); err == nil {
			run.Traces = status.Traces
		}
	}
	run.Traces = append(local, run.Traces...)
	return run, nil
}

// SuspendRun submits an idempotent SuspendGrant control for the run's G1 grant.
// It returns StateChanged if a concurrent attempt owns the run.
func (s *Service) SuspendRun(ctx context.Context, owner, runID, requestKey string) (Run, error) {
	return s.controlRun(ctx, owner, runID, requestKey, "SuspendGrant")
}

// ResumeRun submits an idempotent ResumeGrant control for the run's G1 grant.
// It returns StateChanged if a concurrent attempt owns the run.
func (s *Service) ResumeRun(ctx context.Context, owner, runID, requestKey string) (Run, error) {
	return s.controlRun(ctx, owner, runID, requestKey, "ResumeGrant")
}

func (s *Service) controlRun(ctx context.Context, owner, runID, requestKey, method string) (Run, error) {
	if requestKey == "" {
		return Run{}, preg.NewError(preg.ErrCodeInvalidSchema, "idempotency key required")
	}
	// Accept controls within the browser response budget, even if a short
	// repository operation or management preflight stalls.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var terminal bool
	run, err := s.withRun(ctx, owner, runID, false, func(ctx context.Context, run *Run) error {
		control, err := s.cfg.Store.Control(ctx, runID, requestKey)
		if errors.Is(err, ErrNotFound) {
			mutation, err := s.grantMutation(ctx, *run)
			if err != nil {
				return err
			}
			control = m.Control{RunKey: m.RunKey{Owner: owner, ID: runID}, Method: method, Key: requestKey, Input: mutation}
			if err := s.cfg.Store.AddControl(ctx, control); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if control.Method != method {
			return ErrDraftVersionConflict
		}
		mutation := control.Input
		key := "workbench/" + runID + "/control/" + preg.Digest([]byte(requestKey))
		op, err := s.submitControl(ctx, owner, key, method, mutation)
		if err != nil {
			return err
		}
		terminal = applyControlResult(run, method, mutation, op, s.now())
		return nil
	})
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Run{}, preg.NewError(preg.ErrCodeStateUnavailable, "run control deadline exceeded")
		}
		return Run{}, err
	}
	if terminal {
		if err := s.markControlTerminal(ctx, runID, requestKey); err != nil {
			return Run{}, err
		}
	}
	return run, nil
}

func (s *Service) grantMutation(ctx context.Context, run Run) (preg.Mutation, error) {
	id := run.GrantID("G1")
	g, err := s.readGrantFromLedger(ctx, id)
	if err != nil {
		return preg.Mutation{}, err
	}
	if g.Task != run.TaskID || g.Issuer != s.cfg.TaskCreatorDID {
		return preg.Mutation{}, preg.NewError(preg.ErrCodeBindingMismatch, "grant differs from current run")
	}
	return preg.Mutation{Bound: g.Bound, ID: g.ID, ExpectedRevision: g.Revision, ExpectedDigest: g.Digest}, nil
}

func (s *Service) readGrantFromLedger(ctx context.Context, grantID string) (preg.Grant, error) {
	if s.cfg.ReadGrant == nil {
		return preg.Grant{}, ErrUnavailable
	}
	return s.cfg.ReadGrant(ctx, grantID)
}

func (s *Service) submitControl(ctx context.Context, owner, key, method string, mutation preg.Mutation) (*domreg.OperationView, error) {
	if s.cfg.Management == nil {
		return nil, ErrUnavailable
	}
	u, ok := s.cfg.Actors["U"]
	if !ok || owner != u.Signer.DID || (method != "SuspendGrant" && method != "ResumeGrant") {
		return nil, preg.NewError(preg.ErrCodeBindingMismatch, "invalid workbench grant control")
	}
	return s.cfg.Management.Submit(ctx, u.Management, method, key, mutation)
}

var errRunBusy = preg.NewError(preg.ErrCodeStateChanged, "procurement run is busy")

// withRun attempts one claim. Background workers skip occupied runs, and
// synchronous controls expose the conflict without queuing a mutation.
func (s *Service) withRun(ctx context.Context, owner, id string, advance bool, fn func(context.Context, *Run) error) (Run, error) {
	const leaseDuration = 5 * time.Minute
	run, token, err := s.cfg.Store.ClaimRun(ctx, owner, id, advance, leaseDuration)
	if err != nil {
		return Run{}, err
	}
	if token == "" {
		return Run{}, errRunBusy
	}
	return s.runClaim(ctx, owner, token, run, leaseDuration, fn)
}

func (s *Service) runClaim(ctx context.Context, owner, token string, run Run, leaseDuration time.Duration, fn func(context.Context, *Run) error) (Run, error) {
	attempt, cancel := context.WithTimeout(ctx, leaseDuration-15*time.Second)
	defer cancel()
	err := fn(attempt, &run)
	if err == nil {
		err = s.cfg.Store.SaveRun(ctx, owner, token, run)
	}
	if err != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		return Run{}, errors.Join(err, s.cfg.Store.ReleaseRun(cleanup, owner, run.RunID, token))
	}
	return run, nil
}

func appendStep(run *Run, stage string, result StageResult, now time.Time) {
	step := RunStep{Stage: stage, Status: result.Status, Code: result.Code, GrantID: result.GrantID}
	if op := result.Operation; op != nil {
		step.OperationID = op.OperationID
		if preg.IsDigest(op.TxID) {
			step.TxID = op.TxID
		}
		if step.Status == "" {
			step.Status = op.Status
		}
		if op.ValidationCode != nil {
			step.ValidationCode = *op.ValidationCode
		}
		if op.FailureCode != nil {
			step.Code = *op.FailureCode
		}
	}
	if step.Status == "" {
		step.Status = RunPending
	}
	for i := len(run.Steps) - 1; i >= 0; i-- {
		previous := run.Steps[i]
		if previous.Stage == stage && previous.OperationID == step.OperationID {
			previous.At = 0
			if previous == step {
				return
			}
			break
		}
	}
	step.At = now.Unix()
	run.Steps = append(run.Steps, step)
}

func (s *Service) advanceRun(ctx context.Context, owner, id string) error {
	_, err := s.withRun(ctx, owner, id, true, func(ctx context.Context, run *Run) error {
		stage := run.Stage
		result, err := s.AdvanceStage(ctx, *run)
		if err != nil {
			s.cfg.ReportFailure.Report(ctx, id, stage, preg.ErrCodeStateUnavailable, err)
			result.Status = run.Status
			result.Code = preg.CodeOf(err)
			if result.Code == "" {
				result.Code = preg.ErrCodeStateUnavailable
			}
		}
		if result.Operation != nil && result.Status == "" {
			result.Status = result.Operation.Status
		}
		appendStep(run, stage, result, s.now())
		if result.Traces != nil {
			run.Traces = result.Traces
		}
		switch result.Status {
		case "CONFIRMED", "DELIVERED":
			switch stage {
			case StageTask:
				run.Stage = StageRoot
			case StageRoot:
				run.Stage = StageDelegation
			case StageDelegation:
				run.Stage = StageDispatch
				run.GrantRevision, run.GrantStatus = 1, preg.Active
				run.AllowedActions = []string{"suspend"}
			}
		case RunFailed, RunStopped, RunDenied, RunUnknown, RunDecided:
			run.Status = result.Status
		}
		return nil
	})
	if errors.Is(err, errRunBusy) {
		return nil
	}
	return err
}

// ProcessPending advances persisted runs and polls accepted grant controls.
func (s *Service) ProcessPending(ctx context.Context) error {
	keys, err := s.cfg.Store.PendingRuns(ctx)
	if err != nil {
		return err
	}
	var advanceErr error
	for _, k := range keys {
		if err := s.advanceRun(ctx, k.Owner, k.ID); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			advanceErr = errors.Join(advanceErr, fmt.Errorf("advance procurement run %s: %w", k.ID, err))
		}
	}
	return errors.Join(advanceErr, s.refreshControls(ctx))
}

func (s *Service) refreshControls(ctx context.Context) error {
	controls, err := s.cfg.Store.PendingControls(ctx)
	if err != nil {
		return err
	}
	for _, c := range controls {
		var terminal bool
		_, err := s.withRun(ctx, c.Owner, c.ID, false, func(ctx context.Context, run *Run) error {
			key := "workbench/" + c.ID + "/control/" + preg.Digest([]byte(c.Key))
			op, err := s.submitControl(ctx, c.Owner, key, c.Method, c.Input)
			if err != nil {
				return err
			}
			terminal = applyControlResult(run, c.Method, c.Input, op, s.now())
			return nil
		})
		if errors.Is(err, errRunBusy) {
			continue
		}
		if err != nil {
			return err
		}
		if terminal {
			if err := s.markControlTerminal(ctx, c.ID, c.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func applyControlResult(run *Run, method string, mutation preg.Mutation, op *domreg.OperationView, now time.Time) bool {
	appendStep(run, method, StageResult{Operation: op, GrantID: mutation.ID}, now)
	if op == nil || op.Status == RunPending {
		if mutation.ExpectedRevision >= run.GrantRevision {
			run.AllowedActions = []string{}
		}
		return false
	}
	if op.Status == "CONFIRMED" && mutation.ExpectedRevision >= run.GrantRevision {
		run.GrantRevision = mutation.ExpectedRevision + 1
		if method == "SuspendGrant" {
			run.GrantStatus = preg.Suspended
		} else {
			run.GrantStatus = preg.Active
		}
	}
	if run.GrantStatus == preg.Active {
		run.AllowedActions = []string{"suspend"}
	} else if run.GrantStatus == preg.Suspended {
		run.AllowedActions = []string{"resume"}
	}
	return true
}

func (s *Service) markControlTerminal(ctx context.Context, runID, key string) error {
	return s.cfg.Store.CompleteControl(ctx, runID, key)
}

// AdvanceStage executes one deterministic progression attempt for run's current stage.
func (s *Service) AdvanceStage(ctx context.Context, run Run) (StageResult, error) {

	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	now := s.now()
	if now.Unix() >= run.Task.ExpiresAt {
		if run.Stage == StageDispatch {
			return s.resumeExpiredDispatch(ctx, run, now)
		}
		return StageResult{Status: RunFailed, Code: preg.ErrCodeTaskInactive}, nil
	}
	switch run.Stage {
	case StageTask:
		return s.registerTask(ctx, run)
	case StageRoot:
		return s.obtainRoot(ctx, run)
	case StageDelegation:
		return s.issueG1(ctx, run)
	case StageDispatch:
		return s.delegateDispatch(ctx, run)
	default:
		return StageResult{Status: RunFailed, Code: preg.ErrCodeInvalidState}, nil
	}
}

func (s *Service) registerTask(ctx context.Context, run Run) (StageResult, error) {
	actor, ok := s.cfg.Actors["U"]
	if !ok || s.cfg.Management == nil {
		return StageResult{}, ErrUnavailable
	}
	spec := run.Task.TaskSpec()
	digest, err := spec.Digest()
	if err != nil {
		return StageResult{}, err
	}
	input := preg.Task{
		Bound:             preg.Bound{DeploymentID: s.deploymentID()},
		ID:                run.TaskID,
		Creator:           actor.Signer.DID,
		CreatorCredential: actor.Signer.CredentialID,
		CreatorKeyVersion: actor.Signer.KeyVersion,
		Domain:            s.cfg.DomainID,
		Mode:              run.Task.Mode,
		Resource:          s.cfg.ResourceID,
		Digest:            digest,
		Interval:          preg.Interval{NBF: run.ConfirmedAt - 5, EXP: run.Task.ExpiresAt},
	}
	op, err := s.cfg.Management.Submit(ctx, actor.Management, "RegisterTask", "workbench-task/"+run.RunID, input)
	return StageResult{Operation: op}, err
}

func rootRequest(run Run, buyer GrantRecipient) RootGrantRequest {
	return RootGrantRequest{
		GrantID:        run.GrantID("G0"),
		TaskID:         run.TaskID,
		Recipient:      buyer,
		TaskSpec:       run.Task.TaskSpec(),
		MaxAmountMinor: run.Task.MaxAmountMinor,
		Depth:          2,
	}
}

func (s *Service) obtainRoot(ctx context.Context, run Run) (StageResult, error) {
	req := rootRequest(run, s.recipient("U"))
	key := "workbench-root/" + req.TaskID
	var result RootGrantResponse
	var err error
	if run.Task.Mode == preg.RP {
		if s.cfg.Peers == nil {
			return StageResult{GrantID: req.GrantID}, ErrUnavailable
		}
		result, err = s.cfg.Peers.RequestRoot(ctx, req)
	} else {
		if s.cfg.Grants == nil {
			return StageResult{GrantID: req.GrantID}, ErrUnavailable
		}
		result.Operation, result.Delivery, err = s.cfg.Grants.IssueRoot(ctx, "PA", key, req)
	}
	step := StageResult{Operation: result.Operation, GrantID: req.GrantID}
	if err != nil {
		return stageError(step, err)
	}
	if result.Delivery == nil {
		if result.Operation == nil || result.Operation.Status != "FAILED" {
			step.Status = RunPending
		}
		return step, nil
	}
	bundle, receipt, err := s.cfg.Grants.Receive(ctx, req.Recipient, *result.Delivery)
	if err != nil {
		return stageError(step, err)
	}
	expectedIssuer := s.recipient("PA").DID
	if run.Task.Mode == preg.RP {
		expectedIssuer = s.recipient("C").DID
	}
	if bundle.Claims.TaskID != run.TaskID || bundle.Claims.AuthorizationMode != run.Task.Mode || bundle.Claims.Issuer != expectedIssuer {
		return stageError(step, preg.NewError(preg.ErrCodeBindingMismatch, "root receipt differs from confirmed task"))
	}
	if run.Task.Mode == preg.BM {
		err = s.cfg.Grants.MarkReceived(ctx, *result.Delivery, receipt)
	} else {
		err = s.cfg.Peers.AckRootReceipt(ctx, req.GrantID, receipt)
	}
	if err != nil {
		return stageError(step, err)
	}
	step.Status = "DELIVERED"
	return step, nil
}

func stageError(step StageResult, err error) (StageResult, error) {
	switch preg.CodeOf(err) {
	case preg.ErrCodeInvalidSchema, preg.ErrCodeBindingMismatch, preg.ErrCodeTaskInactive,
		preg.ErrCodeRootAuthorityInvalid, preg.ErrCodePurchasingAuthorityInvalid,
		preg.ErrCodeCredentialStatusInvalid, preg.ErrCodeMaterialInvalid, preg.ErrCodeDeliveryConflict:
		step.Status, step.Code = RunFailed, preg.CodeOf(err)
		return step, nil
	default:
		return step, err
	}
}

func (s *Service) localGrant(ctx context.Context, actor, grantID string) error {
	bundle, err := s.cfg.Grants.Load(ctx, s.recipient(actor), grantID)
	if err != nil {
		return err
	}
	return s.cfg.Wallet.AddGrantBundle(bundle)
}

func (s *Service) childOperation(ctx context.Context, runID, actor, grantID string) *domreg.OperationView {
	if s.cfg.Management == nil {
		return nil
	}
	a, ok := s.cfg.Actors[actor]
	if !ok {
		return nil
	}
	key := domreg.ChildGrantOperationKey(grantID)
	op, err := s.cfg.Management.Operation(ctx, a.Management, domreg.ManagementOperationID(s.deploymentID(), a.Management, "RegisterGrant", key))
	if err != nil && !preg.HasCode(err, preg.ErrCodeOperationUnknown) {
		s.cfg.ReportFailure.Report(ctx, runID, "read_child_operation", preg.ErrCodeStateUnavailable, err)
	}
	return op
}

func (s *Service) issueG1(ctx context.Context, run Run) (StageResult, error) {
	if s.cfg.Grants == nil {
		return StageResult{}, ErrUnavailable
	}
	id := run.GrantID("G1")
	step := StageResult{GrantID: id, Status: RunPending}
	recipient := s.recipient("A1")
	delivery, err := s.cfg.Grants.Published(ctx, recipient, id)
	if err != nil {
		step.Operation, delivery, err = s.cfg.Grants.ResumeChild(ctx, "U", id)
		if step.Operation != nil && step.Operation.Status == "FAILED" {
			step.Status = RunFailed
			return step, nil
		}
		if delivery == nil && (step.Operation != nil || !preg.HasCode(err, preg.ErrCodeMaterialNotSynced)) {
			if err != nil {
				return stageError(step, err)
			}
			return step, nil
		}
	}
	if delivery == nil {
		if err := s.localGrant(ctx, "U", run.GrantID("G0")); err != nil {
			return stageError(step, err)
		}
		_, err = s.cfg.Wallet.DelegateGrant(ctx, wallet.DelegateGrantInput{
			IssuerActor:       "U",
			SubjectActor:      "A1",
			ParentGrantID:     run.GrantID("G0"),
			GrantID:           id,
			TaskID:            run.TaskID,
			AuthorizationMode: run.Task.Mode,
			MaxAmountMinor:    run.Task.MaxAmountMinor,
			RemainingDepth:    1,
		})
		step.Operation = s.childOperation(ctx, run.RunID, "U", id)
		if step.Operation != nil && step.Operation.Status == "FAILED" {
			step.Status = RunFailed
			return step, nil
		}
		if err != nil {
			return stageError(step, err)
		}
		delivery, err = s.cfg.Grants.Published(ctx, recipient, id)
		if err != nil {
			return stageError(step, err)
		}
	}
	step.Operation = &delivery.Operation
	_, receipt, err := s.cfg.Grants.Receive(ctx, recipient, *delivery)
	if err != nil {
		return stageError(step, err)
	}
	if err := s.cfg.Grants.MarkReceived(ctx, *delivery, receipt); err != nil {
		return stageError(step, err)
	}
	step.Status = "DELIVERED"
	return step, nil
}

func (s *Service) delegateDispatch(ctx context.Context, run Run) (StageResult, error) {
	if s.cfg.Grants == nil {
		return StageResult{}, ErrUnavailable
	}
	id := run.GrantID("G2")
	step := StageResult{GrantID: id, Status: RunPending}
	recipient := s.recipient("B1")
	delivery, err := s.cfg.Grants.Published(ctx, recipient, id)
	if err != nil {
		step.Operation, delivery, err = s.cfg.Grants.ResumeChild(ctx, "A1", id)
		if step.Operation != nil && step.Operation.Status == "FAILED" {
			step.Status = RunFailed
			return step, nil
		}
		if delivery == nil && (step.Operation != nil || !preg.HasCode(err, preg.ErrCodeMaterialNotSynced)) {
			if err != nil {
				return stageError(step, err)
			}
			return step, nil
		}
	}
	if delivery == nil {
		if s.cfg.Delegator == nil {
			return step, ErrUnavailable
		}
		if err := s.localGrant(ctx, "A1", run.GrantID("G1")); err != nil {
			return stageError(step, err)
		}
		binding := wallet.ExecutionBinding{
			DeploymentID: s.deploymentID(),
			DomainID:     "A",
			Actor:        "A1",
			DID:          s.cfg.DelegateDID,
			TaskID:       run.TaskID,
			Mode:         run.Task.Mode,
			GrantID:      run.GrantID("G1"),
			Stage:        wallet.StageDelegate,
			SubjectDID:   recipient.DID,
			SubjectActor: "B1",
			ChildGrantID: id,
			RunID:        run.RunID,
			Verify: func(ctx context.Context, _ wallet.ExecutionBinding) error {
				return s.localGrant(ctx, "A1", run.GrantID("G1"))
			},
		}
		ops, err := wallet.NewBoundOperations(s.cfg.Wallet, binding)
		if err != nil {
			return stageError(step, err)
		}
		var traceErr error
		modelRun, runnerErr := s.cfg.Delegator.RunDelegate(ctx, ops, DelegateRunInput{
			RunID:          run.RunID,
			TaskID:         run.TaskID,
			Mode:           run.Task.Mode,
			ParentGrantID:  binding.GrantID,
			ChildGrantID:   id,
			RecipientDID:   recipient.DID,
			MaxAmountMinor: run.Task.MaxAmountMinor,
			OnToolTrace: func(trace ToolTrace) {
				if err := s.storeTrace(ctx, run.RunID, trace); err != nil {
					traceErr = err
				}
			},
		})
		s.cfg.ReportFailure.Report(ctx, run.RunID, "delegate_model", "MODEL_REQUEST_FAILED", runnerErr)
		if err := s.storeModelRun(ctx, run.RunID, modelRun); err != nil {
			return step, err
		}
		if traceErr != nil {
			return step, traceErr
		}
		step.Operation = s.childOperation(ctx, run.RunID, "A1", id)
		if step.Operation != nil && step.Operation.Status == "FAILED" {
			step.Status = RunFailed
			return step, nil
		}
		delivery, err = s.cfg.Grants.Published(ctx, recipient, id)
		if err != nil {
			if !preg.HasCode(err, preg.ErrCodeMaterialNotSynced) {
				s.cfg.ReportFailure.Report(ctx, run.RunID, "read_child_delivery", preg.ErrCodeStateUnavailable, err)
			}
			if step.Operation == nil && runnerErr == nil {
				step.Status = RunStopped
			}
			if runnerErr != nil {
				step.Code = "MODEL_REQUEST_FAILED"
			}
			return step, nil
		}
	}
	if s.cfg.Peers == nil {
		return step, ErrUnavailable
	}
	var result DispatchStatusView
	if delivery.Operation.Delivered {
		result, err = s.cfg.Peers.GetDispatch(ctx, run.RunID)
	} else {
		wire := DispatchRequest{
			Run:      DispatchRun{RunID: run.RunID, TaskID: run.TaskID, Task: run.Task},
			Delivery: *delivery,
		}
		result, err = s.cfg.Peers.SubmitDispatch(ctx, wire)
	}
	if err != nil {
		step.Operation = &delivery.Operation
		if preg.HasCode(err, preg.ErrCodeTaskInactive) {
			// Let the expiry path check for an existing acceptance after an overlapping POST.
			return step, err
		}
		return stageError(step, err)
	}
	return s.applyDispatchReceipt(ctx, step, *delivery, result)
}

func (s *Service) resumeExpiredDispatch(ctx context.Context, run Run, now time.Time) (StageResult, error) {
	step := StageResult{GrantID: run.GrantID("G2"), Status: run.Status}
	if s.cfg.Peers == nil {
		return step, ErrUnavailable
	}
	result, err := s.cfg.Peers.GetDispatch(ctx, run.RunID)
	if err != nil {
		// Allow both domains' clock error before treating absence as final.
		if run.Status != RunUnknown && (errors.Is(err, ErrNotFound) || preg.HasCode(err, "NOT_FOUND")) &&
			!now.Before(time.Unix(run.Task.ExpiresAt, 0).Add(2*preg.ClockError)) {
			step.Status, step.Code = RunFailed, preg.ErrCodeTaskInactive
			return step, nil
		}
		return step, err
	}
	delivery, err := s.cfg.Grants.Published(ctx, s.recipient("B1"), step.GrantID)
	if err != nil {
		return step, err
	}
	return s.applyDispatchReceipt(ctx, step, *delivery, result)
}

func (s *Service) applyDispatchReceipt(ctx context.Context, step StageResult, delivery GrantDelivery, result DispatchStatusView) (StageResult, error) {
	step.Operation = &delivery.Operation
	if result.Receipt != delivery.Digest {
		return stageError(step, preg.NewError(preg.ErrCodeBindingMismatch, "dispatch receipt differs from delivery"))
	}
	if !delivery.Operation.Delivered {
		if err := s.cfg.Grants.MarkReceived(ctx, delivery, result.Receipt); err != nil {
			return stageError(step, err)
		}
	}
	step.Status, step.Code = result.Status, result.Code
	step.Traces = result.Traces
	return step, nil
}

func (s *Service) storeTrace(ctx context.Context, runID string, trace ToolTrace) error {
	return s.cfg.Store.AddTrace(ctx, runID, m.BoundedTrace(trace))
}

func (s *Service) storeModelRun(ctx context.Context, runID string, result ModelRunResult) error {
	if len(result.ResponseModels) == 0 {
		return nil
	}
	return s.storeTrace(ctx, runID, ToolTrace{
		ToolName:   "model_result",
		Step:       result.Steps,
		DurationMs: result.TotalDurationMs,
		Output: map[string]any{
			"provider":       result.Provider,
			"requestedModel": result.RequestedModel,
			"responseModel":  result.ResponseModels[len(result.ResponseModels)-1],
		},
	})
}

// --- Domain C operations ---
