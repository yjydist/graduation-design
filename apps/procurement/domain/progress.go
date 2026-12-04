package domain

import (
	"context"
	"time"

	"grad/procurement/auth"
	"grad/protocol"
	"grad/protocol/registry"
)

type ExecutionPhase string

const (
	PhaseRegistering           ExecutionPhase = "REGISTERING"
	PhaseGrantDelivery         ExecutionPhase = "GRANT_DELIVERY"
	PhaseQueued                ExecutionPhase = "QUEUED"
	PhaseClaimed               ExecutionPhase = "CLAIMED"
	PhaseDelegating            ExecutionPhase = "DELEGATING"
	PhaseReassigning           ExecutionPhase = "REASSIGNING"
	PhaseHandedOff             ExecutionPhase = "HANDED_OFF"
	PhaseQuoting               ExecutionPhase = "QUOTING"
	PhaseQuoted                ExecutionPhase = "QUOTED"
	PhaseOrdering              ExecutionPhase = "ORDERING"
	PhaseRetryWait             ExecutionPhase = "RETRY_WAIT"
	PhaseNeedsAttention        ExecutionPhase = "NEEDS_ATTENTION"
	PhaseAuthorizationPaused   ExecutionPhase = "AUTHORIZATION_PAUSED"
	PhaseAuthorizationInactive ExecutionPhase = "AUTHORIZATION_INACTIVE"
	PhaseReconciling           ExecutionPhase = "RECONCILING"
	PhaseFinalizing            ExecutionPhase = "FINALIZING"
	PhaseFinal                 ExecutionPhase = "FINAL"
)

// PreviousReconciliation identifies the original execution binding's order
// recovery after reassignment. Pending reflects the latest verified observation.
type PreviousReconciliation struct {
	Actor     string `json:"actor"`
	ActorRole string `json:"actorRole,omitempty"`
	CaseID    string `json:"caseId,omitempty"`
	Pending   bool   `json:"pending"`
}

// RunProgress reports the worker's observed phase alongside the independently
// settled business result. An unavailable peer leaves the last observation visible.
type RunProgress struct {
	RunID                  string                  `json:"runId"`
	BusinessStatus         string                  `json:"businessStatus"`
	Phase                  ExecutionPhase          `json:"phase"`
	Actor                  string                  `json:"actor,omitempty"`
	ActorRole              string                  `json:"actorRole,omitempty"`
	DispatchPhase          string                  `json:"dispatchPhase,omitempty"`
	Attempt                int                     `json:"attempt,omitempty"`
	AttemptLimit           int                     `json:"attemptLimit,omitempty"`
	RetryRound             int64                   `json:"retryRound,omitempty"`
	LastFailure            DispatchFailure         `json:"lastFailure,omitempty"`
	NextRetryAt            *time.Time              `json:"nextRetryAt,omitempty"`
	CanRetry               bool                    `json:"canRetry"`
	PeerUnavailable        bool                    `json:"peerUnavailable"`
	OrderID                string                  `json:"orderId,omitempty"`
	DecisionID             string                  `json:"decisionId,omitempty"`
	CaseID                 string                  `json:"caseId,omitempty"`
	PreviousReconciliation *PreviousReconciliation `json:"previousReconciliation,omitempty"`
	Code                   string                  `json:"code,omitempty"`
}

type runProgressReader interface {
	RunProgress(context.Context, Run) (RunProgress, error)
}

// Progress checks run ownership before querying either domain.
func (w Workflow) Progress(ctx context.Context, p auth.Principal, runID string) (RunProgress, error) {
	run, err := w.Run(ctx, p, runID)
	if err != nil {
		return RunProgress{}, err
	}
	reader, ok := w.Operations.(runProgressReader)
	if !ok {
		return RunProgress{}, registry.Reject(protocol.ErrCodeStateUnavailable)
	}
	progress, err := reader.RunProgress(ctx, run)
	if err != nil {
		return RunProgress{}, err
	}
	current, err := w.Repository.Run(ctx, p.SubjectID, run.RunID)
	if err != nil {
		return RunProgress{}, err
	}
	if current.Status != run.Status || current.GrantRevision != run.GrantRevision || current.Stage != run.Stage {
		return reader.RunProgress(ctx, current)
	}
	return progress, nil
}
