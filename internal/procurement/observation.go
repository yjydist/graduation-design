package procurement

import (
	"cmp"
	"context"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

type DemoState struct {
	Actors []ActorSummary `json:"actors"`
}

type ActorSummary struct {
	Name   string `json:"name"`
	Domain string `json:"domain"`
	Role   string `json:"role"`
	DID    string `json:"did"`
}

type TaskSummary struct {
	protocol.Task
	Risk     string           `json:"risk"`
	Grants   []protocol.Grant `json:"grants,omitempty"`
	Evidence []Execution      `json:"evidence"`
}

func (c *Client) DemoState(context.Context) (DemoState, error) {
	var view DemoState
	for _, p := range c.profiles() {
		view.Actors = append(view.Actors, ActorSummary{Name: p.name, Domain: p.domain, Role: p.role, DID: c.actorDID(p)})
	}
	return view, nil
}

func (c *Client) SetTaskRisk(ctx context.Context, task, risk string) error {
	return c.nodes["C"].setTaskRisk(ctx, task, risk)
}

// ObserveTask loads the selected task and its grants from the responsible domains.
func (c *Client) ObserveTask(ctx context.Context, id string) (TaskSummary, error) {
	if !protocol.ValidRecordID(id) {
		return TaskSummary{}, protocol.Reject(protocol.InvalidSchema, id)
	}
	summary, err := c.nodes["C"].taskSummary(ctx, id)
	if err != nil {
		return TaskSummary{}, err
	}
	summary.Grants, err = c.GrantTree(ctx, id)
	return summary, err
}

func (c *Domain) taskSummary(ctx context.Context, id string) (TaskSummary, error) {
	if !protocol.ValidRecordID(id) {
		return TaskSummary{}, protocol.Reject(protocol.InvalidSchema, id)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	task, err := getLedger[protocol.Task](ctx, c, "task/"+id)
	if err != nil {
		return TaskSummary{}, err
	}
	risk, err := c.GatewayStore.Risk(ctx, id)
	if err != nil {
		return TaskSummary{}, err
	}
	buyer, err := c.WalletView(ctx, "B1")
	if err != nil {
		return TaskSummary{}, err
	}
	evidence, err := c.GatewayStore.TaskEvidence(ctx, id, buyer.DID)
	return TaskSummary{Task: task, Risk: cmp.Or(risk, Normal), Evidence: evidence}, err
}

// Experiments read from C's committed records, independently of the UI budget.
func (c *Client) OrderCount(ctx context.Context) (int, error) {
	return c.nodes["C"].GatewayStore.OrderCount(ctx)
}

func (c *Client) OrdersForTask(ctx context.Context, task string) ([]Order, error) {
	return c.nodes["C"].GatewayStore.OrdersForTask(ctx, task)
}

func (c *Client) DecisionByID(ctx context.Context, id string) (framework.Decision, error) {
	return c.nodes["C"].GatewayStore.DecisionByID(ctx, id)
}
