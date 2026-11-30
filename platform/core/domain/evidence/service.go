// Package evidence implements L2 five-category evidence projection and role-scoped
// decision/task evidence queries for the workbench without inbound HTTP coupling.
package evidence

import (
	"context"
	"errors"
	"time"

	"grad/platform/core/domain/auth"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/procurement"
	domreg "grad/platform/core/domain/registry"
	"grad/protocol"
	preg "grad/protocol/registry"
)

// ErrNotFound reports a missing run, root amount, task evidence, or decision record.
var ErrNotFound = preg.NewError("NOT_FOUND", "evidence not found")

// PurchaseEvidence projects quote and order artifacts bound to a procurement run.
type PurchaseEvidence struct {
	TaskID    string               `json:"taskId"`
	ProductID string               `json:"productId"`
	Quantity  int64                `json:"quantity"`
	Quotes    []domgw.QuotePayload `json:"quotes"`
	Orders    []domgw.OrderPayload `json:"orders"`
}

// WorkbenchEvidence aggregates all five evidence views (identity, disclosure, delegation,
// purchase, and gateway decisions) for a buyer's procurement run.
type WorkbenchEvidence struct {
	domgw.DecisionProof
	Purchase  PurchaseEvidence        `json:"purchase"`
	Decisions []domgw.DecisionSummary `json:"decisions"`
}

type RootGrantAmount = domgw.RootGrantAmount

// PeerEvidenceClient fetches Domain C evidence and RP root amounts over the authenticated peer channel.
type PeerEvidenceClient interface {
	FetchTaskEvidence(ctx context.Context, taskID string) (domgw.TaskEvidence, error)
	FetchRootAmount(ctx context.Context, taskID string) (RootGrantAmount, error)
}

// GrantReader loads a grant anchor by ID (abstracted for offline unit testing).
type GrantReader func(ctx context.Context, grantID string) (preg.Grant, error)

// Config configures the L2 evidence projection Service.
type Config struct {
	Procurement *procurement.Service
	Grants      *domreg.GrantOperations
	Gateway     *domgw.Service
	Peers       PeerEvidenceClient
	ReadGrant   GrantReader
}

// Service projects run evidence for buyers and role-scoped browser decision records.
type Service struct {
	cfg Config
}

// NewService constructs an evidence Service.
func NewService(cfg Config) *Service {
	return &Service{cfg: cfg}
}

// ProjectRunEvidence loads the buyer's confirmed run and projects all five evidence categories.
func (s *Service) ProjectRunEvidence(ctx context.Context, principal auth.Principal, runID string) (*WorkbenchEvidence, error) {
	if s == nil || s.cfg.Procurement == nil {
		return nil, preg.NewError(preg.ErrCodeStateUnavailable, "procurement evidence unavailable in this domain")
	}
	run, err := s.cfg.Procurement.GetRunRecord(ctx, principal.SubjectID, runID)
	if err != nil {
		if errors.Is(err, procurement.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return s.ProjectRun(ctx, run)
}

// ProjectRun projects all five evidence categories for a confirmed Run.
func (s *Service) ProjectRun(ctx context.Context, run procurement.Run) (*WorkbenchEvidence, error) {
	var source domgw.TaskEvidence
	if run.Stage == procurement.StageDispatch {
		if s.cfg.Peers == nil {
			return nil, preg.NewError(preg.ErrCodeStateUnavailable, "peer evidence client unavailable")
		}
		var err error
		source, err = s.cfg.Peers.FetchTaskEvidence(ctx, run.TaskID)
		if err != nil {
			return nil, err
		}
	}
	if source.Identity == nil {
		source.Identity = []domgw.IdentityEvidence{}
	}
	if source.Disclosures == nil {
		source.Disclosures = []domgw.DisclosureEvidence{}
	}
	if source.Decisions == nil {
		source.Decisions = []domgw.DecisionSummary{}
	}
	if source.Quotes == nil {
		source.Quotes = []domgw.QuotePayload{}
	}
	if source.Orders == nil {
		source.Orders = []domgw.OrderPayload{}
	}

	if s.cfg.ReadGrant == nil {
		return nil, preg.NewError(preg.ErrCodeStateUnavailable, "ledger grant reader unavailable")
	}

	delegations, err := s.projectDelegations(ctx, run, source.Delegations, s.cfg.ReadGrant)
	if err != nil {
		return nil, err
	}
	return &WorkbenchEvidence{
		DecisionProof: domgw.DecisionProof{
			Identity:    source.Identity,
			Disclosures: source.Disclosures,
			Delegations: delegations,
		},
		Purchase: PurchaseEvidence{
			TaskID:    run.TaskID,
			ProductID: run.Task.ProductID,
			Quantity:  run.Task.Quantity,
			Quotes:    source.Quotes,
			Orders:    source.Orders,
		},
		Decisions: source.Decisions,
	}, nil
}

func (s *Service) projectDelegations(ctx context.Context, run procurement.Run, proofs []domgw.DelegationEvidence, read GrantReader) ([]domgw.DelegationEvidence, error) {
	last := make(map[string]domgw.DelegationEvidence, len(proofs))
	for _, item := range proofs {
		last[item.GrantID] = item
	}
	delegations := []domgw.DelegationEvidence{}
	for _, hop := range []string{"G0", "G1", "G2"} {
		anchor, err := read(ctx, run.GrantID(hop))
		if errors.Is(err, procurement.ErrNotFound) || errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		item := domgw.DelegationFromAnchor(anchor)
		verified := last[anchor.ID]
		item.DecisionID, item.MaxAmountMinor = verified.DecisionID, verified.MaxAmountMinor
		if item.MaxAmountMinor == 0 {
			if s.cfg.Grants != nil {
				item.MaxAmountMinor, err = s.cfg.Grants.AnchoredAmount(ctx, anchor)
				if err != nil {
					return nil, err
				}
			}
			if item.MaxAmountMinor == 0 && hop == "G0" && anchor.Mode == preg.RP && s.cfg.Peers != nil {
				rootCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				root, err := s.cfg.Peers.FetchRootAmount(rootCtx, run.TaskID)
				cancel()
				if err != nil && !errors.Is(err, ErrNotFound) && !preg.HasCode(err, "NOT_FOUND") {
					return nil, err
				}
				if err == nil {
					if root.Digest != anchor.Digest || root.MaxAmountMinor <= 0 || root.MaxAmountMinor > protocol.MaxSafeInt {
						return nil, preg.NewError(preg.ErrCodeBindingMismatch, "root amount differs from the grant anchor")
					}
					item.MaxAmountMinor = root.MaxAmountMinor
				}
			}
		}
		delegations = append(delegations, item)
	}
	return delegations, nil
}

// ReadDecision returns a role-scoped gateway decision record for a browser principal.
func (s *Service) ReadDecision(ctx context.Context, principal auth.Principal, decisionID string) (*domgw.DecisionRecord, error) {
	if s == nil || s.cfg.Gateway == nil {
		return nil, preg.NewError(preg.ErrCodeStateUnavailable, "gateway evidence unavailable")
	}
	rec, err := s.cfg.Gateway.ReadDecision(ctx, decisionID, principal.SubjectID,
		principal.DomainID == "C" && principal.Role == auth.RoleAuditor)
	if errors.Is(err, domgw.ErrDecisionNotFound) {
		return nil, ErrNotFound
	}
	return rec, err
}
