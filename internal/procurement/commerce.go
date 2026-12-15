package procurement

import (
	"context"

	"grad/internal/framework"
	"grad/internal/protocol"
)

type Quote struct {
	ID       string `json:"quoteId"`
	Actor    string `json:"actor"`
	TaskID   string `json:"taskId"`
	Product  string `json:"productId"`
	Quantity int64  `json:"quantity"`
	Total    int64  `json:"totalCents"`
	Expires  int64  `json:"expiresAt"`
}

type Order struct {
	ID          string `json:"orderId"`
	Actor       string `json:"actor"`
	TaskID      string `json:"taskId"`
	QuoteID     string `json:"quoteId"`
	RequestHash string `json:"requestHash,omitempty"`
	Total       int64  `json:"totalCents"`
	CreatedAt   int64  `json:"createdAt"`
}

type Execution struct {
	framework.Decision         `json:"decision"`
	Quote                      *Quote  `json:"quote,omitempty"`
	Order                      *Order  `json:"order,omitempty"`
	CommittedTransactionMillis float64 `json:"-"`
	// SubmittedHash identifies the wallet's request even when C's reply is lost.
	// Only C can populate the verified Decision.RequestHash.
	SubmittedHash string `json:"-"`
}

type GatewayStore interface {
	framework.Store
	Orders(context.Context, string) ([]Order, error)
	DecisionHistory(context.Context, int64, int) ([]framework.Decision, int64, error)
	OrderHistory(context.Context, int64, int) ([]Order, int64, error)
}

// SetTaskRisk changes the gateway risk for a registered task.
func (c *Scene) SetTaskRisk(ctx context.Context, task, risk string) error {
	if c.Local.Domain == "" && c.Peers != nil {
		return (HTTPAccess{Base: c.Peers.Base["C"], Client: c.Peers.Client}).SetRisk(ctx, task, risk, c.Peers.Token)
	}
	if !protocol.ValidRecordID(task) || (risk != framework.Normal && risk != framework.Elevated && risk != framework.Blocked) {
		return protocol.Reject(protocol.InvalidSchema, task)
	}
	if _, err := getLedger[protocol.Task](ctx, c, "task/"+task); err != nil {
		return err
	}
	return c.GatewayStore.SetRisk(ctx, task, risk)
}
