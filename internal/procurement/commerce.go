package procurement

import (
	"context"

	"grad/internal/framework"
	"grad/internal/protocol"
)

const (
	Normal   = "NORMAL"
	Elevated = "ELEVATED"
	Blocked  = "BLOCKED"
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

type gatewayManagement interface {
	DecisionByID(context.Context, string) (framework.Decision, error)
	SetRisk(context.Context, string, string) error
	Risk(context.Context, string) (string, error)
}

// GatewayStore binds C's administrative views to the store that commits purchases.
type GatewayStore interface {
	framework.Store
	gatewayManagement
	TaskEvidence(ctx context.Context, task, buyer string) ([]Execution, error)
	OrderCount(context.Context) (int, error)
	OrdersForTask(context.Context, string) ([]Order, error)
}

func (c *Domain) setTaskRisk(ctx context.Context, task, risk string) error {
	if !protocol.ValidRecordID(task) || (risk != Normal && risk != Elevated && risk != Blocked) {
		return protocol.Reject(protocol.InvalidSchema, task)
	}
	if _, err := getLedger[protocol.Task](ctx, c, "task/"+task); err != nil {
		return err
	}
	return c.GatewayStore.SetRisk(ctx, task, risk)
}
