package delegation

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"grad/framework/ledger"
	"grad/protocol"
	"grad/protocol/registry"
)

// GrantKey binds a retained delivery to one deployment and recipient.
type GrantKey struct {
	DeploymentID string
	Recipient    string
	ID           string
}

type Material struct {
	Canonical []byte
	Digest    string
}

type Publication struct {
	GrantKey
	Material
	Commit      ledger.CommitEvidence
	TxID        string
	PublishedAt int64
}

// Repository retains the first accepted immutable publication or receipt.
// A conflicting digest must be rejected, including under concurrent insertion.
type Repository interface {
	PublishGrant(context.Context, Publication) error
	ReceiveGrant(context.Context, GrantKey, Material, int64) error
	PublishedGrant(context.Context, GrantKey) (Material, error)
	ReceivedGrant(context.Context, GrantKey) (Material, error)
}

// WriteGrant submits a journaled registration or atomic replacement and returns
// the original transaction's receipt, including on exact retries.
type WriteGrant func(context.Context, string, registry.Management, string, json.RawMessage) (*ledger.OperationReceipt, error)

// GrantInitiation reads the task and candidate grant's dependencies at a single
// approved checkpoint. The repository for the state snapshot belongs to the host.
type GrantInitiation func(context.Context, protocol.GrantClaims, time.Time) (*protocol.SnapshotView, error)

type Config struct {
	DeploymentID string
	State        ledger.StateSource
	Initiation   GrantInitiation
	Write        WriteGrant
	Materials    Repository
	DIDs         protocol.DIDResolver
	Modes        *AuthModeRegistry
	Operators    *protocol.OperatorRegistry
	Now          func() time.Time
}

type Service struct {
	cfg Config
}

func New(cfg Config) (*Service, error) {
	if !registry.IsDigest(cfg.DeploymentID) || cfg.State == nil || cfg.Initiation == nil ||
		cfg.Write == nil || cfg.Materials == nil || cfg.DIDs == nil {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "delegation requires deployment, state, writer, repository, and DID resolver")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Service{cfg: cfg}, nil
}

type Submission struct {
	Key      string
	Caller   registry.Management
	Evidence protocol.DelegationEvidence
	Replace  *registry.Mutation
}

type AnchoredGrant struct {
	Record   registry.Grant
	Receipt  *ledger.OperationReceipt
	Delivery string
}

// Submit verifies the candidate scope before writing. After confirmation it
// re-verifies the delivery against the committed grant and current authorities.
// The caller retains the same signed candidate to resume after an uncertain result.
func (s *Service) Submit(ctx context.Context, input Submission) (*AnchoredGrant, error) {
	claims, raw, err := candidate(input.Evidence)
	if err != nil {
		return nil, err
	}
	if input.Key == "" || !input.Caller.Valid() || claims.DeploymentID != s.cfg.DeploymentID {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "grant operation binding mismatch")
	}
	material, err := materialFor(input.Evidence)
	if err != nil {
		return nil, err
	}
	now := s.cfg.Now().UTC()
	anchor := anchorFor(claims, raw)
	before, err := s.cfg.Initiation(ctx, claims, now)
	if err != nil {
		return nil, err
	}
	if before == nil || before.DeploymentID != s.cfg.DeploymentID || before.Identities[claims.Issuer].Management != input.Caller {
		return nil, registry.NewError(protocol.ErrCodeRootAuthorityInvalid, "grant caller does not match the issuer")
	}
	projected := *before
	projected.Grants = maps.Clone(before.Grants)
	if projected.Grants == nil {
		projected.Grants = make(map[string]registry.Grant)
	}
	anchor.Version = registry.Version{Status: registry.Active, Revision: 1}
	projected.Grants[claims.ID] = anchor
	if err := s.verify(ctx, &projected, input.Evidence); err != nil {
		return nil, err
	}
	anchor.Version = registry.Version{}
	method, body := "RegisterGrant", any(anchor)
	if input.Replace != nil {
		method, body = "ReplaceGrant", registry.Replacement{Old: *input.Replace, New: anchor}
	}
	serialized, err := protocol.MarshalJCS(body)
	if err != nil {
		return nil, err
	}
	receipt, err := s.cfg.Write(ctx, input.Key, input.Caller, method, serialized)
	if err != nil {
		return nil, err
	}
	if !receipt.Confirmed() {
		return nil, registry.NewError(protocol.ErrCodeStateUnavailable, "grant transaction is not confirmed")
	}
	snapshot, err := s.snapshot(ctx, claims.ID)
	if err != nil {
		return nil, err
	}
	if err := s.verify(ctx, snapshot, input.Evidence); err != nil {
		return nil, err
	}
	key := GrantKey{DeploymentID: s.cfg.DeploymentID, Recipient: claims.Grantee, ID: claims.ID}
	if err := s.cfg.Materials.PublishGrant(ctx, Publication{
		GrantKey: key, Material: material, Commit: *receipt.Commit,
		TxID: receipt.TxID, PublishedAt: s.cfg.Now().Unix(),
	}); err != nil {
		return nil, err
	}
	return &AnchoredGrant{Record: snapshot.Grants[claims.ID], Receipt: receipt, Delivery: material.Digest}, nil
}

// Receive binds a delivery to the recipient authenticated by the host and
// persists it only after the complete path verifies against active state.
func (s *Service) Receive(ctx context.Context, recipient string, evidence protocol.DelegationEvidence) (string, error) {
	claims, _, err := candidate(evidence)
	if err != nil {
		return "", err
	}
	if claims.DeploymentID != s.cfg.DeploymentID || evidence.Holder != recipient || claims.Grantee != recipient {
		return "", registry.NewError(protocol.ErrCodeBindingMismatch, "delivery does not belong to the authenticated recipient")
	}
	snapshot, err := s.snapshot(ctx, claims.ID)
	if err != nil {
		return "", err
	}
	if err := s.verify(ctx, snapshot, evidence); err != nil {
		return "", err
	}
	material, err := materialFor(evidence)
	if err != nil {
		return "", err
	}
	key := GrantKey{DeploymentID: s.cfg.DeploymentID, Recipient: recipient, ID: claims.ID}
	return material.Digest, s.cfg.Materials.ReceiveGrant(ctx, key, material, s.cfg.Now().Unix())
}

// Delivery returns immutable evidence previously published or received for a
// host-authorized subject. Access and forwarding still recheck current state.
func (s *Service) Delivery(ctx context.Context, recipient, id string, received bool) (protocol.DelegationEvidence, error) {
	key := GrantKey{DeploymentID: s.cfg.DeploymentID, Recipient: recipient, ID: id}
	read := s.cfg.Materials.PublishedGrant
	if received {
		read = s.cfg.Materials.ReceivedGrant
	}
	material, err := read(ctx, key)
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	var evidence protocol.DelegationEvidence
	if protocol.DigestBytes(material.Canonical) != material.Digest {
		return evidence, registry.NewError(protocol.ErrCodeMaterialInvalid, "retained delegation digest mismatch")
	}
	if err := protocol.DecodeStrictJSON(material.Canonical, &evidence); err != nil {
		return protocol.DelegationEvidence{}, err
	}
	claims, _, err := candidate(evidence)
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	if claims.ID != key.ID || claims.DeploymentID != key.DeploymentID || evidence.Holder != key.Recipient || claims.Grantee != key.Recipient {
		return protocol.DelegationEvidence{}, registry.NewError(protocol.ErrCodeBindingMismatch, "retained delegation key mismatch")
	}
	return evidence, nil
}

func (s *Service) verify(ctx context.Context, snapshot *protocol.SnapshotView, evidence protocol.DelegationEvidence) error {
	verified, err := s.cfg.Operators.VerifyDelegation(ctx, evidence, snapshot, s.cfg.DIDs)
	if err != nil {
		return err
	}
	return s.cfg.Modes.ValidateRoot(ctx, snapshot, verified[0].Claims)
}

func (s *Service) snapshot(ctx context.Context, grantID string) (*protocol.SnapshotView, error) {
	view, err := s.cfg.State.AssembleSnapshot(ctx, grantID, s.cfg.Now().UTC())
	if err != nil {
		return nil, err
	}
	if view == nil || view.Snapshot == nil || view.Snapshot.DeploymentID != s.cfg.DeploymentID {
		return nil, registry.NewError(protocol.ErrCodeStateUnavailable, "grant state unavailable")
	}
	return view.Snapshot, nil
}

func candidate(evidence protocol.DelegationEvidence) (protocol.GrantClaims, string, error) {
	var claims protocol.GrantClaims
	if len(evidence.Grants) < 1 || len(evidence.Grants) > protocol.MaxGrantDepth+1 {
		return claims, "", registry.NewError(protocol.ErrCodeInvalidSchema, "invalid delegation evidence length")
	}
	raw := evidence.Grants[len(evidence.Grants)-1]
	jws, err := protocol.ParseCompactJWS(raw, protocol.TypeGrantJWS)
	if err != nil {
		return claims, "", err
	}
	if err := protocol.DecodeStrictJSON(jws.PayloadBytes, &claims); err != nil {
		return claims, "", err
	}
	return claims, raw, nil
}

func anchorFor(claims protocol.GrantClaims, raw string) registry.Grant {
	anchor := registry.Grant{
		Bound: registry.Bound{DeploymentID: claims.DeploymentID}, ID: claims.ID,
		Root: claims.RootID, Task: claims.TaskID, Mode: claims.AuthorizationMode, Domain: claims.PrincipalDomain,
		Resource: claims.ResourceID, Issuer: claims.Issuer, Grantee: claims.Grantee,
		IssuerKeyVersion: claims.IssuerKeyVersion, GranteeKeyVersion: claims.GranteeKeyVersion,
		IssuerCredential: claims.IssuerCredentialID, GranteeCredential: claims.GranteeCredentialID,
		Depth: claims.RemainingDepth, Digest: protocol.DigestBytes([]byte(raw)),
		Interval: registry.Interval{NBF: claims.NBF, EXP: claims.EXP},
	}
	if claims.ParentID != nil && claims.ParentDigest != nil {
		anchor.Parent, anchor.ParentDigest = *claims.ParentID, *claims.ParentDigest
	}
	return anchor
}

func materialFor(evidence protocol.DelegationEvidence) (Material, error) {
	canonical, err := protocol.MarshalJCS(evidence)
	if err != nil {
		return Material{}, err
	}
	if len(canonical) > protocol.MaxJSONBytes {
		return Material{}, registry.NewError(protocol.ErrCodePayloadTooLarge, "delegation evidence exceeds the wire limit")
	}
	return Material{Canonical: canonical, Digest: protocol.DigestBytes(canonical)}, nil
}
