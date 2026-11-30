// Package workbenchmodel contains workbench values shared with persistence.
package workbenchmodel

import (
	"time"
	"unicode/utf8"

	"grad/protocol"
	preg "grad/protocol/registry"
)

const (
	DefaultSupplierID         = "urn:grad:supplier:C"
	DefaultCurrency           = "CNY"
	MaxDraftDescriptionLength = 512
	MaxDraftLifetime          = 24 * time.Hour
)

var ErrNotFound = preg.NewError("NOT_FOUND", "object not found")

// Draft captures buyer-editable procurement terms prior to explicit confirmation.
type Draft struct {
	DraftID        string `json:"draftId"`
	Version        int64  `json:"version"`
	ProductID      string `json:"productId"`
	Quantity       int64  `json:"quantity"`
	Mode           string `json:"mode"`
	MaxAmountMinor int64  `json:"maxAmountMinor"`
	ExpiresAt      int64  `json:"expiresAt"`
	DelegateDID    string `json:"delegateDid"`
	Description    string `json:"description"`
}

// TaskSpec converts Draft into the canonical protocol.TaskSpec hashed into RegisterTask.
func (d Draft) TaskSpec() protocol.TaskSpec {
	return protocol.TaskSpec{
		SupplierID:  DefaultSupplierID,
		ProductID:   d.ProductID,
		MaxQuantity: d.Quantity,
		Currency:    DefaultCurrency,
		Description: d.Description,
		Resources:   []string{protocol.ResourceOrders, protocol.ResourceQuotes},
		Actions:     []string{protocol.ActionOrderCreate, protocol.ActionQuoteRead},
	}
}

// Validate checks Draft fields against workbench procurement bounds and delegate binding.
func (d Draft) Validate(delegate string, now time.Time) error {
	spec := d.TaskSpec()
	switch {
	case d.Mode != preg.RP && d.Mode != preg.BM:
		return preg.NewError(preg.ErrCodeInvalidSchema, "mode must be RP or BM")
	case d.DelegateDID != delegate:
		return preg.NewError(preg.ErrCodeInvalidSchema, "delegate must be the configured A1")
	case d.MaxAmountMinor < 1 || d.MaxAmountMinor > protocol.MaxSafeInt:
		return preg.NewError(preg.ErrCodeInvalidSchema, "amount outside supported range")
	case d.ExpiresAt <= now.Add(preg.ClockError).Unix() || d.ExpiresAt > now.Add(MaxDraftLifetime).Unix():
		return preg.NewError(preg.ErrCodeInvalidSchema, "expiration must be within the next 24 hours")
	case d.ProductID != "urn:grad:product:P1" && d.ProductID != "urn:grad:product:P2":
		return preg.NewError(preg.ErrCodeInvalidSchema, "unknown product")
	case utf8.RuneCountInString(d.Description) > MaxDraftDescriptionLength:
		return preg.NewError(preg.ErrCodeInvalidSchema, "description is too long")
	default:
		return spec.Validate()
	}
}

// ToolTrace mirrors agent/llm.ToolTrace JSON fields so L2 never imports L4 agent/llm.
type ToolTrace struct {
	Step       int            `json:"step"`
	ToolName   string         `json:"toolName"`
	Arguments  map[string]any `json:"arguments,omitempty"`
	Output     map[string]any `json:"output,omitempty"`
	RawText    string         `json:"rawText,omitempty"`
	IsError    bool           `json:"isError"`
	DurationMs int64          `json:"durationMs"`
}

// RunStep records one observed transition or management operation for a procurement run.
type RunStep struct {
	Stage          string `json:"stage"`
	Status         string `json:"status"`
	OperationID    string `json:"operationId,omitempty"`
	TxID           string `json:"txId,omitempty"`
	ValidationCode string `json:"validationCode,omitempty"`
	Code           string `json:"code,omitempty"`
	GrantID        string `json:"grantId,omitempty"`
	At             int64  `json:"at"`
}

// Run captures the persisted Domain A procurement run projection.
type Run struct {
	RunID          string      `json:"runId"`
	TaskID         string      `json:"taskId"`
	DraftID        string      `json:"draftId"`
	Stage          string      `json:"stage"`
	Status         string      `json:"status"`
	ConfirmedAt    int64       `json:"confirmedAt"`
	Task           Draft       `json:"task"`
	Steps          []RunStep   `json:"steps"`
	Traces         []ToolTrace `json:"traces"`
	GrantRevision  uint64      `json:"grantRevision,omitempty"`
	GrantStatus    string      `json:"grantStatus,omitempty"`
	AllowedActions []string    `json:"allowedActions"`
}

// GrantID derives the deterministic grant identifier for hop ("G0", "G1", "G2") under r.TaskID.
func (r Run) GrantID(hop string) string {
	return preg.Digest([]byte(r.TaskID + "/" + hop))
}

// DispatchStatusView reports Domain B's current execution status, receipt digest, and bounded tool traces.
type DispatchStatusView struct {
	Receipt string      `json:"receipt"`
	Status  string      `json:"status"`
	Code    string      `json:"code,omitempty"`
	Traces  []ToolTrace `json:"traces,omitempty"`
}

// RunKey is the owner-scoped address of an admitted procurement run.
type RunKey struct {
	Owner string
	ID    string
}

type Control struct {
	RunKey
	Key    string
	Method string
	Input  preg.Mutation
}

// DispatchClaim holds the projection and lease for one attempt.
type DispatchClaim struct {
	Run   Run
	View  DispatchStatusView
	Token string
}

// ModelRunResult summarizes an L4 agent execution returned to L2 coordinators.
type ModelRunResult struct {
	Summary         string      `json:"summary,omitempty"`
	Traces          []ToolTrace `json:"traces,omitempty"`
	Provider        string      `json:"provider,omitempty"`
	RequestedModel  string      `json:"requestedModel,omitempty"`
	ResponseModels  []string    `json:"responseModels,omitempty"`
	Steps           int         `json:"steps,omitempty"`
	TotalDurationMs int64       `json:"totalDurationMs,omitempty"`
}

const RunPending = "PENDING"
const RunFailed = "FAILED"
const RunStopped = "MODEL_STOPPED"
const RunDenied = "GATEWAY_DENIED"
const RunUnknown = "OUTCOME_UNKNOWN"
const RunDecided = "DECIDED"

var ErrUnavailable = preg.NewError(preg.ErrCodeStateUnavailable, "service unavailable")
