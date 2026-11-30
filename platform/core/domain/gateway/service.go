// Package gateway implements the supplier C resource access gateway domain logic,
// trusted context store, decision audit ledger, order-outcome reconciliation,
// and workbench evidence projection without inbound HTTP transport coupling.
package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"grad/platform/core/domain/policy"
	"grad/platform/core/ledger"
	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	// ChallengeTTLSeconds is C's fixed short lifetime for access challenges.
	ChallengeTTLSeconds = int64(30)
	// MaxExecuteBodyBytes enforces the 256 KiB payload limit on gateway JSON payloads.
	MaxExecuteBodyBytes = 256 * 1024

	// DefaultAudience and DefaultContextSourceID identify the seeded supplier endpoint and risk source.
	DefaultAudience        = "https://c.local"
	DefaultContextSourceID = "ctx-verifier-c"

	// DefaultProductID is the seeded P1 procurement catalog identifier.
	DefaultProductID = "urn:grad:product:P1"
	// DefaultProductPriceMinor is the seeded P1 unit price in CNY minor units (80000 fen).
	DefaultProductPriceMinor = int64(80000)
	// SecondaryProductID is the seeded P2 catalog identifier (120000 fen, exceeds G2 100000 fen cap).
	SecondaryProductID = "urn:grad:product:P2"
	// SecondaryProductPriceMinor is the seeded P2 unit price in CNY minor units (120000 fen).
	SecondaryProductPriceMinor = int64(120000)
	// DefaultCurrency is the seeded CNY currency code.
	DefaultCurrency = "CNY"
	// DefaultSupplierID is the fallback supplier identifier used when seeding catalog prices.
	DefaultSupplierID = "urn:grad:supplier:C"
)

// Committed access outcomes and business lifecycle states exposed by observations.
const (
	DecisionAllow        = "ALLOW"
	DecisionDeny         = "DENY"
	OrderCreated         = "CREATED"
	BusinessKeyCompleted = "COMPLETED"
)

var (
	hex64Re          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	idempotencyKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

	// ErrDecisionNotFound indicates that a requested decision record does not exist
	// or is outside the caller's authorized scope.
	ErrDecisionNotFound = registry.NewError("NOT_FOUND", "decision not found")
)

// DecisionError wraps a domain rejection error together with the persisted DENY
// decisionId so L3 transport adapters can include decisionId in structured error envelopes.
type DecisionError struct {
	DecisionID string
	Err        error
}

// Error implements the error interface.
func (e *DecisionError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

// Unwrap exposes the underlying protocol error for errors.Is/errors.As/registry.CodeOf.
func (e *DecisionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// RejectionDecisionID identifies the persisted denial associated with this error.
func (e *DecisionError) RejectionDecisionID() string {
	if e == nil {
		return ""
	}
	return e.DecisionID
}

// DecisionIDOf extracts the persisted DENY decisionId from err when present.
func DecisionIDOf(err error) *string {
	var decErr *DecisionError
	if errors.As(err, &decErr) && decErr.DecisionID != "" {
		id := decErr.DecisionID
		return &id
	}
	return nil
}

// CallerIdentity carries an authenticated caller's role and DID extracted by L3.
type CallerIdentity struct {
	Role string
	DID  string
}

// CertificationChecker verifies whether a domain's active certification body has been synced locally.
type CertificationChecker interface {
	HasSyncedCertification(ctx context.Context, domainID string) (bool, error)
}

// DecisionTiming captures sub-second post-lock decision and commit timestamps linked by decisionId.
type DecisionTiming struct {
	DecisionID          string    `json:"decisionId"`
	RequestID           string    `json:"requestId"`
	ChallengeID         string    `json:"challengeId"`
	Action              string    `json:"action"`
	Outcome             string    `json:"outcome"`
	Code                string    `json:"code"`
	StateSource         string    `json:"stateSource"`
	BlockNumber         int64     `json:"blockNumber"`
	BlockHash           string    `json:"blockHash"`
	ProbeTxID           string    `json:"probeTxId"`
	ProbeBlock          int64     `json:"probeBlock"`
	ProbeSentAt         time.Time `json:"probeSentAt"`
	ProbeDeadline       time.Time `json:"probeDeadline"`
	ProbeSentMonoNs     int64     `json:"probeSentMonoNs"`
	ProbeDeadlineMonoNs int64     `json:"probeDeadlineMonoNs"`
	ProbeCheckedMonoNs  int64     `json:"probeCheckedMonoNs"`
	DecisionAtSec       int64     `json:"decisionAtSec"`
	DecisionAt          time.Time `json:"decisionAt"`
	CommittedAt         time.Time `json:"committedAt"`
}

// DecisionObserver observes committed timing after the decision transaction ends.
type DecisionObserver interface {
	ObserveCommittedDecision(DecisionTiming)
}

// Config configures the supplier C resource access gateway domain Service.
type Config struct {
	RecordWorkbenchEvidence bool
	Store                   GatewayStore
	ReceiptStore            ReceiptStore
	State                   ledger.StateSource
	CertChecker             CertificationChecker
	DIDs                    protocol.DIDResolver
	Policy                  *policy.VerifiedBundle
	PolicyArchive           map[string]*policy.VerifiedBundle
	SignatureCache          *protocol.SignatureCache
	AuditorDIDs             []string
	VerifierID              string
	DeploymentID            string
	ServiceDID              string
	Audience                string
	SupplierID              string
	ClockErrorMargin        time.Duration
	NowFn                   func() time.Time

	DecisionObserver DecisionObserver
}

// Service implements pure domain operations for supplier C's resource access gateway.
type Service struct {
	cfg      Config
	receipts *ReceiptDelivery
	store    GatewayStore
}

// ContextUpdateRequest models trusted context observation updates for a task.
type ContextUpdateRequest struct {
	ExpectedContextVersion int64  `json:"expectedContextVersion"`
	SourceID               string `json:"sourceId"`
	ObservedAt             int64  `json:"observedAt"`
	RiskLevel              string `json:"riskLevel"`
	AccessDeadline         int64  `json:"accessDeadline"`
}

// ContextResponse models the persisted trusted context state for a task.
type ContextResponse = TrustedContext

// ReadyStatus captures supplier C gateway readiness metadata across Fabric and centralized modes.
type ReadyStatus struct {
	Status       string     `json:"status"`
	DeploymentID string     `json:"deploymentId"`
	ServiceDID   string     `json:"serviceDid"`
	PolicyDigest string     `json:"policyDigest"`
	StateSource  string     `json:"stateSource"`
	Revision     *int64     `json:"revision"`
	StateReadAt  *time.Time `json:"stateReadAt"`
	ProbeBlock   *uint64    `json:"probeBlock"`
}

// DecisionRecord holds a recorded decision and its state checkpoint.
type DecisionRecord = gatewaymodel.DecisionRecord
type FabricCheckpoint = gatewaymodel.FabricCheckpoint
type CentralCheckpoint = gatewaymodel.CentralCheckpoint

// NewService constructs a configured gateway domain Service.
func NewService(cfg Config) (*Service, error) {
	if cfg.Store == nil || cfg.ReceiptStore == nil {
		return nil, fmt.Errorf("gateway repository and receipt store are required")
	}
	if cfg.State == nil {
		return nil, fmt.Errorf("gateway state source is required")
	}
	if cfg.DIDs == nil {
		return nil, fmt.Errorf("gateway did resolver is required")
	}
	if cfg.Policy == nil || cfg.Policy.Digest() == "" {
		return nil, fmt.Errorf("gateway policy bundle is required")
	}
	if cfg.DeploymentID == "" || cfg.ServiceDID == "" || cfg.Audience == "" {
		return nil, fmt.Errorf("gateway deploymentId, serviceDid, and audience are required")
	}
	if cfg.SupplierID == "" {
		cfg.SupplierID = cfg.ServiceDID
	}
	return &Service{
		cfg:      cfg,
		receipts: NewReceiptDelivery(cfg.ReceiptStore, cfg.DeploymentID),
		store:    cfg.Store,
	}, nil
}

func (s *Service) now() time.Time {
	if s.cfg.NowFn != nil {
		return s.cfg.NowFn()
	}
	return time.Now()
}

// UpdateContext performs an optimistic-concurrency update of the trusted context row for taskID.
func (s *Service) UpdateContext(ctx context.Context, taskID string, req ContextUpdateRequest) (*ContextResponse, error) {
	if strings.TrimSpace(taskID) == "" {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "taskId path parameter is required")
	}
	if strings.TrimSpace(req.SourceID) == "" ||
		(req.RiskLevel != policy.RiskNormal && req.RiskLevel != policy.RiskElevated && req.RiskLevel != policy.RiskBlocked) ||
		req.ObservedAt <= 0 || req.AccessDeadline <= req.ObservedAt || req.ExpectedContextVersion < 0 {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid context observation fields")
	}

	if req.ExpectedContextVersion == math.MaxInt64 {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "context version cannot be incremented")
	}
	observation := &ContextResponse{
		DeploymentID:   s.cfg.DeploymentID,
		TaskID:         taskID,
		ContextVersion: req.ExpectedContextVersion + 1,
		SourceID:       req.SourceID,
		ObservedAt:     req.ObservedAt,
		RiskLevel:      req.RiskLevel,
		AccessDeadline: req.AccessDeadline,
	}
	advanced, err := s.store.AdvanceTrustedContext(ctx, *observation)
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "commit trusted context", err)
	}
	if !advanced {
		return nil, registry.NewError(protocol.ErrCodeStateChanged, "trusted context expectedContextVersion mismatch")
	}
	return observation, nil
}

// GetDecision loads a persisted decision record by ID within this service's deployment.
func (s *Service) GetDecision(ctx context.Context, id string) (*DecisionRecord, error) {
	if strings.TrimSpace(id) == "" {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "decision id is required")
	}

	return s.ReadDecision(ctx, id, "", true)
}

// CheckReady verifies that policy, state freshness, database connectivity, and required
// domain authority certifications are ready to serve requests.
func (s *Service) CheckReady(ctx context.Context) (*ReadyStatus, error) {
	if s.cfg.Policy == nil {
		return nil, registry.NewError(protocol.ErrCodeStateUnavailable, "policy bundle not loaded")
	}
	view, err := s.cfg.State.AssembleSnapshot(ctx, "", s.now())
	if err != nil {
		return nil, err
	}
	if err := s.cfg.Policy.ValidateBinding(s.cfg.DeploymentID, s.cfg.ServiceDID, view.Snapshot.Root); err != nil {
		return nil, err
	}
	fresh, err := s.cfg.State.CheckFresh(ctx, view)
	if err != nil {
		return nil, err
	}
	if err := s.store.Ping(ctx); err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "ping database", err)
	}
	if s.cfg.CertChecker != nil {
		for _, domID := range []string{"A", "C"} {
			dom, ok := view.Snapshot.Domains[domID]
			if !ok {
				return nil, registry.NewError(protocol.ErrCodeStateUnavailable, "required readiness domain missing")
			}
			if _, ok := view.Snapshot.Certifications[dom.Certification]; !ok {
				return nil, registry.NewError(protocol.ErrCodeStateUnavailable, "required readiness certification missing")
			}
			if err := s.checkSyncedCertification(ctx, domID); err != nil {
				return nil, err
			}
		}
	}

	var probeBlock *uint64
	if view.StateSource == ledger.SourceFabric && fresh.FabricProbe != nil {
		b := fresh.FabricProbe.ProbeBlock
		probeBlock = &b
	}
	return &ReadyStatus{
		Status:       "READY",
		DeploymentID: s.cfg.DeploymentID,
		ServiceDID:   s.cfg.ServiceDID,
		PolicyDigest: s.cfg.Policy.Digest(),
		StateSource:  view.StateSource,
		Revision:     centralRevision(view),
		StateReadAt:  centralReadAt(view),
		ProbeBlock:   probeBlock,
	}, nil
}

func (s *Service) checkSyncedCertification(ctx context.Context, domainID string) error {
	if s.cfg.CertChecker == nil {
		return nil
	}
	synced, err := s.cfg.CertChecker.HasSyncedCertification(ctx, domainID)
	if err != nil {
		if registry.CodeOf(err) != "" {
			return err
		}
		return registry.WrapError(protocol.ErrCodeMaterialNotSynced, fmt.Sprintf("check synced certification for domain %q", domainID), err)
	}
	if !synced {
		return registry.NewError(protocol.ErrCodeMaterialNotSynced, fmt.Sprintf("domain %q certification material is not synced", domainID))
	}
	return nil
}
