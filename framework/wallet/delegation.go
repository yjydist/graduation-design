package wallet

import (
	"context"
	"slices"
	"strings"

	"grad/protocol"
	"grad/protocol/registry"
)

// Recipient is a trusted credential binding resolved by the host. Its
// presentation is sent only on the verified delegation channel.
type Recipient struct {
	DID          string
	KeyVersion   uint64
	CredentialID string
	Presentation string
	TrustPaths   []protocol.TrustPathEntry
}

type DelegateInput struct {
	// IdempotencyKey optionally confines delegation to a single host-approved
	// operation. Otherwise identical child parameters share a stable key.
	IdempotencyKey string `json:"-"`
	RecipientDID   string
	Resources      []string
	Actions        []string
	Audiences      []string
	Constraints    protocol.Constraints
	NotBefore      int64
	ExpiresAt      int64
	RemainingDepth uint8
}

// Delegate signs a child of the scope's grant and submits it through an
// explicitly installed delegation port. No signing material is returned.
func (s *ExecutionScope) Delegate(ctx context.Context, request DelegateInput) (GrantView, error) {
	return s.delegate(ctx, request, nil)
}

// Replace casts one immutable child submission as an atomic replacement of a
// prior child. The registry writer verifies the old anchor and mutation scope.
func (s *ExecutionScope) Replace(ctx context.Context, old registry.Mutation, request DelegateInput) (GrantView, error) {
	if old.ID == "" || old.ExpectedRevision == 0 || !protocol.IsHexDigest(old.ExpectedDigest, false) || old.DeploymentID != s.wallet.cfg.DeploymentID {
		return GrantView{}, binding("invalid prior child anchor for replacement")
	}
	return s.delegate(ctx, request, &old)
}

func (s *ExecutionScope) delegate(ctx context.Context, request DelegateInput, replace *registry.Mutation) (GrantView, error) {
	w := s.wallet
	if w.cfg.SubmitGrant == nil || w.cfg.ResolveRecipient == nil {
		return GrantView{}, registry.NewError(protocol.ErrCodeStateUnavailable, "delegation is not configured")
	}
	grant, signer, err := s.currentGrant(ctx)
	if err != nil {
		return GrantView{}, err
	}
	parent := grant.chain[len(grant.chain)-1]
	if replace != nil && replace.ID == parent.Claims.ID {
		return GrantView{}, binding("cannot replace the grant that authorizes the delegation")
	}
	recipient, err := w.cfg.ResolveRecipient(ctx, request.RecipientDID)
	if err != nil {
		return GrantView{}, safeError(err, "resolve delegated recipient")
	}
	if recipient.DID != request.RecipientDID || recipient.DID == signer.DID || recipient.KeyVersion == 0 ||
		recipient.CredentialID == "" || !strings.HasSuffix(recipient.Presentation, "~") {
		return GrantView{}, binding("invalid trusted recipient binding")
	}
	operation := "delegate"
	switch {
	case replace != nil:
		operation = "replace:" + replace.ID
	case request.IdempotencyKey != "":
		operation = request.IdempotencyKey
	default:
		digest, err := protocol.DigestValueJCS(request)
		if err != nil {
			return GrantView{}, safeError(err, "identify the delegated child")
		}
		operation += ":" + digest
	}
	operationKey := s.IdempotencyKey(operation)
	child := parent.Claims
	child.ID = protocol.DigestBytes([]byte(operationKey))
	child.ParentID, child.ParentDigest = &parent.Claims.ID, &parent.Digest
	child.Issuer, child.IssuerKeyVersion, child.IssuerCredentialID = signer.DID, signer.KeyVersion, signer.CredentialID
	child.Grantee, child.GranteeKeyVersion, child.GranteeCredentialID = recipient.DID, recipient.KeyVersion, recipient.CredentialID
	child.Resources, child.Actions, child.Audiences = request.Resources, request.Actions, request.Audiences
	child.Constraints = request.Constraints
	child.NBF, child.EXP, child.RemainingDepth = request.NotBefore, request.ExpiresAt, request.RemainingDepth
	candidate := &protocol.ParsedGrant{Claims: child}
	if err := w.cfg.Operators.VerifyGrantChain(append(slices.Clone(grant.chain), candidate)); err != nil {
		return GrantView{}, safeError(err, "child exceeds the bound authorization")
	}
	signed, _, err := w.cfg.Operators.SignStableGrant(signer.PrivateKey, signer.KeyID, &child)
	if err != nil {
		return GrantView{}, safeError(err, "sign the scoped child")
	}
	bundle := cloneBundle(grant.evidence)
	bundle.Holder, bundle.HolderPresentation = recipient.DID, recipient.Presentation
	bundle.AncestorCredentials = append(bundle.AncestorCredentials, protocol.AncestorCredential{CredentialID: signer.CredentialID, Presentation: signer.Presentation})
	slices.SortFunc(bundle.AncestorCredentials, func(a, b protocol.AncestorCredential) int {
		return protocol.CompareUTF16(a.CredentialID, b.CredentialID)
	})
	bundle.Grants = append(bundle.Grants, signed)
	bundle.TrustPaths = append(bundle.TrustPaths, recipient.TrustPaths...)
	slices.SortFunc(bundle.TrustPaths, func(a, b protocol.TrustPathEntry) int { return protocol.CompareUTF16(a.Issuer, b.Issuer) })
	for at := 1; at < len(bundle.TrustPaths); at++ {
		prior, current := bundle.TrustPaths[at-1], bundle.TrustPaths[at]
		if prior.Issuer == current.Issuer && prior.DomainCertification != current.DomainCertification {
			return GrantView{}, binding("conflicting certification material for delegated recipient")
		}
	}
	bundle.TrustPaths = slices.CompactFunc(bundle.TrustPaths, func(a, b protocol.TrustPathEntry) bool { return a.Issuer == b.Issuer })
	if err := s.verifyBinding(ctx, true); err != nil {
		return GrantView{}, err
	}
	if err := w.cfg.SubmitGrant(ctx, "grant/"+child.ID, bundle, replace); err != nil {
		return GrantView{}, safeError(err, "submit the scoped child")
	}
	return grantMetadata(child), nil
}
