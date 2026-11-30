package dispatch

import (
	"context"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	m "grad/platform/internal/workbenchmodel"
	"time"
)

type Run = m.Run
type Draft = m.Draft
type ToolTrace = m.ToolTrace
type ModelRunResult = m.ModelRunResult
type DispatchStatusView = m.DispatchStatusView
type GrantDelivery = domreg.GrantDelivery
type GrantRecipient = domreg.GrantRecipient

const (
	RunPending = m.RunPending
	RunFailed  = m.RunFailed
	RunStopped = m.RunStopped
	RunDenied  = m.RunDenied
	RunUnknown = m.RunUnknown
	RunDecided = m.RunDecided
)

var (
	ErrNotFound    = m.ErrNotFound
	ErrUnavailable = m.ErrUnavailable
)

// ContextProvider ensures supplier context before dispatching.
type ContextProvider interface {
	EnsureContext(context.Context, string) error
}

// DispatchRun is the confirmed run summary forwarded from Domain A to Domain B.
type DispatchRun struct {
	RunID  string `json:"runId"`
	TaskID string `json:"taskId"`
	Task   Draft  `json:"task"`
}

// DispatchRequest carries a confirmed run and its verified G2 delivery from Domain A to Domain B.
type DispatchRequest struct {
	Run      DispatchRun   `json:"run"`
	Delivery GrantDelivery `json:"delivery"`
}

// ProbeRequest triggers deterministic B1 bound quote/order probes from Domain A.
type ProbeRequest struct {
	RunID string `json:"runId"`
	Key   string `json:"key"`
	Order bool   `json:"order"`
}

// ProbeResponse returns the quote and optional order outputs from a B1 probe.
type ProbeResponse struct {
	Quote wallet.RequestQuoteOutput `json:"quote"`
	Order *wallet.CreateOrderOutput `json:"order,omitempty"`
}

// ExecuteRunInput supplies confirmed parameters to an L4 B1 execution runner.
type ExecuteRunInput struct {
	RunID          string
	TaskID         string
	Mode           string
	GrantID        string
	ProductID      string
	Quantity       int64
	MaxAmountMinor int64
	OrderKey       string
	OnToolTrace    func(ToolTrace)
}

// ExecuteRunner executes the L4 B1 agent procurement loop over server-bound wallet operations.
type ExecuteRunner interface {
	RunExecute(ctx context.Context, ops *wallet.BoundOperations, req ExecuteRunInput) (ModelRunResult, error)
}

// DispatchStore persists the Domain B execution queue and fences final results
// against an expired lease.
type DispatchStore interface {
	AddDispatch(context.Context, Run, DispatchStatusView) (bool, error)
	Dispatch(context.Context, string) (Run, DispatchStatusView, error)
	PendingDispatches(context.Context) ([]string, error)
	ClaimDispatch(context.Context, string, bool, time.Duration) (m.DispatchClaim, error)
	SaveDispatch(context.Context, string, string, DispatchStatusView) error
	ReleaseDispatch(context.Context, string, string) error
	AddTrace(context.Context, string, ToolTrace) error
	Traces(context.Context, string) ([]ToolTrace, error)
}
