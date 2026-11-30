package wallet

import (
	"context"

	"grad/protocol"
	"grad/protocol/registry"
)

// GatewayPort submits bound requests to the supplier using host-configured
// identities. Successful operations return their verified response or an error.
type GatewayPort interface {
	CreateChallenge(context.Context, protocol.ChallengeRequest) (*protocol.ChallengeResponse, error)
	ExecuteAccess(context.Context, protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error)
	RegisterOrderOutcomeCase(context.Context, protocol.OrderOutcomeCaseRequest) (*protocol.OrderOutcomeCaseResponse, error)
	AuditOrderOutcome(context.Context, protocol.AuditOrderOutcomeRequest) (*protocol.AuditOrderOutcomeResponse, error)
}

// GatewayFailure carries the gateway's protocol error and decision reference.
// Rejected means the gateway definitively refused the request. Other failures
// leave the outcome of a submitted order unknown.
type GatewayFailure struct {
	Problem    *registry.Error
	DecisionID string
	Rejected   bool
}

func (e *GatewayFailure) Error() string { return e.Problem.Error() }
func (e *GatewayFailure) Unwrap() error { return e.Problem }
