package protocol

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"slices"
)

// Attributes retains JSON numeric precision across decoding and request-hash verification.
type Attributes map[string]any

func (a *Attributes) UnmarshalJSON(raw []byte) error {
	canonical, err := CanonicalJSON(raw)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(canonical))
	decoder.UseNumber()
	return decoder.Decode((*map[string]any)(a))
}

type AccessRequest struct {
	TaskID         string     `json:"taskId"`
	Audience       string     `json:"aud"`
	Resource       string     `json:"resource"`
	Action         string     `json:"action"`
	Attributes     Attributes `json:"attributes,omitempty"`
	IdempotencyKey string     `json:"idempotencyKey,omitempty"`
}

func (r AccessRequest) Valid() bool {
	return ValidRecordID(r.TaskID) && r.Audience != "" && r.Resource != "" && r.Action != "" && len(r.Action) <= MaxRecordIDBytes
}

type ChallengeRequest struct {
	Actor       string `json:"actor"`
	TaskID      string `json:"taskId"`
	Audience    string `json:"aud"`
	RequestHash string `json:"requestHash"`
}

type Challenge struct {
	ID    string `json:"challengeId"`
	Nonce string `json:"nonce"`
	ChallengeRequest
	Window
}

type AccessEvidence struct {
	Request          AccessRequest     `json:"request"`
	Task             Task              `json:"task"`
	ChallengeID      string            `json:"challengeId"`
	LeafID           string            `json:"leafGrantId"`
	LeafPresentation string            `json:"leafPresentation"`
	Ancestors        map[string]string `json:"ancestorCredentials"`
	Grants           []string          `json:"grants"`
	Certifications   map[string]string `json:"domainCertifications"`
}

// BindingFor covers the original request and the exact ordered signed delegation path.
func (e AccessEvidence) BindingFor(challenge Challenge) (BindingClaims, error) {
	requestHash, err := Digest(e.Request)
	if err != nil {
		return BindingClaims{}, err
	}
	chainHash, err := Digest(e.Grants)
	if err != nil {
		return BindingClaims{}, err
	}
	if challenge.TaskID != e.Request.TaskID || challenge.Audience != e.Request.Audience || challenge.RequestHash != requestHash ||
		e.ChallengeID != challenge.ID {
		return BindingClaims{}, Reject(Unauthorized, "")
	}
	return BindingClaims{Nonce: challenge.Nonce, Audience: challenge.Audience, ChallengeID: challenge.ID,
		RequestHash: requestHash, ChainHash: chainHash}, nil
}

func SignGrant(key *ecdsa.PrivateKey, kid string, grant GrantClaims) (string, error) {
	if err := grant.Validate(); err != nil {
		return "", err
	}
	return Sign(key, kid, TypeGrant, grant)
}

// EvidenceVerifier resolves public documents against the ledger snapshot and uses
// the pre-provisioned T document for the common trust root.
type EvidenceVerifier struct {
	DIDs         DIDResolver
	RootDocument []byte
	Cache        *SignatureCache
	Documents    *DIDCache
}

type VerifiedAccess struct {
	Binding    BindingClaims
	Disclosed  map[string]any
	Actor      Identity
	Grant      Grant
	ValidUntil int64
}

func (v EvidenceVerifier) Verify(ctx context.Context, evidence AccessEvidence, challenge Challenge, snapshot VerifiedChainSnapshot, now int64) (VerifiedAccess, error) {
	if !evidence.Request.Valid() || len(snapshot.Grants) == 0 || len(snapshot.Grants) != len(evidence.Grants) ||
		snapshot.Task.ID != evidence.Request.TaskID {
		return VerifiedAccess{}, Reject(PathInvalid, evidence.LeafID)
	}
	leaf := snapshot.Grants[len(snapshot.Grants)-1]
	if leaf.ID != evidence.LeafID || leaf.Subject != challenge.Actor {
		return VerifiedAccess{}, Reject(Unauthorized, challenge.Actor)
	}
	if now >= snapshot.ValidUntil || now < snapshot.ValidFrom {
		return VerifiedAccess{}, Reject(GrantExpired, leaf.ID)
	}
	taskDigest, err := evidence.Task.Digest()
	if err != nil || taskDigest != leaf.TaskDigest {
		return VerifiedAccess{}, Reject(PathInvalid, evidence.Task.ID)
	}
	if !slices.Contains(leaf.Rights.Actions, evidence.Request.Action) ||
		!slices.Contains(leaf.Rights.Resources, evidence.Request.Resource) ||
		!slices.Contains(leaf.Rights.Audiences, evidence.Request.Audience) {
		return VerifiedAccess{}, Reject(PolicyDenied, leaf.ID)
	}
	binding, err := evidence.BindingFor(challenge)
	if err != nil || !challenge.Window.Current(now) {
		return VerifiedAccess{}, Reject(Unauthorized, evidence.ChallengeID)
	}
	rootKey, err := VerifyDIDDocument(v.RootDocument, snapshot.Root.ApplicationKey, AssertionMethod)
	if err != nil {
		return VerifiedAccess{}, err
	}
	for domain, certification := range snapshot.Certifications {
		token := evidence.Certifications[certification.ID]
		if DigestBytes([]byte(token)) != certification.Digest {
			return VerifiedAccess{}, Reject(DomainInactive, domain)
		}
		signed, err := VerifyCertification(token, snapshot.Root.ApplicationKey, rootKey, v.Cache)
		if err != nil {
			return VerifiedAccess{}, err
		}
		if !sameDigest(signed, certification.CertificationClaims) {
			return VerifiedAccess{}, Reject(DomainInactive, domain)
		}
	}

	keys := make(map[string]*ecdsa.PublicKey)
	assertionKey := func(did string) (*ecdsa.PublicKey, error) {
		if public := keys[did]; public != nil {
			return public, nil
		}
		identity, ok := snapshot.Identities[did]
		if !ok {
			return nil, Reject(PathInvalid, did)
		}
		public, err := v.Documents.resolve(ctx, v.DIDs, identity.ApplicationKey, AssertionMethod)
		if err == nil {
			keys[did] = public
		}
		return public, err
	}
	for i, grant := range snapshot.Grants {
		token := evidence.Grants[i]
		if DigestBytes([]byte(token)) != grant.Digest {
			return VerifiedAccess{}, Reject(PathInvalid, grant.ID)
		}
		pub, err := assertionKey(grant.Issuer)
		if err != nil {
			return VerifiedAccess{}, err
		}
		var signed GrantClaims
		if err := VerifySignature(token, TypeGrant, snapshot.Identities[grant.Issuer].ApplicationKey, pub, v.Cache, &signed); err != nil {
			return VerifiedAccess{}, err
		}
		if !sameDigest(signed, grant.GrantClaims) {
			return VerifiedAccess{}, Reject(PathInvalid, grant.ID)
		}
	}
	var disclosed map[string]any
	for id, anchor := range snapshot.Credentials {
		presentation := evidence.Ancestors[id]
		if id == leaf.SubjectCredential {
			presentation = evidence.LeafPresentation
		}
		if DigestBytes([]byte(IssuerJWT(presentation))) != anchor.Digest {
			return VerifiedAccess{}, Reject(Unauthorized, id)
		}
		subject := snapshot.Identities[anchor.Subject]
		issuer := snapshot.Identities[anchor.Issuer]
		scope, ok := snapshot.Certifications[subject.Domain].Scope(anchor.Issuer, issuer.KeyVersion)
		if !ok {
			return VerifiedAccess{}, Reject(IssuerScopeInvalid, id)
		}
		issuerKey, err := assertionKey(anchor.Issuer)
		if err != nil {
			return VerifiedAccess{}, err
		}
		credential, err := VerifyIdentity(presentation, issuer.ApplicationKey, issuerKey, scope, v.Cache)
		if err != nil {
			return VerifiedAccess{}, err
		}
		claims := credential.Claims
		if claims.ID != id || claims.Subject != anchor.Subject || claims.Issuer != anchor.Issuer ||
			claims.SubjectVersion != anchor.SubjectVersion || claims.IssuerVersion != anchor.IssuerVersion ||
			claims.Window != anchor.Window || credential.Disclosed["domain"] != subject.Domain ||
			credential.Disclosed["role"] != subject.Role {
			return VerifiedAccess{}, Reject(Unauthorized, id)
		}
		confirmed, err := claims.Confirmation.JWK.PublicKey()
		if err != nil {
			return VerifiedAccess{}, err
		}
		public, err := EncodePublicKey(confirmed)
		if err != nil || public != subject.PublicKey {
			return VerifiedAccess{}, Reject(Unauthorized, id)
		}
		if id == leaf.SubjectCredential {
			disclosed = make(map[string]any, len(credential.Disclosed))
			for name, value := range credential.Disclosed {
				disclosed[name] = value
			}
			holder, err := v.Documents.resolve(ctx, v.DIDs, subject.ApplicationKey, Authentication)
			if err != nil {
				return VerifiedAccess{}, err
			}
			if err := credential.VerifyBinding(subject.ApplicationKey, holder, binding, challenge.Window, now); err != nil {
				return VerifiedAccess{}, err
			}
		}
	}
	if _, ok := snapshot.Credentials[leaf.SubjectCredential]; !ok {
		return VerifiedAccess{}, Reject(PathInvalid, leaf.ID)
	}
	return VerifiedAccess{Binding: binding, Actor: snapshot.Identities[leaf.Subject], Grant: leaf, ValidUntil: snapshot.ValidUntil, Disclosed: disclosed}, nil
}

func sameDigest(left, right any) bool {
	l, lErr := Digest(left)
	r, rErr := Digest(right)
	return lErr == nil && rErr == nil && l == r
}
