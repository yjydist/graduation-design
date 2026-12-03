package api

import (
	"context"
	"slices"
	"time"

	"grad/framework/gateway"
	"grad/procurement/domain"
	"grad/protocol"
)

type toolTraceView struct {
	DomainID   string         `json:"domainId,omitempty"`
	SubjectDID string         `json:"subjectDid,omitempty"`
	Step       int            `json:"step"`
	ToolName   string         `json:"toolName"`
	Output     map[string]any `json:"output,omitempty"`
	IsError    bool           `json:"isError"`
	DurationMS int64          `json:"durationMs"`
}

type dispatchView struct {
	RunID         string           `json:"runId"`
	TaskID        string           `json:"taskId"`
	GrantID       string           `json:"grantId"`
	Actor         string           `json:"actor"`
	Phase         string           `json:"phase"`
	Status        string           `json:"status"`
	Steps         []domain.RunStep `json:"steps"`
	Traces        []toolTraceView  `json:"traces,omitempty"`
	LeaseUntil    int64            `json:"leaseUntil,omitempty"`
	ReconcileOnly bool             `json:"reconcileOnly,omitempty"`
}

func projectDispatch(item domain.Dispatch) dispatchView {
	return dispatchView{
		RunID: item.RunID, TaskID: item.TaskID, GrantID: item.GrantID, Actor: item.Actor,
		Phase: item.Phase, Status: item.Status, Steps: append([]domain.RunStep{}, item.Steps...),
		LeaseUntil: item.LeaseUntil, ReconcileOnly: item.ReconcileOnly,
	}
}

type runView struct {
	domain.Run
	Traces []toolTraceView `json:"traces,omitempty"`
}

func (b Browser) runTraces(ctx context.Context, runID string) ([]toolTraceView, error) {
	if b.ToolTraces == nil {
		return nil, nil
	}
	items, err := b.ToolTraces(ctx, runID)
	if err != nil {
		return nil, err
	}
	return projectToolTraces(items), nil
}

func projectToolTraces(items []domain.ToolTrace) []toolTraceView {
	items = slices.Clone(items)
	slices.SortStableFunc(items, func(a, b domain.ToolTrace) int { return a.StartedAt.Compare(b.StartedAt) })
	views := make([]toolTraceView, 0, len(items))
	for index, item := range items {
		var duration int64
		if item.FinishedAt != nil {
			duration = max(0, item.FinishedAt.Sub(item.StartedAt).Milliseconds())
		}
		views = append(views, toolTraceView{
			DomainID: item.DomainID, SubjectDID: item.SubjectDID, Step: index + 1,
			ToolName: item.Tool, IsError: item.Code != "OK" && item.Code != "STARTED",
			DurationMS: duration, Output: map[string]any{"code": item.Code},
		})
	}
	return views
}

type decisionSummary struct {
	DecisionID     string  `json:"decisionId"`
	RequestID      string  `json:"requestId"`
	Action         string  `json:"action"`
	Outcome        string  `json:"outcome"`
	Code           string  `json:"code"`
	QuoteID        string  `json:"quoteId,omitempty"`
	OrderID        string  `json:"orderId,omitempty"`
	DecisionAt     int64   `json:"decisionAt"`
	BlockNumber    *int64  `json:"blockNumber"`
	BlockHash      *string `json:"blockHash"`
	ProbeTxID      *string `json:"probeTxId"`
	ProbeDeadline  *int64  `json:"probeDeadline"`
	PolicyDigest   string  `json:"policyDigest"`
	ContextVersion int64   `json:"contextVersion"`
}

// Decision browser views use Unix seconds for canonical points in time.
// Optional historical data is left empty when the trusted record lacks it.
type decisionView struct {
	decisionSummary
	domain.DecisionTrust
	StateSource           string     `json:"stateSource"`
	Revision              *int64     `json:"revision"`
	StateReadAt           *time.Time `json:"stateReadAt"`
	DeploymentID          string     `json:"deploymentId"`
	ChallengeID           string     `json:"challengeId"`
	Actor                 string     `json:"actor"`
	TaskID                string     `json:"taskId"`
	IdempotencyKey        string     `json:"idempotencyKey"`
	ProbeBlock            *uint64    `json:"probeBlock"`
	ProbeSentAt           *int64     `json:"probeSentAt"`
	ProbeSentMonoNS       *int64     `json:"probeSentMonoNs"`
	ProbeDeadlineMonoNS   *int64     `json:"probeDeadlineMonoNs"`
	ProbeCheckedMonoNS    *int64     `json:"probeCheckedMonoNs,omitempty"`
	DecisionAtNS          int64      `json:"decisionAtNs"`
	ContextRiskLevel      string     `json:"contextRiskLevel"`
	ContextObservedAt     int64      `json:"contextObservedAt"`
	ContextAccessDeadline int64      `json:"contextAccessDeadline"`
	GrantPath             []string   `json:"grantPath"`
}

func projectDecision(deployment string, record gateway.DecisionRecord) decisionView {
	view := decisionView{
		decisionSummary: decisionSummary{
			DecisionID: record.DecisionID, RequestID: record.RequestID, Action: record.Action,
			Outcome: record.Outcome, Code: record.Code, PolicyDigest: record.PolicyDigest,
			ContextVersion: record.Context.ContextVersion, DecisionAt: record.DecisionAt.Unix(),
		},
		DeploymentID: deployment, ChallengeID: record.ChallengeID, TaskID: record.TaskID,
		Actor: record.Actor, IdempotencyKey: record.IdempotencyKey, StateSource: record.StateSource,
		DecisionAtNS: record.DecisionAt.UnixNano(), DecisionTrust: domain.DecisionTrust{DomainID: record.PrincipalDomain},
		ContextRiskLevel: record.Context.RiskLevel, ContextObservedAt: record.Context.ObservedAt,
		ContextAccessDeadline: record.Context.AccessDeadline, GrantPath: record.GrantPath,
	}
	switch record.Action {
	case domain.QuoteRead:
		view.QuoteID = record.ResultID
	case domain.OrderCreate:
		view.OrderID = record.ResultID
	}
	if record.Centralized != nil {
		view.Revision, view.StateReadAt = &record.Centralized.Revision, &record.Centralized.StateReadAt
	}
	if checkpoint := record.Fabric; checkpoint != nil {
		view.BlockNumber, view.BlockHash = &checkpoint.BlockNumber, &checkpoint.BlockHash
		if probe := checkpoint.Probe; probe != nil {
			sentAt, deadline := probe.SentAt.Unix(), probe.Deadline.Unix()
			view.ProbeTxID, view.ProbeBlock = &probe.TxID, &probe.ProbeBlock
			view.ProbeSentAt, view.ProbeDeadline = &sentAt, &deadline
			view.ProbeSentMonoNS, view.ProbeDeadlineMonoNS, view.ProbeCheckedMonoNS = &probe.SentMonoNs, &probe.DeadlineMonoNs, &probe.CheckedMonoNs
		}
	}
	return view
}

type identityEvidenceView struct {
	DID                 string `json:"did"`
	DomainID            string `json:"domainId,omitempty"`
	Kind                string `json:"kind"`
	Status              string `json:"status,omitempty"`
	KeyVersion          uint64 `json:"keyVersion,omitempty"`
	IssuerDID           string `json:"issuerDid,omitempty"`
	CertificationID     string `json:"certificationId,omitempty"`
	CertificationDigest string `json:"certificationDigest,omitempty"`
	DecisionID          string `json:"decisionId,omitempty"`
}

type disclosureEvidenceView struct {
	SubjectDID        string            `json:"subjectDid"`
	Disclosed         map[string]string `json:"disclosed"`
	IssuerDID         string            `json:"issuerDid,omitempty"`
	CredentialID      string            `json:"credentialId,omitempty"`
	SubjectKeyVersion uint64            `json:"subjectKeyVersion,omitempty"`
	IssuerKeyVersion  uint64            `json:"issuerKeyVersion,omitempty"`
	Status            string            `json:"status,omitempty"`
	DecisionID        string            `json:"decisionId,omitempty"`
}

type delegationEvidenceView struct {
	GrantID        string `json:"grantId"`
	ParentID       string `json:"parentId,omitempty"`
	RootID         string `json:"rootId,omitempty"`
	IssuerDID      string `json:"issuerDid"`
	GranteeDID     string `json:"granteeDid"`
	Mode           string `json:"mode"`
	Status         string `json:"status"`
	Revision       uint64 `json:"revision,omitempty"`
	RemainingDepth *uint8 `json:"remainingDepth,omitempty"`
	NBF            int64  `json:"nbf,omitempty"`
	EXP            int64  `json:"exp,omitempty"`
	MaxAmountMinor *int64 `json:"maxAmountMinor,omitempty"`
	DecisionID     string `json:"decisionId,omitempty"`
}

type evidenceView struct {
	Identity    []identityEvidenceView   `json:"identity"`
	Disclosures []disclosureEvidenceView `json:"disclosures"`
	Delegations []delegationEvidenceView `json:"delegations"`
	Purchase    domain.PurchaseEvidence  `json:"purchase"`
	Decisions   []decisionSummary        `json:"decisions"`
}

func projectEvidence(deployment string, evidence domain.Evidence) evidenceView {
	view := evidenceView{
		Identity:    make([]identityEvidenceView, 0, len(evidence.Identity)),
		Disclosures: make([]disclosureEvidenceView, 0, len(evidence.Disclosures)),
		Delegations: make([]delegationEvidenceView, 0, len(evidence.Delegations)),
		Purchase:    evidence.Purchase, Decisions: make([]decisionSummary, 0, len(evidence.Decisions)),
	}
	for _, identity := range evidence.Identity {
		view.Identity = append(view.Identity, identityEvidenceView{
			DID: identity.SubjectID, DomainID: identity.DomainID, Kind: identity.Kind, Status: identity.Status,
			KeyVersion: identity.KeyVersion, IssuerDID: identity.IssuerDID, CertificationID: identity.CertificationID,
			CertificationDigest: identity.CertificationDigest, DecisionID: identity.DecisionID,
		})
	}
	for _, disclosure := range evidence.Disclosures {
		view.Disclosures = append(view.Disclosures, disclosureEvidenceView{
			SubjectDID: disclosure.SubjectID, Disclosed: map[string]string{"domain": disclosure.DomainID, "role": disclosure.Role},
			IssuerDID: disclosure.IssuerDID, CredentialID: disclosure.CredentialID, SubjectKeyVersion: disclosure.SubjectKeyVersion,
			IssuerKeyVersion: disclosure.IssuerKeyVersion, Status: disclosure.Status, DecisionID: disclosure.DecisionID,
		})
	}
	for _, grant := range evidence.Delegations {
		view.Delegations = append(view.Delegations, delegationEvidenceView{
			GrantID: grant.GrantID, ParentID: grant.ParentID, RootID: grant.RootID,
			IssuerDID: grant.Issuer, GranteeDID: grant.Grantee, Mode: grant.Mode, Status: grant.Status,
			Revision: grant.Revision, RemainingDepth: grant.RemainingDepth, NBF: grant.NBF, EXP: grant.EXP,
			MaxAmountMinor: grant.MaxAmountMinor, DecisionID: grant.DecisionID,
		})
	}
	if view.Purchase.Quotes == nil {
		view.Purchase.Quotes = []domain.Quote{}
	}
	if view.Purchase.Orders == nil {
		view.Purchase.Orders = []domain.Order{}
	}
	for _, decision := range evidence.Decisions {
		view.Decisions = append(view.Decisions, projectDecision(deployment, decision).decisionSummary)
	}
	return view
}

type reconciliationView struct {
	CaseID             string  `json:"caseId"`
	CheckNo            int64   `json:"checkNo"`
	Outcome            string  `json:"outcome"`
	ResultID           *string `json:"resultId"`
	CreationDecisionID *string `json:"creationDecisionId"`
	HistoricalStatus   string  `json:"historicalStatus"`
	HistoricalReason   string  `json:"historicalReason,omitempty"`
	DecisionBlock      *int64  `json:"decisionBlock"`
	RevocationBlock    *int64  `json:"revocationBlock"`
	AuditAt            int64   `json:"auditAt"`
}

func projectReconciliation(audit *protocol.AuditReconciliationResponse) reconciliationView {
	return reconciliationView{
		CaseID: audit.CaseID, CheckNo: audit.CheckNo, Outcome: audit.Outcome,
		ResultID: audit.ResultID, CreationDecisionID: audit.CreationDecisionID,
		HistoricalStatus: audit.HistoricalStatus, HistoricalReason: audit.HistoricalReason,
		DecisionBlock: audit.DecisionBlock, RevocationBlock: audit.RevocationBlock, AuditAt: audit.AuditAt,
	}
}
