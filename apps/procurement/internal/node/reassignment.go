package node

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"time"

	"grad/framework/gateway"
	"grad/framework/wallet"
	"grad/procurement/auth"
	"grad/procurement/domain"
	appdb "grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

// ApproveReassignment binds the owner request to the original active child.
// The only alternate recipient in the demo is the provisioned B2 actor.
func (rt *runtime) ApproveReassignment(ctx context.Context, principal auth.Principal, run domain.Run, key string) error {
	return rt.approveReassignment(ctx, principal, run, key, nil)
}

func (rt *runtime) approveReassignment(ctx context.Context, principal auth.Principal, run domain.Run, key string, target *domain.RunProposalTarget) error {
	previous, found, err := rt.workflow.Reassignment(ctx, run.RunID)
	if err != nil {
		return err
	}
	if found {
		if previous.RequestKey != key {
			return registry.Reject(protocol.ErrCodeIdempotencyConflict)
		}
		return nil
	}
	source, err := rt.reassignmentSource(ctx, principal, run)
	if err != nil {
		return err
	}
	parent, old := source.parent, source.child
	recipient := seedSubject(rt, "B2")
	if target != nil && (target.PriorGrantID != old.ID || target.PriorGrantRevision != old.Revision || target.Recipient != recipient) {
		return registry.Reject(protocol.ErrCodeStateChanged)
	}
	// A retains the original child in its sender outbox.
	evidence, err := rt.delegation.Delivery(ctx, old.Grantee, old.ID, false)
	if err != nil {
		return err
	}
	if len(evidence.Grants) == 0 {
		return registry.Reject(protocol.ErrCodeMaterialNotSynced)
	}
	amount := recordedAmountLimit(old, evidence.Grants[len(evidence.Grants)-1])
	if amount == nil || *amount < 1 || *amount > run.Task.MaxAmountMinor {
		return registry.Reject(protocol.ErrCodeDelegationExpansion)
	}
	if _, err := peerJSON[gateway.TrustedContext](ctx, rt, "C", "POST", "/internal/task-context", taskContextRequest{TaskID: run.TaskID, RequireUnfulfilled: true}); err != nil {
		return err
	}
	approval := domain.Reassignment{
		RunID: run.RunID, TaskID: run.TaskID, ParentGrantID: parent.ID, Actor: parent.Grantee,
		Old: registry.Mutation{Bound: old.Bound, ID: old.ID, ExpectedRevision: old.Revision,
			ExpectedDigest: old.Digest, Reason: "confirmed replacement"},
		Recipient: recipient, MaxAmountMinor: *amount, NotBefore: old.NBF, ExpiresAt: old.EXP,
	}
	return rt.workflow.ApproveReassignment(ctx, principal.SubjectID, key, run, approval)
}

type reassignmentSource struct {
	parent registry.Grant
	child  registry.Grant
}

// reassignmentSource finds the original parent and the single eligible B1
// child. Both the displayed proposal and the submitted mutation use it.
func (rt *runtime) reassignmentSource(ctx context.Context, principal auth.Principal, run domain.Run) (reassignmentSource, error) {
	if run.Status != "WAITING_AGENT" || run.GrantStatus != registry.Active {
		return reassignmentSource{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	view, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
	if err != nil {
		return reassignmentSource{}, err
	}
	parent := view.Grants[run.GrantID("G1")]
	if parent.Issuer != principal.SubjectID || parent.Grantee != seedSubject(rt, "A1") ||
		parent.Task != run.TaskID || parent.Status != registry.Active || parent.Revision != run.GrantRevision ||
		!parent.Interval.Current(view.Now, 0) {
		return reassignmentSource{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	var old registry.Grant
	for _, grant := range view.Grants {
		if grant.Parent != parent.ID || grant.Task != run.TaskID || grant.Issuer != parent.Grantee ||
			grant.Grantee != seedSubject(rt, "B1") || grant.Status != registry.Active ||
			!grant.Interval.Current(view.Now, 0) {
			continue
		}
		if old.ID != "" {
			return reassignmentSource{}, registry.Reject(protocol.ErrCodeStateChanged)
		}
		old = grant
	}
	if old.ID == "" {
		return reassignmentSource{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	return reassignmentSource{parent: parent, child: old}, nil
}

func (rt *runtime) approvedReassignment(ctx context.Context, claim domain.Dispatch) (appdb.ApprovedReassignment, error) {
	approval, found, err := rt.workflow.Reassignment(ctx, claim.RunID)
	if err != nil {
		return approval, err
	}
	if !found || claim.Phase != "REASSIGN" || approval.TaskID != claim.TaskID ||
		approval.Actor != claim.Actor || approval.ParentGrantID != claim.GrantID {
		return approval, registry.Reject(protocol.ErrCodeTaskScopeMismatch)
	}
	return approval, nil
}

func (rt *runtime) replace(ctx context.Context, claim domain.Dispatch, scope *wallet.ExecutionScope, args domain.ReplaceGrantArgs) (any, error) {
	approval, err := rt.approvedReassignment(ctx, claim)
	if err != nil {
		return nil, err
	}
	if (args.OldGrantID != "" && args.OldGrantID != approval.Old.ID) ||
		(args.NewSubjectDID != "" && args.NewSubjectDID != approval.Recipient) ||
		(args.MaxAmountMinor != 0 && args.MaxAmountMinor != approval.MaxAmountMinor) || args.RemainingDepth != 0 {
		return nil, registry.Reject(protocol.ErrCodeTaskScopeMismatch)
	}
	spec := claim.Task.TaskSpec()
	bounds := maps.Clone(spec.Constraints)
	bounds["amountMinor"] = protocol.Constraint{Operator: "max", Value: json.RawMessage(strconv.FormatInt(approval.MaxAmountMinor, 10))}
	return scope.Replace(ctx, approval.Old, wallet.DelegateInput{
		RecipientDID: approval.Recipient, Resources: spec.Resources, Actions: spec.Actions,
		Audiences: []string{rt.cfg.Peers["C"].URL}, Constraints: bounds,
		NotBefore: approval.NotBefore, ExpiresAt: approval.ExpiresAt,
	})
}

// acceptReplacement retires only the old child whose registry state and
// original dispatch match the new delivery.
func (rt *runtime) acceptReplacement(ctx context.Context, delivery dispatchDelivery) error {
	next := delivery.Dispatch
	view, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
	if err != nil {
		return err
	}
	old, replacement := view.Grants[delivery.ReplacesGrantID], view.Grants[next.GrantID]
	scope, err := rt.wallet.Bind(wallet.ScopeBinding{Actor: replacement.Issuer, GrantID: replacement.Parent,
		TaskID: next.TaskID, AuthorizationMode: next.Task.Mode, IdempotencyPrefix: next.RunID})
	if err != nil || old.ID == "" || old.Status != registry.Revoked || replacement.ID == "" ||
		replacement.ID != protocol.DigestBytes([]byte(scope.IdempotencyKey("replace:"+old.ID))) ||
		old.Mode != replacement.Mode || old.Root != replacement.Root || old.Interval != replacement.Interval ||
		old.Grantee != seedSubject(rt, "B1") || replacement.Grantee != seedSubject(rt, "B2") ||
		replacement.Parent != next.Run.GrantID("G1") || old.Parent != replacement.Parent ||
		old.Task != next.TaskID || replacement.Task != next.TaskID || old.Issuer != replacement.Issuer ||
		replacement.Issuer != seedSubject(rt, "A1") || replacement.Status != registry.Active {
		return registry.Reject(protocol.ErrCodeTaskScopeMismatch)
	}
	return rt.workflow.EnqueueReassignment(ctx, old.ID, old.Grantee, next)
}
