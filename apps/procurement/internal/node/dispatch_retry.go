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
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

type dispatchRetryState struct {
	Target    domain.DispatchRetryTarget `json:"target"`
	Exhausted bool                       `json:"exhausted"`
	Retired   bool                       `json:"retired"`
	Progress  *domain.RunProgress        `json:"progress,omitempty"`
}

type dispatchRetryRequest struct {
	Target        domain.DispatchRetryTarget `json:"target"`
	Key           string                     `json:"key"`
	GrantRevision uint64                     `json:"grantRevision"`
	ReplayOnly    bool                       `json:"replayOnly,omitempty"`
}

func (rt *runtime) dispatchRetryStates(ctx context.Context, runID string) ([]dispatchRetryState, error) {
	items, err := rt.workflow.RunDispatches(ctx, runID)
	if err != nil {
		return nil, err
	}
	states := make([]dispatchRetryState, 0, len(items))
	for _, item := range items {
		state := dispatchRetryState{Target: item.RetryTarget(),
			Exhausted: item.Attempts.Exhausted() && item.Status == "QUEUED", Retired: item.ReconcileOnly}
		if item.Phase == "EXECUTE" {
			progress, err := rt.executionProgress(ctx, item, dispatchProgress(item, rt.actorRoles[item.Actor], time.Now()))
			if err != nil {
				return nil, err
			}
			state.Progress = &progress
		}
		states = append(states, state)
	}
	return states, nil
}

func (rt *runtime) retryCandidate(ctx context.Context, run domain.Run) (domain.DispatchRetryTarget, error) {
	reassignment, approved, err := rt.workflow.Reassignment(ctx, run.RunID)
	if err != nil {
		return domain.DispatchRetryTarget{}, err
	}
	remote, err := peerJSON[[]dispatchRetryState](ctx, rt, "B", http.MethodGet,
		"/internal/dispatches/"+url.PathEscape(run.RunID)+"/progress", nil)
	if err != nil {
		return domain.DispatchRetryTarget{}, err
	}
	actor, localPhase := seedSubject(rt, "B1"), "DELEGATE"
	if approved {
		actor, localPhase = reassignment.Recipient, "REASSIGN"
	}
	for _, item := range remote {
		if item.Target.TaskID == run.TaskID && item.Target.Actor == actor && !item.Retired &&
			(!approved || reassignment.DeliveredGrantID == "" || item.Target.GrantID == reassignment.DeliveredGrantID) {
			if item.Exhausted {
				return item.Target, nil
			}
			return domain.DispatchRetryTarget{}, registry.Reject(protocol.ErrCodeStateChanged)
		}
	}
	if approved && reassignment.DeliveredGrantID != "" {
		return domain.DispatchRetryTarget{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	local, err := rt.dispatchRetryStates(ctx, run.RunID)
	if err != nil {
		return domain.DispatchRetryTarget{}, err
	}
	for _, item := range local {
		if item.Target.Phase == localPhase && item.Target.TaskID == run.TaskID && !item.Retired && item.Exhausted {
			return item.Target, nil
		}
	}
	return domain.DispatchRetryTarget{}, registry.Reject(protocol.ErrCodeStateChanged)
}

func (rt *runtime) retryRun(ctx context.Context, p auth.Principal, claim domain.ProposalClaim) (domain.OperationReceipt, error) {
	target := claim.Proposal.Terms.Run
	run, err := rt.workbenchWorkflow().Run(ctx, p, target.RunID)
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	original := target.Retry
	if original == nil || original.RunID != run.RunID || original.TaskID != run.TaskID {
		return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeTaskScopeMismatch)
	}
	request := dispatchRetryRequest{Target: *original, Key: claim.Key, GrantRevision: target.GrantRevision, ReplayOnly: true}
	dispatchRetry := rt.applyDispatchRetry
	if original.Phase == "EXECUTE" {
		dispatchRetry = func(ctx context.Context, input dispatchRetryRequest) (domain.OperationReceipt, error) {
			return peerJSON[domain.OperationReceipt](ctx, rt, "B", http.MethodPost, "/internal/dispatches/"+url.PathEscape(run.RunID)+"/retry", input)
		}
	}
	if prior, err := dispatchRetry(ctx, request); prior.Status != "" || err != nil {
		return prior, err
	}
	switch run.Status {
	case "DECIDED", "GATEWAY_DENIED", "FAILED", "EXPIRED":
		return domain.OperationReceipt{Status: run.Status, RunID: run.RunID}, nil
	}
	if run.GrantRevision != target.GrantRevision || run.GrantStatus != registry.Active ||
		time.Now().Unix() >= run.Task.ExpiresAt {
		return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	result, err := peerJSON[taskOutcome](ctx, rt, "C", http.MethodPost, "/internal/task-outcome", taskOutcomeRequest{
		TaskID: run.TaskID, Actor: original.Actor,
	})
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	if result.Ordered {
		return domain.OperationReceipt{Status: "DECIDED", RunID: run.RunID, OrderID: result.OrderID, DecisionID: result.DecisionID}, nil
	}
	if result.DenialCode != "" {
		return domain.OperationReceipt{Status: "GATEWAY_DENIED", RunID: run.RunID, Code: result.DenialCode, DecisionID: result.DecisionID}, nil
	}
	candidate, err := rt.retryCandidate(ctx, run)
	if err != nil || candidate != *original {
		if original.Phase == "DELEGATE" || original.Phase == "REASSIGN" {
			// An original handoff that settled during the approval is reused.
			done, checkErr := rt.Completed(ctx, domain.Dispatch{Run: run, Phase: original.Phase,
				GrantID: original.GrantID, Actor: original.Actor})
			if checkErr != nil {
				return domain.OperationReceipt{}, checkErr
			}
			if done {
				return domain.OperationReceipt{Status: "DELIVERED", RunID: run.RunID}, nil
			}
		}
		if err != nil {
			return domain.OperationReceipt{}, err
		}
		return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	request.ReplayOnly = false
	return dispatchRetry(ctx, request)
}

func (rt *runtime) applyDispatchRetry(ctx context.Context, request dispatchRetryRequest) (domain.OperationReceipt, error) {
	target := request.Target
	receipt := domain.OperationReceipt{Status: "ACCEPTED", RunID: target.RunID}
	prior, err := rt.workflow.DispatchRetryAccepted(ctx, target, request.Key)
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	if prior {
		return receipt, nil
	}
	if request.ReplayOnly {
		return domain.OperationReceipt{}, nil
	}
	items, err := rt.workflow.RunDispatches(ctx, target.RunID)
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	i := slices.IndexFunc(items, func(item domain.Dispatch) bool { return item.RetryTarget() == target })
	if i < 0 {
		return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	d := items[i]
	if d.Phase == "EXECUTE" {
		outcome, err := rt.verifyRetryOrders(ctx, items, d)
		if outcome.Status != "" || err != nil {
			return outcome, err
		}
	}
	snapshot, err := rt.state.AssembleSnapshot(ctx, d.GrantID, time.Now())
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	if err := verifyRetryGrant(snapshot.Snapshot, d, request.GrantRevision); err != nil {
		return domain.OperationReceipt{}, err
	}
	if err := rt.workflow.RestartDispatch(ctx, target, request.Key); err != nil {
		return domain.OperationReceipt{}, err
	}
	return receipt, nil
}

func verifyRetryGrant(snapshot *protocol.SnapshotView, d domain.Dispatch, revision uint64) error {
	leaf, g1 := snapshot.Grants[d.GrantID], snapshot.Grants[d.Run.GrantID("G1")]
	if d.ReconcileOnly || d.Task.ExpiresAt <= snapshot.Now.Unix() || leaf.ID != d.GrantID || leaf.Grantee != d.Actor ||
		leaf.Task != d.TaskID || leaf.Mode != d.Task.Mode || g1.ID == "" || g1.Revision != revision ||
		(d.Phase == "EXECUTE" && leaf.Parent != g1.ID) || (d.Phase != "EXECUTE" && leaf.ID != g1.ID) {
		return registry.Reject(protocol.ErrCodeStateChanged)
	}
	for _, grant := range snapshot.Grants {
		if grant.Status != registry.Active || !grant.Interval.Current(snapshot.Now, 0) {
			return registry.Reject(protocol.ErrCodeAncestorInactive)
		}
	}
	return nil
}

// verifyRetryOrders reads the original intent for each execution binding.
// An uncertain predecessor must settle before a successor starts new work.
func (rt *runtime) verifyRetryOrders(ctx context.Context, items []domain.Dispatch, current domain.Dispatch) (domain.OperationReceipt, error) {
	for _, item := range items {
		if item.Phase != "EXECUTE" {
			continue
		}
		key, err := rt.orderIntentKey(item)
		if err != nil {
			return domain.OperationReceipt{}, err
		}
		intent, err := rt.wallet.InspectStoredIntent(ctx, key)
		if errors.Is(err, wallet.ErrNotFound) {
			continue
		}
		if err != nil {
			return domain.OperationReceipt{}, err
		}
		receipt := domain.OperationReceipt{RunID: current.RunID, DecisionID: intent.DecisionID, OrderID: intent.ResultID, CaseID: intent.CaseID}
		switch {
		case intent.Status == wallet.IntentOutcomeUnknown:
			if _, err := rt.recoverOrder(ctx, item); err != nil {
				return domain.OperationReceipt{}, err
			}
			return domain.OperationReceipt{}, registry.NewError(wallet.IntentOutcomeUnknown, "original order is being reconciled")
		case intent.Status == wallet.IntentCompleted || intent.Outcome == gateway.OutcomeCreated:
			receipt.Status = "DECIDED"
			return receipt, nil
		case item.GrantID == current.GrantID && intent.Outcome == gateway.OutcomeNotCreated:
			receipt.Status = gateway.OutcomeNotCreated
			return receipt, nil
		case item.GrantID == current.GrantID && intent.Status == wallet.IntentFailed && intent.DecisionID != "" && !domain.RetryOrderDenial(intent.FailureCode):
			receipt.Status, receipt.Code = "GATEWAY_DENIED", intent.FailureCode
			return receipt, nil
		}
	}
	return domain.OperationReceipt{}, nil
}
