package procurement

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

// Observation is a best-effort view across the ledger and local gateway store.
// Issues identify incomplete sections using public identifiers and protocol codes.
type Observation struct {
	Domains         []DomainSummary      `json:"domains"`
	Actors          []ActorSummary       `json:"actors"`
	Tasks           []TaskOverview       `json:"tasks"`
	Decisions       []framework.Decision `json:"decisions"`
	Orders          []Order              `json:"orders"`
	TasksBefore     string               `json:"tasksBefore,omitempty"`
	DecisionsBefore string               `json:"decisionsBefore,omitempty"`
	OrdersBefore    string               `json:"ordersBefore,omitempty"`
	Issues          []ObservationIssue   `json:"issues"`
}

type DomainSummary struct {
	ID            string `json:"id"`
	DID           string `json:"did"`
	Status        string `json:"status"`
	Certification string `json:"certificationId,omitempty"`
}

type ActorSummary struct {
	Name       string `json:"name"`
	Domain     string `json:"domain"`
	Role       string `json:"role"`
	DID        string `json:"did"`
	KeyVersion uint64 `json:"keyVersion"`
	Status     string `json:"status"`
}

// TaskOverview keeps arbitrary task constraints out of the shared dashboard response.
type TaskOverview struct {
	ID   string `json:"id"`
	Mode string `json:"mode"`
	protocol.State
	Risk     string `json:"risk"`
	MaxCents *int64 `json:"maxCents,omitempty"`
}

type TaskSummary struct {
	protocol.Task
	Risk   string           `json:"risk"`
	Grants []protocol.Grant `json:"grants,omitempty"`
}

type ObservationIssue struct {
	Section string `json:"section"`
	ID      string `json:"id,omitempty"`
	Code    string `json:"code"`
}

func (o *Observation) recordIssue(section, id string, err error) {
	if err != nil {
		o.Issues = append(o.Issues, ObservationIssue{Section: section, ID: id, Code: protocol.CodeOf(err)})
	}
}

// Observe reads the demo topology and C's audit without signing or mutating state.
// All ledger reads share one time budget so an outage leaves time for local reads.
func (c *Scene) Observe(ctx context.Context, before string) (Observation, error) {
	cursor, err := framework.PageCursor(before)
	if err != nil {
		return Observation{}, err
	}
	if c.Local.Domain == "" {
		var view Observation
		err := c.Peers.get(ctx, "C", "/scene/observation?before="+url.QueryEscape(before), &view)
		return view, err
	}
	ledgerCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	profiles := c.profiles()
	view := Observation{
		Domains: make([]DomainSummary, 0, 4), Actors: make([]ActorSummary, 0, len(profiles)),
		Tasks: []TaskOverview{}, Decisions: []framework.Decision{}, Orders: []Order{}, Issues: []ObservationIssue{},
	}
	root, rootErr := getLedger[protocol.Root](ledgerCtx, c, protocol.RootKey)
	rootStatus := ""
	if rootErr == nil {
		rootStatus = protocol.Active
	}
	view.recordIssue("domain", "T", rootErr)
	view.Domains = append(view.Domains, DomainSummary{ID: "T", DID: c.did("T"), Status: rootStatus})
	for _, domain := range []string{"A", "B", "C"} {
		record, err := getLedger[protocol.Domain](ledgerCtx, c, "domain/"+domain)
		view.recordIssue("domain", domain, err)
		view.Domains = append(view.Domains, DomainSummary{domain, c.did(domain), record.Status, record.Certification})
	}
	for _, profile := range profiles {
		did := c.actorDID(profile)
		actor := ActorSummary{Name: profile.name, Domain: profile.domain, Role: profile.role, DID: did}
		if profile.name == "T" {
			view.recordIssue("actor", profile.name, rootErr)
			actor.Status, actor.KeyVersion = rootStatus, root.KeyVersion
		} else {
			identity, err := getLedger[protocol.Identity](ledgerCtx, c, "identity/"+did)
			view.recordIssue("actor", profile.name, err)
			actor.Status, actor.KeyVersion = identity.Status, identity.KeyVersion
		}
		view.Actors = append(view.Actors, actor)
	}

	page, err := c.Local.Wallet.TaskPage(ctx, cursor, taskPageSize)
	view.recordIssue("tasks", "", err)
	if page.Before > 0 {
		view.TasksBefore = strconv.FormatInt(page.Before, 10)
	}
	for _, entry := range page.Tasks {
		task := entry.Task
		current, err := getLedger[protocol.Task](ledgerCtx, c, "task/"+task.ID)
		view.recordIssue("task", task.ID, err)
		if err == nil {
			task = current
		}
		risk, err := c.GatewayStore.Risk(ctx, task.ID)
		view.recordIssue("risk", task.ID, err)
		view.Tasks = append(view.Tasks, TaskOverview{ID: task.ID, Mode: task.Mode, State: task.State, Risk: risk, MaxCents: task.Rights.Constraints["business.amount"].Max})
	}
	if decisions, err := c.AuditHistory(ctx, "decisions", ""); err == nil {
		view.Decisions, view.DecisionsBefore = decisions.Decisions, decisions.Before
	} else {
		view.recordIssue("decisions", "", err)
	}
	if orders, err := c.AuditHistory(ctx, "orders", ""); err == nil {
		view.Orders, view.OrdersBefore = orders.Orders, orders.Before
	} else {
		view.recordIssue("orders", "", err)
	}
	return view, ctx.Err()
}

// ObserveTask loads the selected task outside the paginated overview.
func (c *Scene) ObserveTask(ctx context.Context, id string) (TaskSummary, error) {
	summary, err := c.taskSummary(ctx, id)
	if err != nil {
		return TaskSummary{}, err
	}
	summary.Grants, err = c.GrantTree(ctx, id)
	return summary, err
}

// Keep C's task metadata separate from A's paged grants on the inter-domain wire.
func (c *Scene) taskSummary(ctx context.Context, id string) (TaskSummary, error) {
	if !protocol.ValidRecordID(id) {
		return TaskSummary{}, protocol.Reject(protocol.InvalidSchema, id)
	}
	if c.Local.Domain == "" {
		var task TaskSummary
		err := c.Peers.get(ctx, "C", "/scene/task?taskId="+url.QueryEscape(id), &task)
		return task, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	task, err := getLedger[protocol.Task](ctx, c, "task/"+id)
	if err != nil {
		return TaskSummary{}, err
	}
	risk, err := c.GatewayStore.Risk(ctx, id)
	return TaskSummary{Task: task, Risk: risk}, err
}

const taskPageSize = 20

type TaskIndexEntry struct {
	ID     string `json:"id"`
	Mode   string `json:"mode"`
	Status string `json:"status"`
}

type TaskIndexPage struct {
	Tasks  []TaskIndexEntry `json:"tasks"`
	Before string           `json:"before,omitempty"`
}

// TaskIndex lists current ledger states without sending task constraints to the terminal.
func (c *Scene) TaskIndex(ctx context.Context, before string) (TaskIndexPage, error) {
	if c.Local.Domain != "A" {
		if _, err := framework.PageCursor(before); err != nil {
			return TaskIndexPage{}, err
		}
		var page TaskIndexPage
		err := c.Peers.get(ctx, "A", "/scene/tasks?before="+url.QueryEscape(before), &page)
		return page, err
	}
	tasks, err := c.Local.CurrentTasks(ctx, before)
	if err != nil {
		return TaskIndexPage{}, err
	}
	page := TaskIndexPage{Tasks: make([]TaskIndexEntry, 0, len(tasks.Tasks)), Before: tasks.Next}
	for _, task := range tasks.Tasks {
		page.Tasks = append(page.Tasks, TaskIndexEntry{ID: task.ID, Mode: task.Mode, Status: task.Status})
	}
	return page, nil
}

// AuditPage contains one bounded history page. Before is an opaque cursor for
// the next older page and is empty once the oldest entry is reached.
type AuditPage struct {
	Decisions []framework.Decision `json:"decisions,omitempty"`
	Orders    []Order              `json:"orders,omitempty"`
	Before    string               `json:"before,omitempty"`
}

func (c *Scene) AuditHistory(ctx context.Context, section, before string) (AuditPage, error) {
	var page AuditPage
	if section != "decisions" && section != "orders" {
		return page, protocol.Reject(protocol.InvalidSchema, "")
	}
	cursor, err := framework.PageCursor(before)
	if err != nil {
		return page, err
	}
	if c.Local.Domain == "" {
		err := c.Peers.get(ctx, "C", "/scene/history/"+section+"?before="+url.QueryEscape(before), &page)
		return page, err
	}
	const pageSize = 40
	var next int64
	if section == "decisions" {
		page.Decisions, next, err = c.GatewayStore.DecisionHistory(ctx, cursor, pageSize)
	} else {
		page.Orders, next, err = c.GatewayStore.OrderHistory(ctx, cursor, pageSize)
	}
	if next > 0 {
		page.Before = strconv.FormatInt(next, 10)
	}
	return page, err
}
