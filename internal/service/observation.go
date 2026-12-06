package service

import (
	"context"
	"time"

	"grad/internal/protocol"
)

// Observation is a best-effort view across the ledger and local gateway store.
// Issues identify incomplete sections using public identifiers and protocol codes.
type Observation struct {
	Domains   []DomainSummary    `json:"domains"`
	Actors    []ActorSummary     `json:"actors"`
	Tasks     []TaskSummary      `json:"tasks"`
	Decisions []Decision         `json:"decisions"`
	Orders    []Order            `json:"orders"`
	Issues    []ObservationIssue `json:"issues"`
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

type TaskSummary struct {
	protocol.Task
	Risk   string           `json:"risk"`
	Grants []protocol.Grant `json:"grants"`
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
func (c *Cluster) Observe(ctx context.Context) (Observation, error) {
	ledgerCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	view := Observation{
		Domains: make([]DomainSummary, 0, 4), Actors: make([]ActorSummary, 0, len(profiles)),
		Tasks: []TaskSummary{}, Decisions: []Decision{}, Orders: []Order{}, Issues: []ObservationIssue{},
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
			actor.Status, actor.KeyVersion = rootStatus, root.KeyVersion
		} else {
			identity, err := getLedger[protocol.Identity](ledgerCtx, c, "identity/"+did)
			view.recordIssue("actor", profile.name, err)
			actor.Status, actor.KeyVersion = identity.Status, identity.KeyVersion
		}
		view.Actors = append(view.Actors, actor)
	}

	tasks, err := c.ListTasks(ctx)
	view.recordIssue("tasks", "", err)
	grants, err := c.readGrantTrees(ledgerCtx, "")
	view.recordIssue("grants", "", err)
	for _, task := range tasks {
		current, err := getLedger[protocol.Task](ledgerCtx, c, "task/"+task.ID)
		view.recordIssue("task", task.ID, err)
		if err == nil {
			task = current
		}
		risk, err := c.GatewayStore.Risk(ctx, task.ID)
		view.recordIssue("risk", task.ID, err)
		tree := grants[task.ID]
		if tree == nil {
			tree = []protocol.Grant{}
		}
		view.Tasks = append(view.Tasks, TaskSummary{Task: task, Risk: risk, Grants: tree})
	}
	if decisions, err := c.GatewayStore.Decisions(ctx, ""); err == nil {
		view.Decisions = decisions
	} else {
		view.recordIssue("decisions", "", err)
	}
	if orders, err := c.GatewayStore.Orders(ctx, ""); err == nil {
		view.Orders = orders
	} else {
		view.recordIssue("orders", "", err)
	}
	return view, ctx.Err()
}
