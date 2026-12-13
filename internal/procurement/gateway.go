package procurement

import (
	"context"

	"grad/internal/framework"
	"grad/internal/protocol"
)

type Gateway struct {
	framework.Gateway
}

func (g Gateway) Execute(ctx context.Context, evidence protocol.AccessEvidence) (Execution, error) {
	out, err := g.Gateway.Execute(ctx, evidence)
	execution := Execution{Decision: out.Decision, CommittedTransactionMillis: out.CommittedTransactionMillis}
	if err == nil {
		switch evidence.Request.Action {
		case QuoteRead:
			err = protocol.Decode(out.Receipt, &execution.Quote)
		case OrderCreate:
			err = protocol.Decode(out.Receipt, &execution.Order)
			if err == nil && execution.Order != nil {
				// The decision also identifies receipts persisted before requestHash was displayed.
				execution.Order.RequestHash = out.Decision.RequestHash
			}
		}
	}
	if out.Decision.ID != "" {
		g.logDecision(ctx, execution)
	}
	return execution, err
}
func productPrice(id string) (int64, bool) {
	for _, item := range CatalogItems() {
		if item.ID == id {
			return item.UnitPrice, true
		}
	}
	return 0, false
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
