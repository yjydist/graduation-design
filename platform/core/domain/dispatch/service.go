package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/internal/walletmodel"
	m "grad/platform/internal/workbenchmodel"
	preg "grad/protocol/registry"
)

// DispatchConfig configures the Domain B dispatch & execution coordinator.
type DispatchConfig struct {
	Store         DispatchStore
	DeploymentID  string
	DomainID      string
	DelegateDID   string
	ActorB1       GrantRecipient
	Grants        *domreg.GrantOperations
	Wallet        *wallet.WalletContext
	Executor      ExecuteRunner
	Peers         ContextProvider
	Now           func() time.Time
	ReportFailure m.RunFailureReporter
}

// DispatchService owns Domain B's dispatch acceptance, persisted execution queue,
// bound quote/order invocations, order-intent recovery, and probe operations.
type DispatchService struct {
	cfg DispatchConfig
}

// NewDispatchService constructs a DispatchService for Domain B.
func NewDispatchService(cfg DispatchConfig) (*DispatchService, error) {
	if cfg.Store == nil || cfg.DeploymentID == "" {
		return nil, errors.New("dispatch service requires database and deployment")
	}
	if cfg.DomainID == "" {
		cfg.DomainID = "B"
	}
	if cfg.Now == nil {
		if cfg.Grants != nil {
			cfg.Now = cfg.Grants.Now
		} else {
			cfg.Now = time.Now
		}
	}
	return &DispatchService{cfg: cfg}, nil
}

func (s *DispatchService) deploymentID() string { return s.cfg.DeploymentID }
func (s *DispatchService) now() time.Time       { return s.cfg.Now() }

// ValidDispatchID verifies that run.RunID is a 64-hex digest and run.TaskID matches the
// deterministic workbench task derivation for deployment.
func ValidDispatchID(deployment string, run Run) bool {
	return preg.IsDigest(run.RunID) && run.TaskID == preg.Digest([]byte(deployment+"/workbench/"+run.RunID))
}

// AcceptDispatch verifies the delivered G2 grant against the confirmed run, persists the
// dispatch entry prior to task expiry, and returns replayed=true when an identical dispatch
// was already accepted.
func (s *DispatchService) AcceptDispatch(ctx context.Context, req DispatchRequest) (DispatchStatusView, bool, error) {
	run := Run{RunID: req.Run.RunID, TaskID: req.Run.TaskID, Task: req.Run.Task}
	if !ValidDispatchID(s.deploymentID(), run) || req.Delivery.Package.GrantID != run.GrantID("G2") ||
		run.Task.DelegateDID != s.cfg.DelegateDID {
		return DispatchStatusView{}, false, preg.NewError(preg.ErrCodeBindingMismatch, "dispatch binding rejected")
	}
	if view, found, err := s.checkDispatchReplay(ctx, run, req.Delivery.Digest); found || err != nil {
		return view, found, err
	}
	if s.cfg.Grants == nil {
		return DispatchStatusView{}, false, ErrUnavailable
	}
	bundle, receipt, err := s.cfg.Grants.Receive(ctx, s.cfg.ActorB1, req.Delivery)
	if err != nil {
		return DispatchStatusView{}, false, err
	}
	claims := bundle.Claims
	spec := run.Task.TaskSpec()
	digest, err := spec.Digest()
	otherDigest, otherErr := bundle.TaskSpec.Digest()
	if err != nil || otherErr != nil || digest != otherDigest || claims.Issuer != s.cfg.DelegateDID ||
		claims.TaskID != run.TaskID || claims.AuthorizationMode != run.Task.Mode || claims.ParentID == nil ||
		*claims.ParentID != run.GrantID("G1") || claims.RootID != run.GrantID("G0") ||
		claims.MaxAmountMinor > run.Task.MaxAmountMinor || claims.EXP > run.Task.ExpiresAt {
		return DispatchStatusView{}, false, preg.NewError(preg.ErrCodeBindingMismatch, "dispatch does not match delivered G2")
	}
	pending := DispatchStatusView{Receipt: receipt, Status: RunPending}
	created, err := s.cfg.Store.AddDispatch(ctx, run, pending)
	if err != nil {
		return DispatchStatusView{}, false, err
	}
	if !created {
		if view, found, err := s.checkDispatchReplay(ctx, run, req.Delivery.Digest); found || err != nil {
			return view, found, err
		}
		return DispatchStatusView{}, false, preg.NewError(preg.ErrCodeTaskInactive, "dispatch deadline passed")
	}
	return pending, false, nil
}

func (s *DispatchService) checkDispatchReplay(ctx context.Context, run Run, receipt string) (DispatchStatusView, bool, error) {
	existing, result, err := s.cfg.Store.Dispatch(ctx, run.RunID)
	if errors.Is(err, ErrNotFound) {
		return DispatchStatusView{}, false, nil
	}
	if err != nil {
		return DispatchStatusView{}, false, err
	}
	if existing.TaskID != run.TaskID || existing.Task != run.Task || result.Receipt != receipt {
		return DispatchStatusView{}, false, preg.NewError(preg.ErrCodeBindingMismatch, "dispatch differs from original binding")
	}
	traces, err := s.ExecutionTraces(ctx, run.RunID)
	if err != nil {
		return DispatchStatusView{}, false, err
	}
	result.Traces = traces
	return result, true, nil
}

// GetDispatchStatus reads Domain B's persisted dispatch projection and bounded execution traces.
func (s *DispatchService) GetDispatchStatus(ctx context.Context, runID string) (DispatchStatusView, error) {
	if !preg.IsDigest(runID) {
		return DispatchStatusView{}, preg.NewError(preg.ErrCodeInvalidSchema, "invalid workbench run ID")
	}
	_, result, err := s.cfg.Store.Dispatch(ctx, runID)
	if errors.Is(err, ErrNotFound) {
		return DispatchStatusView{}, ErrNotFound
	}
	if err != nil {
		return DispatchStatusView{}, err
	}
	traces, err := s.ExecutionTraces(ctx, runID)
	if err != nil {
		return DispatchStatusView{}, err
	}
	result.Traces = traces
	return result, nil
}

// ProcessPending advances up to 50 pending or unknown dispatches in fair next_attempt_at order.
func (s *DispatchService) ProcessPending(ctx context.Context) error {
	ids, err := s.cfg.Store.PendingDispatches(ctx)
	if err != nil {
		return err
	}
	var dispatchErr error
	for _, id := range ids {
		if err := s.executeDispatch(ctx, id); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			dispatchErr = errors.Join(dispatchErr, err)
		}
	}
	return dispatchErr
}

const dispatchLeaseDuration = 4 * time.Minute

func (s *DispatchService) executeDispatch(ctx context.Context, id string) error {
	claim, err := s.cfg.Store.ClaimDispatch(ctx, id, true, dispatchLeaseDuration)
	if err != nil || claim.Token == "" {
		return err
	}
	attempt, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	outcome := s.executeB1(attempt, claim.Run)
	claim.View.Status, claim.View.Code = outcome.Status, outcome.Code
	claim.View.Traces = nil
	err = s.cfg.Store.SaveDispatch(ctx, id, claim.Token, claim.View)
	if err != nil {
		return s.releaseClaim(ctx, id, claim.Token, err)
	}
	return nil
}

func (s *DispatchService) releaseClaim(ctx context.Context, id, token string, workErr error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return errors.Join(workErr, s.cfg.Store.ReleaseDispatch(cleanup, id, token))
}

func (s *DispatchService) b1Binding(run Run, scope string, verify func(context.Context, wallet.ExecutionBinding) error) wallet.ExecutionBinding {
	return wallet.ExecutionBinding{
		DeploymentID: s.deploymentID(),
		DomainID:     s.cfg.DomainID,
		Actor:        "B1",
		DID:          s.cfg.ActorB1.DID,
		TaskID:       run.TaskID,
		Mode:         run.Task.Mode,
		GrantID:      run.GrantID("G2"),
		Stage:        wallet.StageExecute,
		ProductID:    run.Task.ProductID,
		Quantity:     run.Task.Quantity,
		RunID:        scope,
		Verify:       verify,
	}
}

func (s *DispatchService) localGrant(ctx context.Context, grantID string) error {
	bundle, err := s.cfg.Grants.Load(ctx, s.cfg.ActorB1, grantID)
	if err != nil {
		return err
	}
	return s.cfg.Wallet.AddGrantBundle(bundle)
}

func (s *DispatchService) loadB1(ctx context.Context, run Run, ensureContext bool) (*wallet.BoundOperations, error) {
	if s.cfg.Grants == nil || s.cfg.Wallet == nil {
		return nil, preg.NewError(preg.ErrCodeMaterialNotSynced, "grant operations or wallet unavailable")
	}
	bundle, err := s.cfg.Grants.LoadRetained(ctx, s.cfg.ActorB1, run.GrantID("G2"))
	if err != nil {
		return nil, err
	}
	if err := s.cfg.Wallet.AddGrantBundle(bundle); err != nil {
		return nil, err
	}
	return wallet.NewBoundOperations(s.cfg.Wallet, s.b1Binding(run, run.RunID, func(ctx context.Context, _ wallet.ExecutionBinding) error {
		if err := s.localGrant(ctx, run.GrantID("G2")); err != nil {
			return err
		}
		if ensureContext && s.cfg.Peers != nil {
			return s.cfg.Peers.EnsureContext(ctx, run.TaskID)
		}
		return nil
	}))
}

// ExecutionOutcome is the business disposition of a bound execution attempt.
type ExecutionOutcome struct {
	Status string
	Code   string
}

func (s *DispatchService) executeB1(ctx context.Context, run Run) ExecutionOutcome {
	// Recover an existing intent before considering a new model invocation.
	ops, err := s.loadB1(ctx, run, false)
	if err != nil {
		s.cfg.ReportFailure.Report(ctx, run.RunID, "load_execution_grant", preg.ErrCodeStateUnavailable, err)
		return ExecutionOutcome{Status: RunPending, Code: statusCode(err)}
	}
	if outcome := s.orderIntentWithOps(ctx, run, ops); outcome.Status != "" {
		return outcome
	}
	if s.now().Unix() >= run.Task.ExpiresAt {
		return ExecutionOutcome{Status: RunFailed, Code: preg.ErrCodeTaskInactive}
	}
	if err := s.localGrant(ctx, run.GrantID("G2")); err != nil {
		if code := preg.CodeOf(err); code == preg.ErrCodeGrantInactive || code == preg.ErrCodeAncestorInactive {
			return ExecutionOutcome{Status: RunFailed, Code: code}
		}
		s.cfg.ReportFailure.Report(ctx, run.RunID, "check_execution_grant", preg.ErrCodeStateUnavailable, err)
		return ExecutionOutcome{Status: RunPending, Code: statusCode(err)}
	}
	if s.cfg.Peers != nil {
		if err := s.cfg.Peers.EnsureContext(ctx, run.TaskID); err != nil {
			s.cfg.ReportFailure.Report(ctx, run.RunID, "refresh_supplier_context", preg.ErrCodeStateUnavailable, err)
			return ExecutionOutcome{Status: RunPending, Code: statusCode(err)}
		}
	}
	if s.cfg.Executor == nil {
		return ExecutionOutcome{Status: RunPending, Code: preg.ErrCodeStateUnavailable}
	}
	var traceErr error
	res, modelErr := s.cfg.Executor.RunExecute(ctx, ops, ExecuteRunInput{
		RunID:          run.RunID,
		TaskID:         run.TaskID,
		Mode:           run.Task.Mode,
		GrantID:        run.GrantID("G2"),
		ProductID:      run.Task.ProductID,
		Quantity:       run.Task.Quantity,
		MaxAmountMinor: run.Task.MaxAmountMinor,
		OrderKey:       ops.OrderKey(),
		OnToolTrace: func(trace ToolTrace) {
			if err := s.StoreTrace(ctx, run.RunID, trace); err != nil {
				traceErr = err
			}
		},
	})
	s.cfg.ReportFailure.Report(ctx, run.RunID, "execute_model", "MODEL_REQUEST_FAILED", modelErr)
	if err := errors.Join(s.storeModelRun(ctx, run.RunID, res), traceErr); err != nil {
		s.cfg.ReportFailure.Report(ctx, run.RunID, "store_execution_trace", preg.ErrCodeStateUnavailable, err)
		return ExecutionOutcome{Status: RunPending, Code: preg.ErrCodeStateUnavailable}
	}
	if outcome := s.orderIntentWithOps(ctx, run, ops); outcome.Status != "" {
		return outcome
	}
	// A denied quote can be final even though the wallet has no order intent.
	if quote, denied := ops.QuoteDenial(); denied {
		code := quote.ErrorCode
		if code != "" && code != preg.ErrCodeStateUnavailable && code != preg.ErrCodeStateStale && code != preg.ErrCodeContextStale {
			return ExecutionOutcome{Status: RunDenied, Code: code}
		}
		return ExecutionOutcome{Status: RunPending, Code: code}
	}
	if modelErr != nil {
		return ExecutionOutcome{Status: RunPending, Code: "MODEL_REQUEST_FAILED"}
	}
	return ExecutionOutcome{Status: RunStopped, Code: ""}
}

// InvokeBoundQuote executes request_quote under the run's server-owned B1 binding.
func (s *DispatchService) InvokeBoundQuote(ctx context.Context, runID string, input wallet.RequestQuoteInput) (wallet.RequestQuoteOutput, error) {
	return invokeBoundOperation(s, ctx, runID, "request_quote", (*wallet.BoundOperations).RequestQuote, input)
}

// InvokeBoundOrder executes create_order under the run's server-owned B1 binding.
func (s *DispatchService) InvokeBoundOrder(ctx context.Context, runID string, input wallet.CreateOrderInput) (wallet.CreateOrderOutput, error) {
	return invokeBoundOperation(s, ctx, runID, "create_order", (*wallet.BoundOperations).CreateOrder, input)
}

func invokeBoundOperation[In, Out any](
	s *DispatchService,
	ctx context.Context,
	runID string,
	tool string,
	invoke func(*wallet.BoundOperations, context.Context, In) (Out, error),
	input In,
) (Out, error) {
	var zero Out
	if !preg.IsDigest(runID) {
		return zero, preg.NewError(preg.ErrCodeInvalidSchema, "invalid workbench run ID")
	}
	claim, err := s.cfg.Store.ClaimDispatch(ctx, runID, false, dispatchLeaseDuration)
	if err != nil {
		return zero, err
	}
	if claim.Token == "" {
		return zero, preg.NewError(preg.ErrCodeStateChanged, "dispatch is executing")
	}
	attempt, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	out, err := invokeClaimedOperation(s, attempt, claim, tool, invoke, input)
	if err := s.releaseClaim(ctx, runID, claim.Token, err); err != nil {
		return zero, err
	}
	return out, nil
}

func invokeClaimedOperation[In, Out any](s *DispatchService, ctx context.Context, claim m.DispatchClaim, tool string,
	invoke func(*wallet.BoundOperations, context.Context, In) (Out, error), input In) (Out, error) {
	var zero Out
	status, run := claim.View.Status, claim.Run
	runID := run.RunID
	if status != RunPending && status != RunDecided {
		return zero, preg.NewError(preg.ErrCodeInvalidState, "dispatch is outside its execution stage")
	}
	ops, err := s.loadB1(ctx, run, true)
	if err != nil {
		return zero, err
	}
	out, err := invoke(ops, ctx, input)
	trace := ToolTrace{ToolName: tool, IsError: err != nil}
	if err != nil {
		trace.Output = map[string]any{"code": statusCode(err)}
	} else {
		raw, marshalErr := json.Marshal(out)
		if marshalErr != nil {
			return zero, marshalErr
		}
		if decodeErr := json.Unmarshal(raw, &trace.Output); decodeErr != nil {
			return zero, decodeErr
		}
	}
	if traceErr := s.StoreTrace(ctx, runID, trace); traceErr != nil {
		return zero, traceErr
	}
	return out, err
}

func (s *DispatchService) orderIntentWithOps(ctx context.Context, run Run, ops *wallet.BoundOperations) ExecutionOutcome {
	action, found, err := ops.OrderIntent(ctx)
	if err != nil {
		s.cfg.ReportFailure.Report(ctx, run.RunID, "read_order_intent", preg.ErrCodeStateUnavailable, err)
		return ExecutionOutcome{Status: RunPending, Code: preg.ErrCodeStateUnavailable}
	}
	if !found {
		return ExecutionOutcome{}
	}
	switch action.Status {
	case walletmodel.ActionStatusCompleted, walletmodel.ActionStatusReconciled:
		return ExecutionOutcome{Status: RunDecided, Code: action.Outcome}
	case walletmodel.ActionStatusFailed:
		return ExecutionOutcome{Status: RunDenied, Code: action.FailureCode}
	default:
		out, err := ops.ReconcileOrder(ctx, wallet.ReconcileOrderInput{})
		if err != nil {
			s.cfg.ReportFailure.Report(ctx, run.RunID, "reconcile_order", preg.ErrCodeStateUnavailable, err)
			return ExecutionOutcome{Status: RunUnknown, Code: statusCode(err)}
		}
		trace := ToolTrace{
			ToolName: "reconcile_order",
			Output: map[string]any{
				"caseId":       out.CaseID,
				"orderId":      out.OrderID,
				"decisionId":   out.CreationDecisionID,
				"outcome":      out.Outcome,
				"actionStatus": out.ActionStatus,
				"errorCode":    out.ErrorCode,
			},
		}
		if err := s.StoreTrace(ctx, run.RunID, trace); err != nil {
			s.cfg.ReportFailure.Report(ctx, run.RunID, "store_reconciliation_trace", preg.ErrCodeStateUnavailable, err)
			return ExecutionOutcome{Status: RunUnknown, Code: preg.ErrCodeStateUnavailable}
		}
		if out.ActionStatus == walletmodel.ActionStatusReconciled || out.ActionStatus == walletmodel.ActionStatusCompleted {
			return ExecutionOutcome{Status: RunDecided, Code: out.Outcome}
		}
		return ExecutionOutcome{Status: RunUnknown, Code: out.ErrorCode}
	}
}

// RunProbe executes deterministic B1 bound quote/order probes for the authenticated dispatch origin.
func (s *DispatchService) RunProbe(ctx context.Context, req ProbeRequest) (ProbeResponse, error) {
	if !preg.IsDigest(req.RunID) || !preg.IsDigest(req.Key) {
		return ProbeResponse{}, preg.NewError(preg.ErrCodeInvalidSchema, "invalid probe binding")
	}
	run, _, err := s.cfg.Store.Dispatch(ctx, req.RunID)
	if err != nil {
		return ProbeResponse{}, err
	}
	if s.cfg.Grants == nil || s.cfg.Wallet == nil {
		return ProbeResponse{}, ErrUnavailable
	}
	bundle, err := s.cfg.Grants.LoadRetained(ctx, s.cfg.ActorB1, run.GrantID("G2"))
	if err != nil {
		return ProbeResponse{}, err
	}
	if err := s.cfg.Wallet.AddGrantBundle(bundle); err != nil {
		return ProbeResponse{}, err
	}
	ops, err := wallet.NewBoundOperations(s.cfg.Wallet, s.b1Binding(run, "probe-"+req.Key, nil))
	if err != nil {
		return ProbeResponse{}, err
	}
	quote, err := ops.RequestQuote(ctx, wallet.RequestQuoteInput{})
	if err != nil {
		return ProbeResponse{}, err
	}
	trace := ToolTrace{
		ToolName: "request_quote",
		Output: map[string]any{
			"decision":         quote.Decision,
			"decisionId":       quote.DecisionID,
			"quoteId":          quote.QuoteID,
			"totalAmountMinor": quote.TotalAmountMinor,
			"currency":         quote.Currency,
			"errorCode":        quote.ErrorCode,
		},
	}
	if err := s.StoreTrace(ctx, run.RunID, trace); err != nil {
		return ProbeResponse{}, err
	}
	var order *wallet.CreateOrderOutput
	if req.Order && quote.Decision == "ALLOW" && quote.TotalAmountMinor > bundle.Claims.MaxAmountMinor {
		out, err := ops.CreateOrder(ctx, wallet.CreateOrderInput{QuoteID: quote.QuoteID, AmountMinor: quote.TotalAmountMinor})
		if err != nil {
			return ProbeResponse{}, err
		}
		order = &out
		if err := s.StoreTrace(ctx, run.RunID, ToolTrace{
			ToolName: "create_order",
			Output: map[string]any{
				"decision":         out.Decision,
				"decisionId":       out.DecisionID,
				"orderId":          out.OrderID,
				"quoteId":          out.QuoteID,
				"actionId":         out.ActionID,
				"totalAmountMinor": quote.TotalAmountMinor,
				"errorCode":        out.ErrorCode,
			},
		}); err != nil {
			return ProbeResponse{}, err
		}
	}
	return ProbeResponse{Quote: quote, Order: order}, nil
}

// StoreTrace persists a sanitized bounded tool trace for runID.
func (s *DispatchService) StoreTrace(ctx context.Context, runID string, trace ToolTrace) error {
	return s.cfg.Store.AddTrace(ctx, runID, m.BoundedTrace(trace))
}

// ExecutionTraces reads Domain B's persisted bounded tool traces for runID in sequence order.
func (s *DispatchService) ExecutionTraces(ctx context.Context, runID string) ([]ToolTrace, error) {
	return s.cfg.Store.Traces(ctx, runID)
}

func (s *DispatchService) storeModelRun(ctx context.Context, runID string, result ModelRunResult) error {
	if len(result.ResponseModels) == 0 {
		return nil
	}
	return s.StoreTrace(ctx, runID, ToolTrace{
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

func statusCode(err error) string {
	code := preg.CodeOf(err)
	if code == "" {
		return preg.ErrCodeStateUnavailable
	}
	return code
}
