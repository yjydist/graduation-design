package registry

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"grad/platform/core/ledger"
	"grad/platform/internal/registrymodel"
	"grad/protocol"
	preg "grad/protocol/registry"
)

// IssuerDeliveryMaterial holds the issuer and domain verification material required
// to publish a grant outbox entry and deliver a wallet receipt after on-chain anchoring.
type IssuerDeliveryMaterial struct {
	DomainID               string
	IssuerKeyID            string
	IssuerPublicKey        *ecdsa.PublicKey
	CredentialIssuerPubKey *ecdsa.PublicKey
	ServicePresentation    string
	DomainCertificationJWS string
}

// GrantAnchorConfig configures GrantAnchorService for anchoring delegated and replacement
// grants through the deployment's ledger journal and synchronizing controlled deliveries.
type GrantAnchorConfig struct {
	DeploymentID        string
	RootPublicKey       *ecdsa.PublicKey
	WriteOperation      func(ctx context.Context, key, role, method string, raw []byte) (*ledger.OperationReceipt, error)
	AwaitEndorsers      func(ctx context.Context, commit ledger.CommitEvidence) error
	Delivery            *DeliveryService
	ReplacementIssuance func(domainID string) IssuanceStore
	TaskSpec            protocol.TaskSpec
	SnapshotBuilder     func(time.Time) *protocol.SnapshotView
	ResolveIssuer       func(actor string) (IssuerDeliveryMaterial, bool, error)
	Now                 func() time.Time
}

// AnchorGrantRequest contains the signed child grant material to anchor via RegisterGrant.
type AnchorGrantRequest struct {
	Claims      protocol.GrantClaims
	RawGrantJWS string
	GrantDigest string
	ParentID    string
	IssuerActor string
}

// ReplaceGrantAnchorRequest contains the old grant reference and signed replacement grant
// material to atomically submit via ReplaceGrant.
type ReplaceGrantAnchorRequest struct {
	OldGrantID               string
	OldGrantRevision         uint64
	OldGrantDigest           string
	NewClaims                protocol.GrantClaims
	NewRawGrantJWS           string
	NewGrantDigest           string
	IssuerActor              string
	RequestedLifetimeSeconds int64
	Reason                   string
}

// AnchorGrantResult reports the committed chain grant and original ledger operation.
type AnchorGrantResult struct {
	Anchored    bool
	Grant       preg.Grant
	Operation   *ledger.OperationReceipt
	Replacement *protocol.ParsedGrant
}

// GrantAnchorService coordinates chain grant construction, original-txID
// submission, commit visibility, and controlled grant delivery.
type GrantAnchorService struct {
	deploymentID        string
	rootPub             *ecdsa.PublicKey
	writeOp             func(ctx context.Context, key, role, method string, raw []byte) (*ledger.OperationReceipt, error)
	awaitEndorsers      func(ctx context.Context, commit ledger.CommitEvidence) error
	deliver             *DeliveryService
	replacementIssuance func(string) IssuanceStore
	taskSpec            protocol.TaskSpec
	snapshotBuilder     func(time.Time) *protocol.SnapshotView
	resolveIssuer       func(actor string) (IssuerDeliveryMaterial, bool, error)
	now                 func() time.Time
}

// NewGrantAnchorService validates cfg and constructs a GrantAnchorService.
func NewGrantAnchorService(cfg GrantAnchorConfig) (*GrantAnchorService, error) {
	depID := strings.TrimSpace(cfg.DeploymentID)
	if depID == "" {
		return nil, errors.New("registry: deploymentId is required for GrantAnchorService")
	}
	if cfg.WriteOperation == nil {
		return nil, errors.New("registry: ledger journal writer is required for GrantAnchorService")
	}
	if cfg.Delivery != nil && (cfg.ResolveIssuer == nil || cfg.SnapshotBuilder == nil || cfg.RootPublicKey == nil || cfg.ReplacementIssuance == nil) {
		return nil, errors.New("registry: configured grant delivery requires issuer, snapshot, root, and replacement storage")
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &GrantAnchorService{
		deploymentID:        depID,
		rootPub:             cfg.RootPublicKey,
		writeOp:             cfg.WriteOperation,
		awaitEndorsers:      cfg.AwaitEndorsers,
		deliver:             cfg.Delivery,
		replacementIssuance: cfg.ReplacementIssuance,
		taskSpec:            cfg.TaskSpec,
		snapshotBuilder:     cfg.SnapshotBuilder,
		resolveIssuer:       cfg.ResolveIssuer,
		now:                 nowFn,
	}, nil
}

// BuildChainGrant maps signed protocol.GrantClaims and its JWS digest into the on-chain
// registry.Grant anchor record for deploymentID.
func BuildChainGrant(deploymentID string, claims protocol.GrantClaims, digest, parentOverride string) preg.Grant {
	parentID, parentDigest := parentOverride, ""
	if claims.ParentID != nil && *claims.ParentID != "" {
		parentID = *claims.ParentID
	}
	if claims.ParentDigest != nil {
		parentDigest = *claims.ParentDigest
	}
	return preg.Grant{
		Bound:             preg.Bound{DeploymentID: deploymentID},
		ID:                claims.ID,
		Schema:            preg.Schema,
		Parent:            parentID,
		ParentDigest:      parentDigest,
		Root:              claims.RootID,
		Task:              claims.TaskID,
		Mode:              claims.AuthorizationMode,
		Domain:            claims.PrincipalDomain,
		Resource:          claims.ResourceID,
		Issuer:            claims.Issuer,
		Grantee:           claims.Grantee,
		IssuerKeyVersion:  claims.IssuerKeyVersion,
		GranteeKeyVersion: claims.GranteeKeyVersion,
		IssuerCredential:  claims.IssuerCredentialID,
		GranteeCredential: claims.GranteeCredentialID,
		Depth:             uint8(claims.RemainingDepth),
		Digest:            digest,
		Interval:          preg.Interval{NBF: claims.NBF, EXP: claims.EXP},
	}
}

// AnchorGrant submits RegisterGrant using a deterministic original-txID key, awaits endorser
// commit visibility, and publishes controlled outbox/receipt delivery when configured.
func (s *GrantAnchorService) AnchorGrant(ctx context.Context, req AnchorGrantRequest) (*AnchorGrantResult, error) {
	if s == nil {
		return nil, errors.New("registry: GrantAnchorService is nil")
	}
	if strings.TrimSpace(req.Claims.ID) == "" || strings.TrimSpace(req.IssuerActor) == "" {
		return nil, preg.NewError(preg.ErrCodeInvalidSchema, "grant id and issuerActor are required")
	}
	chainGrant := BuildChainGrant(s.deploymentID, req.Claims, req.GrantDigest, req.ParentID)
	raw, err := json.Marshal(chainGrant)
	if err != nil {
		return nil, err
	}
	opKey := "mcp-anchor/" + preg.Digest([]byte(req.Claims.ID))[:24]
	op, err := s.writeOp(ctx, opKey, req.IssuerActor, "RegisterGrant", raw)
	if err != nil {
		return nil, err
	}
	if err := requireConfirmedGrantOperation(op); err != nil {
		return nil, err
	}
	if s.awaitEndorsers != nil {
		if err := s.awaitEndorsers(ctx, *op.Commit); err != nil {
			return nil, err
		}
	}
	material, err := s.deliveryIssuer(req.IssuerActor)
	if err != nil {
		return nil, err
	}
	if err := s.deliverAnchoredGrant(ctx, material, chainGrant, req.RawGrantJWS, op); err != nil {
		return nil, err
	}
	return &AnchorGrantResult{
		Anchored:  true,
		Grant:     chainGrant,
		Operation: op,
	}, nil
}

// ReplaceGrant atomically submits ReplaceGrant to revoke the old grant and anchor the new grant,
// awaits endorser commit visibility, and publishes controlled outbox/receipt delivery when configured.
func (s *GrantAnchorService) ReplaceGrant(ctx context.Context, req ReplaceGrantAnchorRequest) (*AnchorGrantResult, error) {
	if s == nil {
		return nil, errors.New("registry: GrantAnchorService is nil")
	}
	if strings.TrimSpace(req.OldGrantID) == "" || strings.TrimSpace(req.NewClaims.ID) == "" || strings.TrimSpace(req.IssuerActor) == "" {
		return nil, preg.NewError(preg.ErrCodeInvalidSchema, "oldGrantId, replacement grant id, and issuerActor are required")
	}
	rev := req.OldGrantRevision
	if rev == 0 {
		rev = 1
	}
	old := preg.Mutation{
		Bound:            preg.Bound{DeploymentID: s.deploymentID},
		ID:               req.OldGrantID,
		ExpectedRevision: rev,
		ExpectedDigest:   req.OldGrantDigest,
		Reason:           req.Reason,
	}
	opKey := "mcp-replace/" + preg.Digest([]byte(req.OldGrantID + "/" + req.NewClaims.ID))[:24]
	material, err := s.deliveryIssuer(req.IssuerActor)
	if err != nil {
		return nil, err
	}
	replacement := &protocol.ParsedGrant{Claims: req.NewClaims, Raw: req.NewRawGrantJWS, Digest: req.NewGrantDigest}
	if s.deliver != nil {
		replacement, err = s.reserveReplacement(ctx, material, opKey, old, req)
		if err != nil {
			return nil, err
		}
	}
	chainGrant := BuildChainGrant(s.deploymentID, replacement.Claims, replacement.Digest, "")
	raw, err := json.Marshal(preg.Replacement{Old: old, New: chainGrant})
	if err != nil {
		return nil, err
	}
	op, err := s.writeOp(ctx, opKey, req.IssuerActor, "ReplaceGrant", raw)
	if err != nil {
		return nil, err
	}
	if err := requireConfirmedGrantOperation(op); err != nil {
		return nil, err
	}
	if s.awaitEndorsers != nil {
		if err := s.awaitEndorsers(ctx, *op.Commit); err != nil {
			return nil, err
		}
	}
	if err := s.deliverAnchoredGrant(ctx, material, chainGrant, replacement.Raw, op); err != nil {
		return nil, err
	}
	return &AnchorGrantResult{
		Anchored:    true,
		Grant:       chainGrant,
		Operation:   op,
		Replacement: replacement,
	}, nil
}

// reserveReplacement durably binds the caller's terms to the first signed
// grant. An identical retry may produce another signature or validity window,
// but submission and delivery always use the stored material.
func (s *GrantAnchorService) reserveReplacement(ctx context.Context, material IssuerDeliveryMaterial, opKey string, old preg.Mutation, req ReplaceGrantAnchorRequest) (*protocol.ParsedGrant, error) {
	candidate, err := protocol.ParseAndVerifyGrant(req.NewRawGrantJWS, material.IssuerPublicKey, material.IssuerKeyID)
	if err != nil {
		return nil, err
	}
	if candidate.Claims.ID != req.NewClaims.ID || candidate.Digest != req.NewGrantDigest || candidate.Claims.DeploymentID != s.deploymentID {
		return nil, preg.NewError(preg.ErrCodeBindingMismatch, "signed replacement differs from the request")
	}
	digest, err := replacementIntentDigest(old, candidate.Claims, req.RequestedLifetimeSeconds)
	if err != nil {
		return nil, err
	}
	store := s.replacementIssuance(material.DomainID)
	issue := registrymodel.GrantIssuance{ID: candidate.Claims.ID, Issuer: candidate.Claims.Issuer, Key: opKey, RequestDigest: digest, JWS: candidate.Raw}
	stored, err := retainGrantIssuance(ctx, store, issue)
	if err != nil {
		return nil, err
	}
	if stored.JWS == candidate.Raw {
		return candidate, nil
	}
	original, err := protocol.ParseAndVerifyGrant(stored.JWS, material.IssuerPublicKey, material.IssuerKeyID)
	if err != nil {
		return nil, preg.WrapError(preg.ErrCodeMaterialInvalid, "invalid stored replacement", err)
	}
	originalDigest, err := replacementIntentDigest(old, original.Claims, req.RequestedLifetimeSeconds)
	if err != nil {
		return nil, err
	}
	if originalDigest != digest {
		return nil, preg.NewError(preg.ErrCodeMaterialInvalid, "stored replacement differs from the original request")
	}
	return original, nil
}

func replacementIntentDigest(old preg.Mutation, claims protocol.GrantClaims, lifetime int64) (string, error) {
	claims.NBF, claims.EXP = 0, 0
	return requestHash(struct {
		Old      preg.Mutation        `json:"old"`
		Grant    protocol.GrantClaims `json:"grant"`
		Lifetime int64                `json:"lifetime"`
	}{Old: old, Grant: claims, Lifetime: lifetime})
}

func (s *GrantAnchorService) deliveryIssuer(actor string) (IssuerDeliveryMaterial, error) {
	if s.deliver == nil {
		return IssuerDeliveryMaterial{}, nil
	}
	material, ok, err := s.resolveIssuer(actor)
	if err != nil {
		return IssuerDeliveryMaterial{}, err
	}
	if !ok {
		return IssuerDeliveryMaterial{}, preg.NewError(preg.ErrCodeMaterialNotSynced, "issuer delivery material unavailable")
	}
	return material, nil
}

func requireConfirmedGrantOperation(op *ledger.OperationReceipt) error {
	if op.Confirmed() {
		return nil
	}
	if op == nil {
		return errors.New("expected confirmed grant operation")
	}
	var failure string
	if op.FailureCode != nil {
		failure = *op.FailureCode
	}
	return fmt.Errorf("%s: expected VALID, got %s at %s (failure=%s, commit=%+v)",
		op.Key, op.Status, op.Stage, failure, op.Commit)
}

func (s *GrantAnchorService) deliverAnchoredGrant(
	ctx context.Context,
	mat IssuerDeliveryMaterial,
	chainGrant preg.Grant,
	rawJWS string,
	op *ledger.OperationReceipt,
) error {
	if s.deliver == nil {
		return nil
	}
	synced, err := s.deliver.HasSyncedCertification(ctx, mat.DomainID)
	if err != nil {
		return err
	}
	if !synced {
		return preg.NewError(preg.ErrCodeMaterialNotSynced, "issuer certification required for grant delivery")
	}

	nowSec := s.now().UTC().Unix()
	snap := s.snapshotBuilder(time.Unix(nowSec, 0).UTC())
	if snap == nil {
		return preg.NewError(preg.ErrCodeStateUnavailable, "snapshot view required for grant delivery")
	}
	if snap.Grants == nil {
		snap.Grants = make(map[string]preg.Grant)
	}
	activeGrant := chainGrant
	activeGrant.Version = preg.Version{Status: preg.Active, Revision: 1}
	snap.Grants[activeGrant.ID] = activeGrant

	txID, blockNo := op.TxID, int64(1)
	if op.Commit != nil {
		blockNo = int64(op.Commit.Number)
	}
	pkg := GrantDeliveryPackage{
		DeploymentID:           s.deploymentID,
		Recipient:              chainGrant.Grantee,
		GrantID:                chainGrant.ID,
		GrantJWS:               rawJWS,
		TaskSpec:               s.taskSpec,
		ServicePresentation:    mat.ServicePresentation,
		DomainCertificationJWS: mat.DomainCertificationJWS,
	}
	if _, err := s.deliver.PublishGrantOutbox(ctx, snap, pkg, s.rootPub, mat.CredentialIssuerPubKey, mat.IssuerPublicKey, txID, blockNo, true, nowSec); err != nil {
		return err
	}
	_, _, err = s.deliver.DeliverGrantReceipt(ctx, snap, s.deploymentID, chainGrant.Grantee, chainGrant.ID, nil, s.rootPub, mat.CredentialIssuerPubKey, mat.IssuerPublicKey, nowSec)
	return err
}
