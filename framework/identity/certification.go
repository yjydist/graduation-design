package identity

import (
	"context"
	"time"

	"grad/framework/ledger"
	"grad/protocol"
	"grad/protocol/registry"
)

type CertificationKey struct {
	DeploymentID string
	DomainID     string
	ID           string
	Recipient    string
}

type CertificationMaterial struct {
	JWS    string
	Digest string
}

type CertificationPublication struct {
	CertificationKey
	CertificationMaterial
	RootKeyVersion uint64
	TxID           string
	BlockNumber    int64
	PublishedAt    int64
}

type CertificationRepository interface {
	PublishCertification(context.Context, CertificationPublication) error
	PublishedCertification(context.Context, CertificationKey) (CertificationMaterial, error)
	ReceiveCertification(context.Context, CertificationKey, CertificationMaterial, int64) error
	SyncedCertification(context.Context, string, string, string, string) (string, error)
}

type Certifications struct {
	Repository CertificationRepository
	DIDs       protocol.DIDResolver
}

// Publish retains the exact certification for a recipient after verifying the
// original commit and the current certification anchor.
func (s Certifications) Publish(ctx context.Context, snap *protocol.SnapshotView, recipient, domain, jws string, operation *ledger.OperationReceipt) error {
	if recipient == "" || !operation.Confirmed() {
		return registry.NewError(protocol.ErrCodeMaterialInvalid, "certification requires a recipient and original VALID commit")
	}
	cert, err := s.verify(snap, domain, jws)
	if err != nil {
		return err
	}
	return s.Repository.PublishCertification(ctx, CertificationPublication{
		CertificationKey:      CertificationKey{cert.DeploymentID, domain, cert.ID, recipient},
		CertificationMaterial: CertificationMaterial{jws, cert.Digest},
		RootKeyVersion:        cert.RootKeyVersion, TxID: operation.TxID, BlockNumber: int64(operation.Commit.Number),
		PublishedAt: snap.Now.Unix(),
	})
}

// Receive verifies the current anchored certification before accepting a
// delivery addressed to the authenticated recipient.
func (s Certifications) Receive(ctx context.Context, snap *protocol.SnapshotView, recipient, domain, jws string) error {
	if recipient == "" {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "certification recipient is required")
	}
	cert, err := s.verify(snap, domain, jws)
	if err != nil {
		return err
	}
	key := CertificationKey{cert.DeploymentID, domain, cert.ID, recipient}
	return s.Repository.ReceiveCertification(ctx, key, CertificationMaterial{jws, cert.Digest}, snap.Now.Unix())
}

func (s Certifications) verify(snap *protocol.SnapshotView, domain, raw string) (registry.Certification, error) {
	if s.Repository == nil || s.DIDs == nil || snap == nil {
		return registry.Certification{}, registry.NewError(protocol.ErrCodeStateUnavailable, "certification state unavailable")
	}
	now := snap.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	dom, active := snap.Domains[domain]
	anchor, found := snap.Certifications[dom.Certification]
	if !active || dom.Status != registry.Active || dom.DeploymentID != snap.DeploymentID ||
		!found || anchor.DeploymentID != snap.DeploymentID || anchor.Status != registry.Active || !anchor.Interval.Current(now, 0) {
		return registry.Certification{}, registry.NewError(protocol.ErrCodeDomainCertificationInvalid, "certification is missing or inactive")
	}
	root := snap.Root
	_, publicKey, err := s.DIDs.ResolvePreseededKey(root.DID, root.KeyID, root.KeyVersion, protocol.KeyPurposeAssertionMethod, root.PublicKey)
	if err != nil {
		return registry.Certification{}, err
	}
	credential, digest, err := protocol.ParseAndVerifyDomainAuthorityCredential(raw, publicKey, root.KeyID)
	if err != nil {
		return registry.Certification{}, err
	}
	if credential.DeploymentID != snap.DeploymentID {
		return registry.Certification{}, registry.NewError(protocol.ErrCodeBindingMismatch, "certification deployment mismatch")
	}
	err = credential.VerifyAgainstChain(digest, protocol.DomainAnchorState{
		RootDID: root.DID, RootKeyVersion: root.KeyVersion,
		DomainID: dom.ID, DomainDID: dom.DID, DomainIssuers: dom.Issuers,
		CertificationID: anchor.ID, CertificationNBF: anchor.NBF, CertificationEXP: anchor.EXP,
		CertificationDig: anchor.Digest, CertificationScope: anchor.Scopes,
	})
	return anchor, err
}
