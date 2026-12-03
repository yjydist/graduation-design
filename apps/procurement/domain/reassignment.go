package domain

import (
	"context"
	"slices"

	"grad/procurement/auth"
	"grad/protocol"
	"grad/protocol/registry"
)

// Reassignment is the immutable authorization of one replacement. An
// uncertain ledger receipt or delivery is retried with the same old anchor,
// recipient, and constraints instead of reading a potentially advanced anchor.
type Reassignment struct {
	RunID          string            `json:"runId"`
	TaskID         string            `json:"taskId"`
	ParentGrantID  string            `json:"parentGrantId"`
	Actor          string            `json:"actor"`
	Old            registry.Mutation `json:"old"`
	Recipient      string            `json:"recipient"`
	MaxAmountMinor int64             `json:"maxAmountMinor"`
	NotBefore      int64             `json:"notBefore"`
	ExpiresAt      int64             `json:"expiresAt"`
}

// Reassign approves B2 for the originally confirmed run owned by principal.
func (w Workflow) Reassign(ctx context.Context, principal auth.Principal, id, key string) (Run, error) {
	run, err := w.Run(ctx, principal, id)
	if err != nil {
		return Run{}, err
	}
	if w.Operations == nil {
		return Run{}, registry.Reject(protocol.ErrCodeStateUnavailable)
	}
	if err := w.Operations.ApproveReassignment(ctx, principal, run, key); err != nil {
		return Run{}, err
	}
	run.AllowedActions = slices.DeleteFunc(run.AllowedActions, func(action string) bool { return action == "reassign" })
	return run, nil
}
