package service

import (
	"context"
	"errors"
	"log/slog"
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
	Events(context.Context) []EventNotice
}

type Gateway struct {
	Store    GatewayStore
	State    VerificationState
	EventLog EventLog
	Verifier protocol.EvidenceVerifier
	Policy   Policy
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

func (g Gateway) Execute(ctx context.Context, evidence protocol.AccessEvidence) (Execution, error) {
	request := evidence.Request
	now := g.now().Unix()
	decision := Decision{ID: protocol.GenerateNonce(), Actor: request.Actor, TaskID: request.TaskID,
		Action: request.Action, CreatedAt: now}
	challenge, err := g.Store.Challenge(ctx, evidence.ChallengeID)
	if err != nil {
		return g.deny(ctx, decision, err)
	}
	if !request.Valid() || request.Audience != g.Audience || !challenge.Window.Current(now) {
		return g.deny(ctx, decision, protocol.Reject(protocol.Unauthorized, evidence.ChallengeID))
	}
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
	binding, err := evidence.BindingFor(challenge)
	if err != nil {
		return g.deny(ctx, decision, err)
	}
	decision.GrantID, decision.RequestHash, decision.ChainHash = verified.Grant.ID, binding.RequestHash, binding.ChainHash

	var quote *Quote
	if request.Action == protocol.QuoteRead {
		if price, known := productPrice(request.Product); known {
			quote = &Quote{ID: protocol.GenerateNonce(), Actor: request.Actor, TaskID: request.TaskID,
				Product: request.Product, Quantity: request.Quantity, Total: price * request.Quantity}
		}
	}
	final := Finalization{Request: request, Challenge: challenge, Decision: decision, Quote: quote,
		GrantExpires: verified.ValidUntil, Clock: g.Clock}
	execution, err := g.Store.Finalize(ctx, final, func(facts DecisionFacts) error {
		return g.authorize(ctx, request.Action, verified, facts)
	})
	if execution.Decision.ID != "" {
		g.logDecision(ctx, execution)
	}
	return execution, err
}

func productPrice(id string) (int64, bool) {
	switch id {
	case "P1":
		return 80000, true
	case "P2":
		return 120000, true
	}
	return 0, false
}

func (g Gateway) authorize(ctx context.Context, action string, verified protocol.VerifiedAccess, facts DecisionFacts) error {
	var maximum int64
	for name, constraint := range verified.Grant.Rights.Constraints {
		var allowed bool
		switch name {
		case "amount":
			if constraint.Max != nil {
				maximum = *constraint.Max
			}
			// Quotations bind the price. For orders, the amount must have a
			// numeric bound, with OPA applying the ceiling after risk and role.
			allowed = action == protocol.QuoteRead || constraint.Equal == nil &&
				(constraint.Min != nil || constraint.Max != nil) &&
				(constraint.Min == nil || facts.Quote.Total >= *constraint.Min)
		case "product":
			allowed = constraint.AllowsString(facts.Quote.Product)
		case "quantity":
			allowed = constraint.AllowsNumber(facts.Quote.Quantity)
		case "role":
			allowed = constraint.AllowsString(verified.Actor.Role)
		case "domain":
			allowed = constraint.AllowsString(verified.Actor.Domain)
		}
		if !allowed {
			return protocol.Reject(protocol.PolicyDenied, verified.Grant.ID)
		}
	}
	return g.Policy.Authorize(ctx, PolicyInput{
		ActorDomain: verified.Actor.Domain, ResponsibleDomain: "B", Role: verified.Actor.Role, Action: action,
		Risk: facts.Risk, Total: facts.Quote.Total, Maximum: maximum,
	})
}

func (g Gateway) deny(ctx context.Context, decision Decision, rejection error) (Execution, error) {
	decision.Code = protocol.CodeOf(rejection)
	var domainError *protocol.Error
	if errors.As(rejection, &domainError) {
		decision.FailedObject = domainError.Object
	}
	if err := g.Store.RecordDecision(ctx, decision); err != nil {
		return Execution{}, err
	}
	execution := Execution{Decision: decision}
	g.logDecision(ctx, execution)
	return execution, rejection
}

func (g Gateway) logDecision(ctx context.Context, execution Execution) {
	if g.Logger == nil {
		return
	}
	d := execution.Decision
	args := []any{"actor", d.Actor, "task", d.TaskID, "action", d.Action, "code", d.Code,
		"cache_hit", d.CacheHit, "state_ms", d.StateMillis, "crypto_ms", d.CryptoMillis, "txn_ms", d.TransactionMillis}
	if execution.Order != nil {
		args = append(args, "total_cents", execution.Order.Total)
	}
	if execution.Quote != nil {
		args = append(args, "total_cents", execution.Quote.Total)
	}
	g.Logger.InfoContext(ctx, "[C-GATEWAY]", args...)
}
