package registry

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"slices"
	"strings"

	"grad/platform/internal/registrymodel"
	"grad/protocol"
	preg "grad/protocol/registry"
)

// GrantDeliveryPackage bundles C/PA -> U (or grantor -> grantee) root or delegated grant
// delivery materials verified prior to writing grant_outbox and wallet_receipts.
type GrantDeliveryPackage struct {
	DeploymentID           string                        `json:"deploymentId"`
	Recipient              string                        `json:"recipient"`
	GrantID                string                        `json:"grantId"`
	GrantJWS               string                        `json:"grantJws"`
	TaskSpec               protocol.TaskSpec             `json:"taskSpec"`
	ServicePresentation    string                        `json:"servicePresentation"`
	DomainCertificationJWS string                        `json:"domainCertificationJws"`
	AncestorGrants         []string                      `json:"ancestorGrants,omitempty"`
	AncestorCredentials    []protocol.AncestorCredential `json:"ancestorCredentials,omitempty"`
	TrustPaths             []protocol.TrustPathEntry     `json:"trustPaths,omitempty"`
}

// Digest computes SHA-256(JCS(GrantDeliveryPackage)) as 64-char lowercase hex.
func (p GrantDeliveryPackage) Digest() ([]byte, string, error) {
	canon, err := protocol.MarshalJCS(p)
	if err != nil {
		return nil, "", err
	}
	return canon, preg.Digest(canon), nil
}

// BuildAccessTrustPaths constructs a deduplicated, UTF-16 ascending trustPaths slice
// ordered by credential issuer DID using domain certification JWS documents mapped by domainID.
func BuildAccessTrustPaths(certJWSByDomain map[string]string, snap *protocol.SnapshotView, issuerDIDs ...string) ([]protocol.TrustPathEntry, error) {
	if snap == nil {
		return nil, preg.NewError(preg.ErrCodeStateUnavailable, "snapshot view required to build trustPaths")
	}
	seen := make(map[string]struct{}, len(issuerDIDs))
	unique := make([]string, 0, len(issuerDIDs))
	for _, iss := range issuerDIDs {
		if iss == "" {
			continue
		}
		if _, ok := seen[iss]; ok {
			continue
		}
		seen[iss] = struct{}{}
		unique = append(unique, iss)
	}
	slices.SortFunc(unique, protocol.CompareUTF16)

	out := make([]protocol.TrustPathEntry, 0, len(unique))
	for _, iss := range unique {
		idRec, ok := snap.Identities[iss]
		if !ok {
			return nil, preg.NewError(preg.ErrCodeIssuerScopeInvalid, fmt.Sprintf("issuer identity %q not found in snapshot", iss))
		}
		certJWS := certJWSByDomain[idRec.Domain]
		if certJWS == "" {
			return nil, preg.NewError(preg.ErrCodeMaterialNotSynced, fmt.Sprintf("missing domain certification JWS for domain %q", idRec.Domain))
		}
		out = append(out, protocol.TrustPathEntry{
			Issuer:              iss,
			DomainCertification: certJWS,
		})
	}
	return out, nil
}

// DeliveryStore persists verified material and preserves grant bindings on duplicate writes.
type DeliveryStore interface {
	PublishedGrant(context.Context, registrymodel.GrantKey) (registrymodel.GrantMaterial, error)
	ReceivedGrant(context.Context, registrymodel.GrantKey) (registrymodel.GrantMaterial, error)
	PublishCertification(context.Context, registrymodel.CertificationPublication) error
	PublishedCertification(context.Context, registrymodel.CertificationKey) (registrymodel.CertificationMaterial, error)
	ReceiveCertification(context.Context, registrymodel.CertificationKey, registrymodel.CertificationMaterial, int64) error
	HasCertification(context.Context, string, string) (bool, error)
	SyncedCertification(context.Context, string, string, string, string) (string, error)
	PublishGrant(context.Context, registrymodel.GrantPublication) error
	ReceiveGrant(context.Context, registrymodel.GrantKey, registrymodel.GrantMaterial, int64) error
}

// DeliveryService implements controlled outbox/receipt synchronization for domain certifications
// and grant delivery packages against synchronized ledger snapshots.
type DeliveryService struct {
	store        DeliveryStore
	deploymentID string
}

func NewDeliveryService(store DeliveryStore, deploymentID string) *DeliveryService {
	return &DeliveryService{store: store, deploymentID: deploymentID}
}

// PublishedGrant loads an immutable package from the issuer's outbox.
func (ds *DeliveryService) PublishedGrant(ctx context.Context, recipient, grantID string) (GrantDeliveryPackage, string, error) {
	if ds == nil || ds.store == nil || ds.deploymentID == "" {
		return GrantDeliveryPackage{}, "", preg.NewError(preg.ErrCodeStateUnavailable, "bound delivery store required")
	}
	key := registrymodel.GrantKey{DeploymentID: ds.deploymentID, Recipient: recipient, ID: grantID}
	material, err := ds.store.PublishedGrant(ctx, key)
	if err != nil {
		return GrantDeliveryPackage{}, "", err
	}
	return decodeStoredGrant(key, material)
}

// ReceivedGrant loads material that has already passed recipient-side verification.
func (ds *DeliveryService) ReceivedGrant(ctx context.Context, recipient, grantID string) (GrantDeliveryPackage, string, error) {
	if ds == nil || ds.store == nil || ds.deploymentID == "" {
		return GrantDeliveryPackage{}, "", preg.NewError(preg.ErrCodeStateUnavailable, "bound delivery store required")
	}
	key := registrymodel.GrantKey{DeploymentID: ds.deploymentID, Recipient: recipient, ID: grantID}
	material, err := ds.store.ReceivedGrant(ctx, key)
	if err != nil {
		return GrantDeliveryPackage{}, "", err
	}
	return decodeStoredGrant(key, material)
}

func decodeStoredGrant(key registrymodel.GrantKey, material registrymodel.GrantMaterial) (GrantDeliveryPackage, string, error) {
	var pkg GrantDeliveryPackage
	if err := protocol.DecodeStrictJSON(material.JSON, &pkg); err != nil {
		return GrantDeliveryPackage{}, "", err
	}
	_, digest, err := pkg.Digest()
	if err != nil {
		return GrantDeliveryPackage{}, "", err
	}
	if digest != material.Digest || pkg.DeploymentID != key.DeploymentID || pkg.Recipient != key.Recipient || pkg.GrantID != key.ID {
		return GrantDeliveryPackage{}, "", preg.NewError(preg.ErrCodeDeliveryConflict, "stored grant package binding differs")
	}
	return pkg, digest, nil
}

// PublishDomainCertification verifies T's DomainAuthorityCredential JWS against the fixed-height snapshot
// and confirms original transaction VALID status before persisting raw JWS bytes into certification_outbox.
func (ds *DeliveryService) PublishDomainCertification(
	ctx context.Context,
	snap *protocol.SnapshotView,
	recipient string,
	domainID string,
	certJWS string,
	rootPub *ecdsa.PublicKey,
	txID string,
	blockNo int64,
	origValid bool,
	now int64,
) error {
	if ds == nil || ds.store == nil {
		return preg.NewError(preg.ErrCodeStateUnavailable, "delivery store not configured")
	}
	if snap == nil {
		return preg.NewError(preg.ErrCodeStateUnavailable, "snapshot view required")
	}
	if !origValid {
		return preg.NewError(preg.ErrCodeMaterialInvalid, "original certification transaction is not VALID")
	}
	if recipient == "" || certJWS == "" {
		return preg.NewError(preg.ErrCodeInvalidSchema, "recipient and certJws are required")
	}
	cert, err := verifyDomainCertAgainstSnap(snap, domainID, certJWS, rootPub, now)
	if err != nil {
		return err
	}
	return ds.store.PublishCertification(ctx, registrymodel.CertificationPublication{
		CertificationKey:      registrymodel.CertificationKey{DeploymentID: snap.DeploymentID, DomainID: domainID, ID: cert.ID, Recipient: recipient},
		CertificationMaterial: registrymodel.CertificationMaterial{JWS: certJWS, Digest: cert.Digest},
		RootKeyVersion:        cert.RootKeyVersion,
		TxID:                  txID,
		BlockNumber:           blockNo,
		PublishedAt:           now,
	})
}

// SyncCertificationReceipt pulls the raw domain certification JWS from certification_outbox,
// verifies it against the current snapshot anchor, and writes certification_receipts.
// Missing outbox material returns MATERIAL_NOT_SYNCED without writing certification_receipts.
func (ds *DeliveryService) SyncCertificationReceipt(
	ctx context.Context,
	snap *protocol.SnapshotView,
	recipient string,
	domainID string,
	rootPub *ecdsa.PublicKey,
	now int64,
) (string, error) {
	if ds == nil || ds.store == nil {
		return "", preg.NewError(preg.ErrCodeStateUnavailable, "delivery store not configured")
	}
	if snap == nil {
		return "", preg.NewError(preg.ErrCodeStateUnavailable, "snapshot view required")
	}
	dom, ok := snap.Domains[domainID]
	if !ok || dom.DeploymentID != snap.DeploymentID || dom.Status != preg.Active || dom.Certification == "" {
		return "", preg.NewError(preg.ErrCodeDomainCertificationInvalid, fmt.Sprintf("domain %q inactive or missing certification", domainID))
	}
	certAnchor, ok := snap.Certifications[dom.Certification]
	if !ok || certAnchor.DeploymentID != snap.DeploymentID || certAnchor.Status != preg.Active ||
		now < certAnchor.NBF || now >= certAnchor.EXP {
		return "", preg.NewError(preg.ErrCodeDomainCertificationInvalid, fmt.Sprintf("certification %q inactive or expired", dom.Certification))
	}

	key := registrymodel.CertificationKey{DeploymentID: snap.DeploymentID, DomainID: domainID, ID: certAnchor.ID, Recipient: recipient}
	outbox, err := ds.store.PublishedCertification(ctx, key)
	if err != nil {
		return "", err
	}
	if outbox.Digest != certAnchor.Digest {
		return "", preg.NewError(preg.ErrCodeDomainCertificationInvalid, "outbox certification digest mismatches ledger anchor")
	}
	if _, err := verifyDomainCertAgainstSnap(snap, domainID, outbox.JWS, rootPub, now); err != nil {
		return "", err
	}
	if err := ds.store.ReceiveCertification(ctx, key, outbox, now); err != nil {
		return "", err
	}
	return outbox.JWS, nil
}

// HasSyncedCertification reports whether a synced domain certification JWS exists in
// certification_receipts or certification_outbox for domainID under this service's deployment.
// Its signature directly satisfies gateway.CertificationChecker.
func (ds *DeliveryService) HasSyncedCertification(ctx context.Context, domainID string) (bool, error) {
	if ds == nil || ds.store == nil {
		return false, preg.NewError(preg.ErrCodeStateUnavailable, "delivery store not configured")
	}
	if domainID == "" {
		return false, nil
	}
	return ds.store.HasCertification(ctx, ds.deploymentID, domainID)
}

// SyncedCertificationJWS verifies that a valid domain certification JWS exists in
// certification_receipts (or certification_outbox) matching the exact anchor digest.
func (ds *DeliveryService) SyncedCertificationJWS(ctx context.Context, deploymentID, domainID, certID, certDigest string) (string, error) {
	if ds == nil || ds.store == nil {
		return "", preg.NewError(preg.ErrCodeStateUnavailable, "delivery store not configured")
	}
	return ds.store.SyncedCertification(ctx, deploymentID, domainID, certID, certDigest)
}

// PublishGrantOutbox verifies grant delivery materials against snap, confirms synced grantor
// domain certification, and stores the package in grant_outbox with (deploymentId, recipient, grantId)
// deduplication and DELIVERY_CONFLICT detection.
func (ds *DeliveryService) PublishGrantOutbox(
	ctx context.Context,
	snap *protocol.SnapshotView,
	pkg GrantDeliveryPackage,
	rootPub *ecdsa.PublicKey,
	grantorCredIssuerPub *ecdsa.PublicKey,
	grantorPub *ecdsa.PublicKey,
	txID string,
	blockNo int64,
	origValid bool,
	now int64,
) (string, error) {
	if ds == nil || ds.store == nil {
		return "", preg.NewError(preg.ErrCodeStateUnavailable, "delivery store not configured")
	}
	if !origValid {
		return "", preg.NewError(preg.ErrCodeMaterialInvalid, "original grant transaction is not VALID")
	}
	if err := ds.verifyGrantDeliveryPackage(ctx, snap, pkg, rootPub, grantorCredIssuerPub, grantorPub, deliveryProofs{}, now); err != nil {
		return "", err
	}
	return ds.publishVerifiedGrant(ctx, pkg, txID, blockNo, now)
}

func (ds *DeliveryService) publishVerifiedGrant(ctx context.Context, pkg GrantDeliveryPackage, txID string, blockNo, now int64) (string, error) {
	canon, pkgDigest, err := pkg.Digest()
	if err != nil {
		return "", err
	}

	err = ds.store.PublishGrant(ctx, registrymodel.GrantPublication{
		GrantKey:      registrymodel.GrantKey{DeploymentID: pkg.DeploymentID, Recipient: pkg.Recipient, ID: pkg.GrantID},
		GrantMaterial: registrymodel.GrantMaterial{JSON: canon, Digest: pkgDigest},
		TxID:          txID,
		BlockNumber:   blockNo,
		PublishedAt:   now,
	})
	if err != nil {
		return "", err
	}
	return pkgDigest, nil
}

// DeliverGrantReceipt delivers the verified grant package from grant_outbox (or explicit overridePkg)
// into wallet_receipts with deduplication, idempotent confirmation, DELIVERY_CONFLICT detection,
// and MATERIAL_NOT_SYNCED guard (no wallet_receipts write when domain certification is missing).
func (ds *DeliveryService) DeliverGrantReceipt(
	ctx context.Context,
	snap *protocol.SnapshotView,
	deploymentID string,
	recipient string,
	grantID string,
	overridePkg *GrantDeliveryPackage,
	rootPub *ecdsa.PublicKey,
	grantorCredIssuerPub *ecdsa.PublicKey,
	grantorPub *ecdsa.PublicKey,
	now int64,
) (*GrantDeliveryPackage, string, error) {
	if ds == nil || ds.store == nil {
		return nil, "", preg.NewError(preg.ErrCodeStateUnavailable, "delivery store not configured")
	}
	key := registrymodel.GrantKey{DeploymentID: deploymentID, Recipient: recipient, ID: grantID}
	var pkg GrantDeliveryPackage
	if overridePkg != nil {
		pkg = *overridePkg
	} else {
		material, err := ds.store.PublishedGrant(ctx, key)
		if err != nil {
			return nil, "", err
		}
		pkg, _, err = decodeStoredGrant(key, material)
		if err != nil {
			return nil, "", err
		}
	}
	if pkg.DeploymentID != deploymentID || pkg.Recipient != recipient || pkg.GrantID != grantID {
		return nil, "", preg.NewError(preg.ErrCodeBindingMismatch, "delivery package key mismatches target receipt key")
	}
	if err := ds.verifyGrantDeliveryPackage(ctx, snap, pkg, rootPub, grantorCredIssuerPub, grantorPub, deliveryProofs{}, now); err != nil {
		return nil, "", err
	}
	canon, pkgDigest, err := pkg.Digest()
	if err != nil {
		return nil, "", err
	}

	err = ds.receiveVerifiedGrant(ctx, key, registrymodel.GrantMaterial{JSON: canon, Digest: pkgDigest}, now)
	if err != nil {
		return nil, "", err
	}
	return &pkg, pkgDigest, nil
}

func (ds *DeliveryService) receiveVerifiedGrant(ctx context.Context, key registrymodel.GrantKey, material registrymodel.GrantMaterial, now int64) error {
	return ds.store.ReceiveGrant(ctx, key, material, now)
}

type deliveryProofs struct {
	grant      *protocol.ParsedGrant
	credential *protocol.VerifiedIdentityCredential
}

func (ds *DeliveryService) verifyGrantDeliveryPackage(
	ctx context.Context,
	snap *protocol.SnapshotView,
	pkg GrantDeliveryPackage,
	rootPub *ecdsa.PublicKey,
	grantorCredIssuerPub *ecdsa.PublicKey,
	grantorPub *ecdsa.PublicKey,
	proofs deliveryProofs,
	now int64,
) error {
	if snap == nil || pkg.DeploymentID != snap.DeploymentID {
		return preg.NewError(preg.ErrCodeBindingMismatch, "snapshot deployment mismatch")
	}
	grant, ok := snap.Grants[pkg.GrantID]
	if !ok || grant.DeploymentID != snap.DeploymentID || grant.Status != preg.Active ||
		now < grant.NBF || now >= grant.EXP {
		return preg.NewError(preg.ErrCodeMaterialInvalid, fmt.Sprintf("grant %q missing, inactive, or expired", pkg.GrantID))
	}
	if (grant.Mode != preg.RP && grant.Mode != preg.BM) || grant.Grantee != pkg.Recipient {
		return preg.NewError(preg.ErrCodeMaterialInvalid, "grant is not an active RP/BM grant for recipient")
	}
	task, ok := snap.Tasks[grant.Task]
	if !ok || task.DeploymentID != snap.DeploymentID || task.Status != preg.Active ||
		now < task.NBF || now >= task.EXP {
		return preg.NewError(preg.ErrCodeTaskInactive, fmt.Sprintf("task %q missing, inactive, or expired", grant.Task))
	}
	taskDig, err := pkg.TaskSpec.Digest()
	if err != nil || taskDig != task.Digest {
		return preg.NewError(preg.ErrCodeBindingMismatch, "taskSpec digest mismatches ledger task anchor")
	}

	// Verify grantor identity, mode-specific root/parent constraints, and grantor domain certification sync.
	grantorID, ok := snap.Identities[grant.Issuer]
	if !ok || grantorID.Status != preg.Active || grantorID.KeyVersion != grant.IssuerKeyVersion {
		return preg.NewError(preg.ErrCodeMaterialInvalid, "grantor identity missing or inactive")
	}
	if pkg.DomainCertificationJWS == "" {
		return preg.NewError(preg.ErrCodeMaterialNotSynced, fmt.Sprintf("missing %s domain certification JWS in package", grantorID.Domain))
	}
	if grant.Parent == "" {
		switch grant.Mode {
		case preg.RP:
			if grantorID.Domain != "C" || grantorID.Kind != preg.EntityService {
				return preg.NewError(preg.ErrCodeRootAuthorityInvalid, "RP root grantor must be a SERVICE in domain C")
			}
		case preg.BM:
			dom, ok := snap.Domains[task.Domain]
			if !ok || dom.Status != preg.Active || dom.PurchasingAuthority != grant.Issuer ||
				grantorID.Domain != task.Domain || grantorID.Kind != preg.EntityService {
				return preg.NewError(preg.ErrCodePurchasingAuthorityInvalid, "BM root grantor is not active purchasingAuthority for task domain")
			}
		}
	} else {
		parentGrant, ok := snap.Grants[grant.Parent]
		if !ok || parentGrant.DeploymentID != snap.DeploymentID || parentGrant.Status != preg.Active ||
			now < parentGrant.NBF || now >= parentGrant.EXP || parentGrant.Grantee != grant.Issuer {
			return preg.NewError(preg.ErrCodeAncestorInactive, fmt.Sprintf("parent grant %q missing, inactive, or grantee mismatch", grant.Parent))
		}
		for i, ancRaw := range pkg.AncestorGrants {
			prelim, err := protocol.ParseCompactJWS(ancRaw, protocol.TypeGrantJWS)
			if err != nil {
				return err
			}
			var ancClaims protocol.GrantClaims
			if err := protocol.DecodeStrictJSON(prelim.PayloadBytes, &ancClaims); err != nil {
				return err
			}
			ancOnChain, ok := snap.Grants[ancClaims.ID]
			if !ok || ancOnChain.Status != preg.Active || now < ancOnChain.NBF || now >= ancOnChain.EXP {
				return preg.NewError(preg.ErrCodeAncestorInactive, fmt.Sprintf("ancestor grant[%d] %q missing or inactive", i, ancClaims.ID))
			}
		}
	}

	certAnchor, err := verifyDomainCertAgainstSnap(snap, grantorID.Domain, pkg.DomainCertificationJWS, rootPub, now)
	if err != nil {
		return err
	}
	if _, err := ds.SyncedCertificationJWS(ctx, snap.DeploymentID, grantorID.Domain, certAnchor.ID, certAnchor.Digest); err != nil {
		return err
	}

	// Verify grantor's Grant JWS.
	pg := proofs.grant
	if pg == nil {
		pg, err = protocol.ParseAndVerifyGrant(pkg.GrantJWS, grantorPub, grantorID.KeyID)
		if err != nil {
			return err
		}
	}
	if pg.Digest != grant.Digest || pg.Claims.ID != grant.ID || pg.Claims.TaskID != grant.Task ||
		pg.Claims.Issuer != grant.Issuer || pg.Claims.Grantee != grant.Grantee {
		return preg.NewError(preg.ErrCodeBindingMismatch, "grant JWS claims or digest mismatch ledger anchor")
	}

	// Verify grantor's minimal SD-JWT presentation.
	vc := proofs.credential
	if vc == nil {
		vc, err = protocol.VerifySDJWTCredential(pkg.ServicePresentation, grantorCredIssuerPub, "", grantorID.PublicKey, false)
		if err != nil {
			return err
		}
	}
	credAnchor, ok := snap.Credentials[vc.Claims.ID]
	if !ok || credAnchor.Status != preg.Active || credAnchor.Digest != vc.AnchorDigest ||
		now < credAnchor.NBF || now >= credAnchor.EXP || credAnchor.Subject != grant.Issuer {
		return preg.NewError(preg.ErrCodeCredentialStatusInvalid, "grantor credential anchor invalid or inactive")
	}
	if vc.Claims.ID != grant.IssuerCredential {
		if vc.Role != "supplier-service" && vc.Role != "RESOURCE_AUTHORITY" && vc.Role != "PURCHASING_AUTHORITY" {
			return preg.NewError(preg.ErrCodeIssuerScopeInvalid, "grantor presentation credential mismatches grant.issuerCredentialId")
		}
	} else if vc.Role != "supplier-service" && vc.Role != "purchasing-authority" &&
		vc.Role != "procurement-authority" && vc.Role != "procurement-owner" &&
		vc.Role != "procurement-agent" && vc.Role != "broker-agent" &&
		vc.Role != "RESOURCE_AUTHORITY" && vc.Role != "PURCHASING_AUTHORITY" && vc.Role != grantorID.Kind {
		return preg.NewError(preg.ErrCodeIssuerScopeInvalid, fmt.Sprintf("unexpected grantor credential role %q", vc.Role))
	}
	parts := strings.Split(pkg.ServicePresentation, "~")
	if len(parts) < 2 || parts[1] == "" || !slices.Contains(vc.Claims.CredentialSubject.SD, protocol.DisclosureDigest(parts[1])) {
		return preg.NewError(preg.ErrCodeInvalidDisclosure, "invalid grantor disclosure")
	}
	return nil
}

func verifyDomainCertAgainstSnap(snap *protocol.SnapshotView, domainID, certJWS string, rootPub *ecdsa.PublicKey, now int64) (preg.Certification, error) {
	dom, ok := snap.Domains[domainID]
	if !ok || dom.DeploymentID != snap.DeploymentID || dom.Status != preg.Active || dom.Certification == "" {
		return preg.Certification{}, preg.NewError(preg.ErrCodeDomainCertificationInvalid, fmt.Sprintf("domain %q missing or inactive", domainID))
	}
	certAnchor, ok := snap.Certifications[dom.Certification]
	if !ok || certAnchor.DeploymentID != snap.DeploymentID || certAnchor.Status != preg.Active ||
		now < certAnchor.NBF || now >= certAnchor.EXP {
		return preg.Certification{}, preg.NewError(preg.ErrCodeDomainCertificationInvalid, fmt.Sprintf("certification %q missing, inactive, or expired", dom.Certification))
	}
	parsedCert, dig, err := protocol.ParseAndVerifyDomainAuthorityCredential(certJWS, rootPub, snap.Root.KeyID)
	if err != nil {
		return preg.Certification{}, err
	}
	if err := parsedCert.VerifyAgainstChain(dig, protocol.DomainAnchorState{
		RootDID:            snap.Root.DID,
		RootKeyVersion:     snap.Root.KeyVersion,
		DomainID:           dom.ID,
		DomainDID:          dom.DID,
		DomainIssuers:      dom.Issuers,
		CertificationID:    certAnchor.ID,
		CertificationNBF:   certAnchor.NBF,
		CertificationEXP:   certAnchor.EXP,
		CertificationDig:   certAnchor.Digest,
		CertificationScope: certAnchor.Scopes,
	}); err != nil {
		return preg.Certification{}, err
	}
	// Verify every certified issuer identity in this domain is registered and active on-chain.
	for _, sc := range certAnchor.Scopes {
		issID, ok := snap.Identities[sc.ID]
		if !ok || issID.Status != preg.Active || issID.Kind != preg.EntityIssuer || issID.Domain != domainID || issID.KeyVersion != sc.AppKeyVersion {
			return preg.Certification{}, preg.NewError(preg.ErrCodeIssuerScopeInvalid, fmt.Sprintf("certified issuer %q missing or inactive on ledger", sc.ID))
		}
	}
	return certAnchor, nil
}
