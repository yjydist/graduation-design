package framework

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"grad/internal/protocol"
)

// VerificationResult carries the ledger snapshot and its cache observations.
type VerificationResult struct {
	Snapshot      protocol.VerifiedChainSnapshot
	CacheHit      bool
	ObservedBlock uint64
}

type VerificationState interface {
	Verify(context.Context, string, int64) (VerificationResult, error)
}

// EventNotice describes a registry change observed after cache invalidation.
type EventNotice struct {
	TxID           string `json:"txId"`
	Block          uint64 `json:"block"`
	Kind           string `json:"kind"`
	ID             string `json:"id"`
	Status         string `json:"status"`
	ObservedUnixNs int64  `json:"observedUnixNs"`
}

// EventLog provides a read-only snapshot of recent registry changes.
type EventLog interface {
	Events(context.Context) ([]EventNotice, error)
}

type Gateway struct {
	Store    Store
	State    VerificationState
	EventLog EventLog
	Verifier protocol.EvidenceVerifier
	Policy   PolicyEvaluator
	Audience string
	Logger   *slog.Logger
	Clock    func() time.Time
}

func (g Gateway) now() time.Time {
	if g.Clock != nil {
		return g.Clock()
	}
	return time.Now()
}

func (g Gateway) Challenge(ctx context.Context, request protocol.ChallengeRequest) (protocol.Challenge, error) {
	if !protocol.ValidRecordID(request.Actor) || !protocol.ValidRecordID(request.TaskID) ||
		request.Audience != g.Audience || !protocol.ValidDigest(request.RequestHash) {
		return protocol.Challenge{}, protocol.Reject(protocol.InvalidSchema, "")
	}
	now := g.now().Unix()
	challenge := protocol.Challenge{ID: protocol.GenerateNonce(), Nonce: protocol.GenerateNonce(),
		ChallengeRequest: request, Window: protocol.Window{NotBefore: now, Expires: now + 30}}
	if err := g.Store.PutChallenge(ctx, challenge); err != nil {
		return protocol.Challenge{}, err
	}
	return challenge, nil
}

func elapsedMS(start time.Time) float64 {
	return float64(time.Since(start)) / float64(time.Millisecond)
}

// Execute authorizes a transaction-bound business operation and returns its audited receipt.
func (g Gateway) Execute(ctx context.Context, evidence protocol.AccessEvidence) (Outcome, error) {
	request := evidence.Request
	now := g.now().Unix()
	decision := Decision{ID: protocol.GenerateNonce(), TaskID: request.TaskID,
		Action: request.Action, CreatedAt: now, StateRead: new(false)}
	challenge, err := g.Store.Challenge(ctx, evidence.ChallengeID)
	if err != nil {
		return g.deny(ctx, decision, err)
	}
	if !request.Valid() || request.Audience != g.Audience || !challenge.Window.Current(now) {
		return g.deny(ctx, decision, protocol.Reject(protocol.Unauthorized, evidence.ChallengeID))
	}
	*decision.StateRead = true
	stateStart := time.Now()
	verification, err := g.State.Verify(ctx, evidence.LeafID, now)
	decision.CacheHit, decision.StateMillis = verification.CacheHit, elapsedMS(stateStart)
	decision.BlockNumber = verification.ObservedBlock
	if err != nil {
		return g.deny(ctx, decision, err)
	}
	cryptoStart := time.Now()
	verified, err := g.Verifier.Verify(ctx, evidence, challenge, verification.Snapshot, now)
	decision.CryptoMillis = elapsedMS(cryptoStart)
	if err != nil {
		return g.deny(ctx, decision, err)
	}
	decision.Actor = verified.Actor.DID
	decision.GrantID, decision.RequestHash, decision.ChainHash = verified.Grant.ID, verified.Binding.RequestHash, verified.Binding.ChainHash
	// Audit names only after the credential and holder binding have passed verification.
	decision.VerifiedDisclosures = slices.AppendSeq([]string{}, maps.Keys(verified.Disclosed))
	slices.Sort(decision.VerifiedDisclosures)

	return g.Store.CommitAccess(ctx, challenge, verified.ValidUntil, decision, g.now, request.IdempotencyKey, func(prepare BusinessHandler, audit *Decision) (json.RawMessage, error) {
		operation, err := prepare(ctx, request, *audit)
		if err != nil {
			return nil, err
		}
		audit.Business = operation.Facts
		input := map[string]any{"actorDomain": verified.Actor.Domain, "role": verified.Actor.Role, "action": request.Action, "risk": audit.Risk, "request": request.Attributes, "disclosed": verified.Disclosed, "business": operation.Facts, "constraints": verified.Grant.Rights.Constraints}
		if err := g.Policy.Authorize(ctx, input); err != nil {
			return nil, err
		}
		if err := CheckConstraints(verified.Grant, request.Attributes, verified.Disclosed, operation.Facts); err != nil {
			return nil, err
		}
		receipt, err := operation.Apply()
		if err != nil {
			return nil, err
		}
		return receipt, nil
	})
}

func (g Gateway) deny(ctx context.Context, decision Decision, rejection error) (Outcome, error) {
	decision.Code = protocol.CodeOf(rejection)
	var domainError *protocol.Error
	if errors.As(rejection, &domainError) {
		decision.FailedObject, decision.Reason = domainError.Object, domainError.Reason
	}
	decision.BoundAuditFields()
	if err := g.Store.RecordDecision(ctx, decision); err != nil {
		return Outcome{}, err
	}
	return Outcome{Decision: decision}, rejection
}
