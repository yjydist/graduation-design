package gateway

import (
	"context"
	"time"

	"grad/framework/ledger"
)

// ChallengeObservation contains the public correlation fields of one
// challenge. It excludes the nonce and any signed presentation.
type ChallengeObservation struct {
	ID          string
	Actor       string
	TaskID      string
	RequestHash string
	ConsumedAt  *int64
	DecisionID  *string
}

// ObserveChallenge reads the current challenge state within this gateway's
// deployment for a trusted local observer.
func (g *AuthGateway) ObserveChallenge(ctx context.Context, id string) (ChallengeObservation, error) {
	c, err := g.cfg.Store.Challenge(ctx, id, false)
	if err != nil {
		return ChallengeObservation{}, err
	}
	return ChallengeObservation{
		ID: c.ChallengeID, Actor: c.Actor, TaskID: c.TaskID, RequestHash: c.RequestHash,
		ConsumedAt: c.ConsumedAt, DecisionID: c.DecisionID,
	}, nil
}

// PrecheckObservation records a rejected request's public checkpoint facts.
// It contains neither a decision nor presentation or challenge secrets.
type PrecheckObservation struct {
	RequestID     string                      `json:"requestId"`
	ChallengeID   string                      `json:"challengeId"`
	FailedGrantID string                      `json:"failedGrantId"`
	Code          string                      `json:"code"`
	StateSource   string                      `json:"stateSource"`
	Fabric        *ledger.FabricCheckpoint    `json:"fabric,omitempty"`
	Centralized   *ledger.CentralSnapshotMeta `json:"centralized,omitempty"`
	ObservedAt    time.Time                   `json:"observedAt"`
}

// ObservePrechecks reads redacted observations by request ID for a trusted
// local observer. Request IDs can be reused, so each matching row is returned.
func (g *AuthGateway) ObservePrechecks(ctx context.Context, requestID string) ([]PrecheckObservation, error) {
	return g.cfg.Store.PrecheckObservations(ctx, requestID)
}

func checkedFabricCheckpoint(view *ledger.StateSnapshot, fresh ledger.FreshnessCheck) *ledger.FabricCheckpoint {
	if view.Fabric == nil {
		return nil
	}
	checkpoint := *view.Fabric
	checkpoint.Probe = fresh.FabricProbe
	return &checkpoint
}
