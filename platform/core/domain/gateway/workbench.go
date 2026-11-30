package gateway

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"grad/platform/core/ledger"
	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
	"grad/protocol/registry"
)

type IdentityEvidence = gatewaymodel.IdentityEvidence
type DisclosureEvidence = gatewaymodel.DisclosureEvidence
type DelegationEvidence = gatewaymodel.DelegationEvidence
type DecisionSummary = gatewaymodel.DecisionSummary
type DecisionProof = gatewaymodel.DecisionProof
type TaskEvidence = gatewaymodel.TaskEvidence

func (s *Service) recordWorkbenchProof(ctx context.Context, pre *precheckResult, decision string) error {
	snap := pre.view.Snapshot
	verified := pre.verified
	proof := DecisionProof{
		Identity: []IdentityEvidence{{DID: snap.Root.DID, Kind: "ROOT", Status: registry.Active,
			KeyVersion: snap.Root.KeyVersion, DecisionID: decision}},
	}
	seen := make(map[string]bool)
	addIdentity := func(did, issuer string) {
		if seen[did] {
			return
		}
		id, ok := snap.Identities[did]
		if !ok {
			return
		}
		seen[did] = true
		cert := snap.Certifications[snap.Domains[id.Domain].Certification]
		proof.Identity = append(proof.Identity, IdentityEvidence{
			DID: did, IssuerDID: issuer, DomainID: id.Domain, Kind: id.Kind, Status: id.Status, KeyVersion: id.KeyVersion,
			CertificationID: cert.ID, CertificationHash: cert.Digest, DecisionID: decision,
		})
	}
	addCredential := func(cred *protocol.VerifiedIdentityCredential) {
		claims := cred.Claims
		issuer := snap.Identities[claims.Issuer]
		addIdentity(snap.Domains[issuer.Domain].DID, snap.Root.DID)
		addIdentity(claims.Issuer, snap.Domains[issuer.Domain].DID)
		addIdentity(claims.Sub, claims.Issuer)
		attrs := make(map[string]string, 2)
		for _, key := range []string{"domain", "role"} {
			if value, ok := cred.Disclosed[key]; ok {
				attrs[key] = value
			}
		}
		proof.Disclosures = append(proof.Disclosures, DisclosureEvidence{
			SubjectDID: claims.Sub, IssuerDID: claims.Issuer, CredentialID: claims.ID,
			SubjectKeyVersion: claims.AppKeyVersion, IssuerKeyVersion: claims.IssuerKeyVersion,
			Disclosed: attrs, Status: snap.Credentials[claims.ID].Status, DecisionID: decision,
		})
	}
	addCredential(verified.LeafCredential)
	credentialIDs := make([]string, 0, len(verified.AncestorCreds))
	for id := range verified.AncestorCreds {
		credentialIDs = append(credentialIDs, id)
	}
	slices.Sort(credentialIDs)
	for _, id := range credentialIDs {
		addCredential(verified.AncestorCreds[id])
	}
	for _, hop := range verified.Grants {
		claims := hop.Claims
		item := DelegationFromAnchor(snap.Grants[claims.ID])
		item.MaxAmountMinor, item.DecisionID = claims.MaxAmountMinor, decision
		proof.Delegations = append(proof.Delegations, item)
	}
	return s.store.InsertWorkbenchProof(ctx, decision, proof)
}

// DelegationFromAnchor converts an on-chain Grant anchor into a DelegationEvidence summary.
func DelegationFromAnchor(g registry.Grant) DelegationEvidence {
	return DelegationEvidence{GrantID: g.ID, ParentID: g.Parent, RootID: g.Root, Mode: g.Mode, IssuerDID: g.Issuer,
		GranteeDID: g.Grantee, Status: g.Status, Revision: g.Revision, RemainingDepth: int64(g.Depth), NBF: g.NBF, EXP: g.EXP}
}

// ReadDecision returns the original decision only to its request actor or a verified auditor.
// When the decision does not exist or is outside scope, it returns an error matching ErrDecisionNotFound.
func (s *Service) ReadDecision(ctx context.Context, id, actor string, auditor bool) (*DecisionRecord, error) {
	rec, err := s.store.GetDecision(ctx, id, actor, auditor)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return nil, registry.WrapError(protocol.ErrCodeInvalidSchema, "decision not found", ErrDecisionNotFound)
	}
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "read scoped decision", err)
	}
	return &rec, nil
}

// ReadTaskEvidence returns shareable fields for one caller and task inside a consistent
// REPEATABLE READ read-only transaction.
func (s *Service) ReadTaskEvidence(ctx context.Context, actor, taskID string) (*TaskEvidence, error) {
	var evidence *TaskEvidence
	err := s.store.Read(ctx, func(ctx context.Context) error {
		var err error
		evidence, err = s.store.ReadTaskEvidence(ctx, actor, taskID)
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(evidence.Decisions, func(a, b DecisionSummary) int {
		return cmp.Compare(a.DecisionAt, b.DecisionAt)
	})
	return evidence, nil
}

// recordInactiveRejection records an actual precheck rejection without
// consuming the challenge or assigning a business decision ID.
func (s *Service) recordInactiveRejection(ctx context.Context, pkg *protocol.AccessEvidencePackage, view *ledger.StateSnapshot, leaf, requestID string, now time.Time, err error) error {
	code := registry.CodeOf(err)
	if code != protocol.ErrCodeAncestorInactive && code != protocol.ErrCodeGrantInactive {
		return nil
	}
	if view == nil || view.Snapshot == nil || view.StateSource != ledger.SourceFabric {
		return nil
	}
	var failed *string
	for current := leaf; current != ""; {
		anchor, known := view.Snapshot.Grants[current]
		if !known {
			break
		}
		if anchor.Status != registry.Active || !anchor.Interval.Current(now, registry.ClockError) {
			failed = &anchor.ID
			break
		}
		current = anchor.Parent
	}
	if failed == nil {
		return nil
	}
	blockNo, blockHash := fabricCoords(view)
	var probeTxID string
	var probeDeadline int64
	if view.Fabric != nil && view.Fabric.Probe != nil {
		probeTxID = view.Fabric.Probe.TxID
		probeDeadline = view.Fabric.Probe.Deadline.Unix()
	}
	item := DecisionSummary{
		RequestID: requestID, Action: pkg.Request.Action, Outcome: "REJECTED", Code: code, FailedObjectID: failed,
		BlockNumber: blockNo, BlockHash: blockHash, DecisionAt: now.Unix(),
		ProbeTxID: probeTxID, ProbeDeadline: probeDeadline,
	}
	return s.store.InsertWorkbenchRejection(ctx, pkg.Request.Actor, pkg.Request.TaskID, item)
}
