package procurement

import (
	"context"
	"log/slog"

	"grad/internal/framework"
	"grad/internal/protocol"
)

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
	framework.Gateway
	EventLog EventLog
	Logger   *slog.Logger
}

func (g Gateway) Execute(ctx context.Context, evidence protocol.AccessEvidence) (Execution, error) {
	out, err := g.Gateway.Execute(ctx, evidence)
	execution := Execution{Decision: out.Decision, CommittedTransactionMillis: out.CommittedTransactionMillis}
	if err == nil {
		switch evidence.Request.Action {
		case QuoteRead:
			err = protocol.Decode(out.Receipt, &execution.Quote)
		case OrderCreate:
			// The decision is already committed. Only expose a receipt bound to that request.
			var order Order
			if protocol.Decode(out.Receipt, &order) != nil || !protocol.ValidDigest(order.RequestHash) || order.RequestHash != out.RequestHash {
				err = protocol.Reject(protocol.StateUnavailable, out.ID)
			} else {
				execution.Order = &order
			}
		}
	}
	if out.Decision.ID != "" {
		g.logDecision(ctx, execution)
	}
	return execution, err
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
