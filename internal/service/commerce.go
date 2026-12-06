// Package service coordinates cross-domain procurement and local wallets.
package service

import (
	"context"
	"encoding/json"
	"time"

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
	ID        string `json:"orderId"`
	Actor     string `json:"actor"`
	TaskID    string `json:"taskId"`
	QuoteID   string `json:"quoteId"`
	Total     int64  `json:"totalCents"`
	CreatedAt int64  `json:"createdAt"`
}

type Decision struct {
	ID                string  `json:"decisionId"`
	Actor             string  `json:"actor"`
	TaskID            string  `json:"taskId"`
	Action            string  `json:"action"`
	GrantID           string  `json:"grantId,omitempty"`
	RequestHash       string  `json:"requestHash,omitempty"`
	ChainHash         string  `json:"chainHash,omitempty"`
	Risk              string  `json:"risk,omitempty"`
	Amount            int64   `json:"amountCents,omitempty"`
	Allow             bool    `json:"allow"`
	Code              string  `json:"code"`
	FailedObject      string  `json:"failedObject,omitempty"`
	BlockNumber       uint64  `json:"blockNumber,omitempty"`
	CacheHit          bool    `json:"cacheHit"`
	StateMillis       float64 `json:"stateMillis"`
	CryptoMillis      float64 `json:"cryptoMillis"`
	TransactionMillis float64 `json:"transactionMillis"`
	CreatedAt         int64   `json:"createdAt"`
}

type Execution struct {
	Decision Decision `json:"decision"`
	Quote    *Quote   `json:"quote,omitempty"`
	Order    *Order   `json:"order,omitempty"`
}

type Finalization struct {
	Request      protocol.AccessRequest
	Challenge    protocol.Challenge
	Decision     Decision
	Quote        *Quote
	GrantExpires int64
	// Clock is sampled after the transaction acquires its write lock. Nil uses time.Now.
	Clock func() time.Time
}

type DecisionFacts struct {
	Now   int64
	Risk  string
	Quote Quote
}

type TokenScope struct {
	Domain string
	Actor  string
	DID    string
	Role   string
}

// WalletStore persists a domain's private wallet materials, tasks and tool tokens.
type WalletStore interface {
	PutMaterial(context.Context, string, json.RawMessage) error
	Material(context.Context, string) (json.RawMessage, error)
	MaterialKeys(context.Context, string) ([]string, error)
	PutTask(context.Context, protocol.Task) error
	Tasks(context.Context) ([]protocol.Task, error)
	PutToken(context.Context, string, TokenScope, int64) error
	Token(context.Context, string, int64) (TokenScope, error)
}

// GatewayStore persists C's access state and atomically finalizes requests and their decisions.
type GatewayStore interface {
	PutChallenge(context.Context, protocol.Challenge) error
	Challenge(context.Context, string) (protocol.Challenge, error)
	Finalize(context.Context, Finalization, func(DecisionFacts) error) (Execution, error)
	RecordDecision(context.Context, Decision) error
	SetRisk(context.Context, string, string) error
	Risk(context.Context, string) (string, error)
	Decisions(context.Context, string) ([]Decision, error)
	Orders(context.Context, string) ([]Order, error)
}

type PolicyInput struct {
	ActorDomain       string `json:"actorDomain"`
	ResponsibleDomain string `json:"responsibleDomain"`
	Role              string `json:"role"`
	Action            string `json:"action"`
	Risk              string `json:"risk"`
	Total             int64  `json:"total"`
	Maximum           int64  `json:"maximum"`
}

type Policy interface {
	Authorize(context.Context, PolicyInput) error
}

// SetTaskRisk changes the gateway risk for a registered task.
func (c *Cluster) SetTaskRisk(ctx context.Context, task, risk string) error {
	if !protocol.ValidRecordID(task) || (risk != Normal && risk != Elevated && risk != Blocked) {
		return protocol.Reject(protocol.InvalidSchema, task)
	}
	if _, err := getLedger[protocol.Task](ctx, c, "task/"+task); err != nil {
		return err
	}
	return c.GatewayStore.SetRisk(ctx, task, risk)
}
