package node

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"grad/framework/gateway"
	"grad/framework/wallet"
	"grad/procurement/domain"
	"grad/protocol/registry"
)

const progressReadTimeout = time.Second

func dispatchProgress(d domain.Dispatch, role string, now time.Time) domain.RunProgress {
	p := domain.RunProgress{RunID: d.RunID, Actor: d.Actor, ActorRole: role, DispatchPhase: d.Phase,
		Attempt: d.Attempts.Failures, AttemptLimit: domain.DispatchAttemptLimit, RetryRound: d.Attempts.Round,
		LastFailure: d.Attempts.LastFailure, Phase: domain.PhaseQueued}
	switch {
	case d.ReconcileOnly:
		p.Phase = domain.PhaseAuthorizationInactive
	case d.Status == "COMPLETED" && d.Phase == "EXECUTE":
		p.Phase = domain.PhaseFinalizing
	case d.Status == "COMPLETED":
		// A local, non-retired delegation completes only after checking delivery.
		p.Phase = domain.PhaseHandedOff
	case d.Status == "CLAIMED":
		p.Phase = domain.PhaseClaimed
		p.Attempt++
	case d.Attempts.Exhausted():
		p.Phase = domain.PhaseNeedsAttention
		p.CanRetry = true
	case d.Attempts.AvailableAt != nil && d.Attempts.AvailableAt.After(now):
		p.Phase, p.NextRetryAt = domain.PhaseRetryWait, d.Attempts.AvailableAt
	}
	return p
}

func (rt *runtime) executionProgress(ctx context.Context, item domain.Dispatch, p domain.RunProgress) (domain.RunProgress, error) {
	orderKey, err := rt.orderIntentKey(item)
	if err != nil {
		return domain.RunProgress{}, err
	}
	intent, err := rt.wallet.InspectStoredIntent(ctx, orderKey)
	if err != nil && !errors.Is(err, wallet.ErrNotFound) {
		return domain.RunProgress{}, err
	}
	p.CaseID = intent.CaseID
	switch {
	case intent.Status == wallet.IntentOutcomeUnknown:
		p.Phase, p.CanRetry = domain.PhaseReconciling, false
	case intent.Status == wallet.IntentCompleted || intent.Status == wallet.IntentReconciled:
		p.Phase, p.CanRetry = domain.PhaseFinalizing, false
		p.OrderID, p.DecisionID = intent.ResultID, intent.DecisionID
		if intent.Outcome == gateway.OutcomeNotCreated {
			p.Phase, p.Code = domain.PhaseNeedsAttention, gateway.OutcomeNotCreated
		}
	case p.Phase == domain.PhaseClaimed && intent.Status == wallet.IntentPending:
		p.Phase = domain.PhaseOrdering
	case p.Phase == domain.PhaseClaimed:
		orderKey.Action = domain.QuoteRead
		scope, err := rt.wallet.Bind(dispatchBinding(item))
		if err != nil {
			return domain.RunProgress{}, err
		}
		orderKey.IdempotencyKey = scope.IdempotencyKey(domain.QuoteRead)
		quote, err := rt.wallet.InspectStoredIntent(ctx, orderKey)
		if err != nil && !errors.Is(err, wallet.ErrNotFound) {
			return domain.RunProgress{}, err
		}
		p.Phase = domain.PhaseQuoting
		if quote.Status == wallet.IntentCompleted {
			p.Phase = domain.PhaseQuoted
		}
	}
	return p, nil
}

// RunProgress selects the current authorization after the bounded B read.
// Previous reconciliation evidence survives peer loss independently of phase.
func (rt *runtime) RunProgress(ctx context.Context, run domain.Run) (domain.RunProgress, error) {
	base := domain.RunProgress{RunID: run.RunID, BusinessStatus: run.Status, Phase: domain.PhaseRegistering}
	switch run.Status {
	case "DECIDED", "GATEWAY_DENIED", "EXPIRED", "FAILED":
		base.Phase = domain.PhaseFinal
		for _, step := range slices.Backward(run.Steps) {
			if step.Status == run.Status {
				base.OrderID, base.DecisionID, base.Code = step.OrderID, step.DecisionID, step.Code
				break
			}
		}
		if run.Stage == "EXECUTE" {
			approved, found, err := rt.workflow.Reassignment(ctx, run.RunID)
			if err != nil {
				return domain.RunProgress{}, err
			}
			if found {
				base.PreviousReconciliation, err = rt.previousReconciliation(ctx, run.RunID, approved.Old.ID)
				return base, err
			}
		}
		return base, nil
	}
	if run.Stage == "DELIVER_G0" || run.Stage == "DELIVER_G1" {
		base.Phase = domain.PhaseGrantDelivery
		return base, nil
	}
	if run.Stage != "EXECUTE" {
		return base, nil
	}

	peerCtx, cancel := context.WithTimeout(ctx, progressReadTimeout)
	observedAt := time.Now()
	remote, peerErr := peerJSON[[]dispatchRetryState](peerCtx, rt, "B", http.MethodGet,
		"/internal/dispatches/"+url.PathEscape(run.RunID)+"/progress", nil)
	cancel()
	reassigned, approved, err := rt.workflow.Reassignment(ctx, run.RunID)
	if err != nil {
		return domain.RunProgress{}, err
	}
	actor, grantID, localPhase := seedSubject(rt, "B1"), "", "DELEGATE"
	if approved {
		actor, grantID, localPhase = reassigned.Recipient, reassigned.DeliveredGrantID, "REASSIGN"
	}
	local, err := rt.workflow.RunDispatches(ctx, run.RunID)
	if err != nil {
		return domain.RunProgress{}, err
	}
	base.Phase = domain.PhaseQueued
	for _, item := range local {
		if item.Phase == localPhase {
			base = dispatchProgress(item, "A1", time.Now())
			if base.Phase == domain.PhaseClaimed {
				base.Phase = domain.PhaseDelegating
				if approved {
					base.Phase = domain.PhaseReassigning
				}
			}
			break
		}
	}
	if peerErr == nil {
		for _, item := range remote {
			if item.Target.TaskID != run.TaskID || item.Target.RunID != run.RunID || item.Progress == nil {
				continue
			}
			current := item.Target.Actor == actor && (grantID == "" || item.Target.GrantID == grantID)
			previous := approved && item.Target.GrantID == reassigned.Old.ID && item.Target.Actor == seedSubject(rt, "B1")
			if current || previous {
				if err := rt.workflow.RememberDispatchProgress(ctx, item.Target, observedAt, *item.Progress); err != nil {
					return domain.RunProgress{}, err
				}
			}
		}
	}
	known, err := rt.workflow.RememberedDispatchProgress(ctx, run.RunID, actor, grantID)
	if err != nil {
		return domain.RunProgress{}, err
	}
	if known.Phase != "" {
		base = known
	}
	if approved {
		base.PreviousReconciliation, err = rt.previousReconciliation(ctx, run.RunID, reassigned.Old.ID)
		if err != nil {
			return domain.RunProgress{}, err
		}
		if base.PreviousReconciliation != nil && base.PreviousReconciliation.Pending {
			base.CanRetry = false
		}
	}
	if peerErr != nil {
		base.PeerUnavailable, base.CanRetry = true, false
	}
	base.BusinessStatus = run.Status
	if run.Status == "OUTCOME_UNKNOWN" {
		base.CanRetry = false
		if !approved {
			base.Phase = domain.PhaseReconciling
		}
	}
	if run.GrantStatus != registry.Active || time.Now().Unix() >= run.Task.ExpiresAt {
		base.CanRetry = false
		if base.Phase != domain.PhaseReconciling && base.Phase != domain.PhaseFinalizing {
			switch {
			case run.GrantStatus == registry.Revoked || time.Now().Unix() >= run.Task.ExpiresAt:
				base.Phase = domain.PhaseAuthorizationInactive
			case run.GrantStatus == registry.Suspended:
				base.Phase = domain.PhaseAuthorizationPaused
			}
		}
	}
	return base, nil
}

func (rt *runtime) previousReconciliation(ctx context.Context, runID, grantID string) (*domain.PreviousReconciliation, error) {
	prior, err := rt.workflow.RememberedDispatchProgress(ctx, runID, seedSubject(rt, "B1"), grantID)
	pending := prior.Phase == domain.PhaseReconciling
	if err != nil || (!pending && prior.CaseID == "") {
		return nil, err
	}
	return &domain.PreviousReconciliation{Actor: prior.Actor, ActorRole: prior.ActorRole, CaseID: prior.CaseID, Pending: pending}, nil
}
