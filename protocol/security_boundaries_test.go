package protocol

import (
	"crypto/ecdsa"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/protocol/registry"
)

func TestIdentityAuthorityBoundaries(t *testing.T) {
	t.Run("S01", func(t *testing.T) {
		f := newDynamicProtocolFixture(t, false)
		pkg, challenge := f.signPackage(t, "issuer-registry", f.sdB1Dept.PresentationPrefix)
		_, err := VerifyAccessEvidencePackage(t.Context(), &pkg, f.snap, f.dids, challenge)
		require.NoError(t, err)
		domain := f.snap.Domains["B"]
		domain.Issuers = []string{"did:web:b.local:other-issuer"}
		f.snap.Domains["B"] = domain
		_, err = VerifyAccessEvidencePackage(t.Context(), &pkg, f.snap, f.dids, challenge)
		require.Equal(t, ErrCodeIssuerScopeInvalid, registry.CodeOf(err))
	})

	t.Run("S02", func(t *testing.T) {
		// This paired check verifies the visible-claim scope against the
		// current T certification, including the allowed selective presentation.
		assertDepartmentScopeShrink(t)
		f := newDynamicProtocolFixture(t, false)
		credential := f.sdB1Dept.Claims
		credential.Issuer, credential.Iss = "did:web:a.local:ia", "did:web:a.local:ia"
		signed, err := IssueEnterpriseIdentityCredential(f.privIA, credential.Issuer+"#key-1", credential, "B", "AGENT", nil)
		require.NoError(t, err)
		pkg, challenge := f.signPackage(t, "foreign-domain-claim", signed.PresentationPrefix)
		record := f.snap.Credentials[credential.ID]
		record.Digest, record.Issuer = signed.AnchorDigest, credential.Issuer
		pkg.TrustPaths = append(pkg.TrustPaths[:1:1], pkg.TrustPaths[2:]...)
		f.snap.Credentials[credential.ID] = record
		_, err = VerifyAccessEvidencePackage(t.Context(), &pkg, f.snap, f.dids, challenge)
		require.Equal(t, ErrCodeIssuerScopeInvalid, registry.CodeOf(err))
	})

	t.Run("S03", func(t *testing.T) {
		f := newDynamicProtocolFixture(t, false)
		pkg, challenge := f.signPackage(t, "direct-cert", f.sdB1Dept.PresentationPrefix)
		_, err := VerifyAccessEvidencePackage(t.Context(), &pkg, f.snap, f.dids, challenge)
		require.NoError(t, err)
		// A certification for A does not establish the issuer path for B.
		pkg.TrustPaths = slices.Clone(pkg.TrustPaths)
		original, err := ParseCompactJWS(pkg.TrustPaths[1].DomainCertification, TypeDomainAuthorityJWS)
		require.NoError(t, err)
		for _, issuer := range []struct {
			did string
			key *ecdsa.PrivateKey
		}{
			{"did:web:a.local:ia", f.privIA}, {"did:web:b.local:ib", f.privIB},
		} {
			var cert DomainAuthorityCredential
			require.NoError(t, DecodeStrictJSON(original.PayloadBytes, &cert))
			cert.Issuer, cert.Iss = issuer.did, issuer.did
			indirect, _, err := SignDomainAuthorityCredential(issuer.key, issuer.did+"#key-1", &cert)
			require.NoError(t, err)
			pkg.TrustPaths[1].DomainCertification = indirect
			_, err = VerifyAccessEvidencePackage(t.Context(), &pkg, f.snap, f.dids, challenge)
			require.Equal(t, ErrCodeDIDDocumentMismatch, registry.CodeOf(err))
		}
	})

	t.Run("S04", func(t *testing.T) {
		f := newDynamicProtocolFixture(t, false)
		pkg, challenge := f.signPackage(t, "cert-current", f.sdB1Dept.PresentationPrefix)
		verify := func(pkg AccessEvidencePackage, snapshot SnapshotView) error {
			_, err := VerifyAccessEvidencePackage(t.Context(), &pkg, &snapshot, f.dids, challenge)
			return err
		}
		require.NoError(t, verify(pkg, *f.snap))
		missing := pkg
		missing.TrustPaths = slices.Clone(pkg.TrustPaths)
		missing.TrustPaths[1].DomainCertification = ""
		require.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(verify(missing, *f.snap)))

		root := *f.snap
		root.Root.PublicKey = f.pubIA
		require.Error(t, verify(pkg, root))

		domain := f.snap.Domains["B"]
		cert := f.snap.Certifications[domain.Certification]
		withCert := *f.snap
		withCert.Certifications = maps.Clone(f.snap.Certifications)
		revoked := cert
		revoked.Status = registry.Revoked
		withCert.Certifications[cert.ID] = revoked
		require.Equal(t, ErrCodeDomainCertificationInvalid, registry.CodeOf(verify(pkg, withCert)))
		expired := cert
		expired.EXP = f.now.Unix()
		withCert.ExactIntervalBounds = true
		withCert.Certifications[cert.ID] = expired
		require.Equal(t, ErrCodeDomainCertificationInvalid, registry.CodeOf(verify(pkg, withCert)))

		superseded := *f.snap
		superseded.Domains = maps.Clone(f.snap.Domains)
		domain.Certification = "urn:grad:cert:B-replacement"
		superseded.Domains["B"] = domain
		require.Equal(t, ErrCodeDomainCertificationInvalid, registry.CodeOf(verify(pkg, superseded)))
	})
}

func TestRequestBindingAndValidityBoundaries(t *testing.T) {
	f := newDynamicProtocolFixture(t, false)
	f.pkg.Request.Payload = json.RawMessage(`{"documentId":"spec","maxRows":1,"itemId":"P1","valueMinor":80000}`)
	pkg, challenge := f.signPackage(t, "request-binding", f.sdB1Dept.PresentationPrefix)
	verify := func(pkg AccessEvidencePackage, snapshot SnapshotView, challenge ChallengeContext) error {
		_, err := VerifyAccessEvidencePackage(t.Context(), &pkg, &snapshot, f.dids, challenge)
		return err
	}
	require.NoError(t, verify(pkg, *f.snap, challenge))

	t.Run("S08", func(t *testing.T) {
		for _, test := range []struct {
			change func(*AccessRequest)
			code   string
		}{
			{func(r *AccessRequest) { r.Audience = "https://other.local" }, ErrCodeBindingMismatch},
			{func(r *AccessRequest) { r.DeploymentID = registry.Digest([]byte("other deployment")) }, ErrCodeBindingMismatch},
			{func(r *AccessRequest) { r.TaskID = registry.Digest([]byte("other task")) }, ErrCodeGrantChainInvalid},
			{func(r *AccessRequest) { r.Resource = testArchiveResource }, ErrCodeBindingMismatch},
			{func(r *AccessRequest) {
				r.Payload = json.RawMessage(`{"documentId":"spec","maxRows":1,"itemId":"P2","valueMinor":80000}`)
			}, ErrCodeBindingMismatch},
			{func(r *AccessRequest) {
				r.Payload = json.RawMessage(`{"documentId":"spec","maxRows":1,"itemId":"P1","valueMinor":80001}`)
			}, ErrCodeBindingMismatch},
		} {
			changed := pkg
			test.change(&changed.Request)
			require.Equal(t, test.code, registry.CodeOf(verify(changed, *f.snap, challenge)))
		}
	})

	t.Run("S10", func(t *testing.T) {
		window := challenge
		window.IssuedAt = f.now.Unix() + int64(registry.ClockError/time.Second) + 1
		require.Equal(t, ErrCodeChallengeMismatch, registry.CodeOf(verify(pkg, *f.snap, window)))
		expired := *f.snap
		expired.Now = time.Unix(challenge.ExpiresAt, 0)
		require.Equal(t, ErrCodeChallengeExpired, registry.CodeOf(verify(pkg, expired, challenge)))
	})

	t.Run("S16", func(t *testing.T) {
		differentActor := pkg
		differentActor.Request.Actor = "did:web:a.local:u"
		require.Equal(t, ErrCodeHolderMismatch, registry.CodeOf(verify(differentActor, *f.snap, challenge)))
	})

	t.Run("S19", func(t *testing.T) {
		leaf := f.snap.Grants[f.grantID]
		for _, sample := range []struct {
			now  int64
			code string
		}{
			{leaf.NBF - 1, ErrCodeGrantChainInvalid}, {leaf.NBF, ""},
			{leaf.EXP - 1, ""}, {leaf.EXP, ErrCodeGrantChainInvalid}, {leaf.EXP + 1, ErrCodeGrantChainInvalid},
		} {
			at := *f
			at.now = time.Unix(sample.now, 0)
			view := *f.snap
			view.Now, view.ExactIntervalBounds = at.now, true
			presentation, window := at.signPackage(t, "grant-validity", at.sdB1Dept.PresentationPrefix)
			require.Equal(t, sample.code, registry.CodeOf(verify(presentation, view, window)))
		}
	})
}

func TestDelegationAndAccessRequireRemainingDepth(t *testing.T) {
	f := newDynamicProtocolFixture(t, false)
	slices.SortFunc(f.pkg.AncestorCredentials, func(a, b AncestorCredential) int {
		return CompareUTF16(a.CredentialID, b.CredentialID)
	})
	delegation := func() DelegationEvidence {
		return DelegationEvidence{
			TaskID: f.pkg.Request.TaskID, TaskSpec: f.pkg.TaskSpec, Holder: f.pkg.Request.Actor,
			HolderPresentation: f.sdB1Dept.PresentationPrefix, AncestorCredentials: f.pkg.AncestorCredentials,
			Grants: f.pkg.Grants, TrustPaths: f.pkg.TrustPaths,
		}
	}
	var operators *OperatorRegistry
	_, err := operators.VerifyDelegation(t.Context(), delegation(), f.snap, f.dids)
	require.NoError(t, err)
	pkg, challenge := f.signPackage(t, "depth-control", f.sdB1Dept.PresentationPrefix)
	_, err = VerifyAccessEvidencePackage(t.Context(), &pkg, f.snap, f.dids, challenge)
	require.NoError(t, err)

	root, err := ParseAndVerifyGrant(f.pkg.Grants[0], &f.privC.PublicKey, "")
	require.NoError(t, err)
	child, err := ParseAndVerifyGrant(f.pkg.Grants[1], &f.privU.PublicKey, "")
	require.NoError(t, err)
	root.Claims.RemainingDepth = 0
	rootRaw, rootDigest, err := SignGrant(f.privC, root.KeyID, &root.Claims)
	require.NoError(t, err)
	child.Claims.ParentDigest = &rootDigest
	childRaw, childDigest, err := SignGrant(f.privU, child.KeyID, &child.Claims)
	require.NoError(t, err)

	rootRecord := f.snap.Grants[root.Claims.ID]
	rootRecord.Depth, rootRecord.Digest = 0, rootDigest
	f.snap.Grants[rootRecord.ID] = rootRecord
	childRecord := f.snap.Grants[child.Claims.ID]
	childRecord.ParentDigest, childRecord.Digest = rootDigest, childDigest
	f.snap.Grants[childRecord.ID] = childRecord
	f.pkg.Grants = []string{rootRaw, childRaw}

	_, err = operators.VerifyDelegation(t.Context(), delegation(), f.snap, f.dids)
	require.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(err))
	pkg, challenge = f.signPackage(t, "depth-exhausted", f.sdB1Dept.PresentationPrefix)
	_, err = VerifyAccessEvidencePackage(t.Context(), &pkg, f.snap, f.dids, challenge)
	require.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(err))
}

func TestDelegationRejectsRootPermissionsOutsideTaskSpec(t *testing.T) {
	for _, expand := range []struct {
		name  string
		apply func(*GrantClaims)
	}{
		{"resources", func(grant *GrantClaims) {
			grant.Resources = append(slices.Clone(grant.Resources), "urn:grad:resource:unlisted:archive")
			slices.Sort(grant.Resources)
		}},
		{"actions", func(grant *GrantClaims) {
			grant.Actions = append(slices.Clone(grant.Actions), "doc.unlisted")
			slices.Sort(grant.Actions)
		}},
	} {
		t.Run(expand.name, func(t *testing.T) {
			f := newDynamicProtocolFixture(t, false)
			root, err := ParseAndVerifyGrant(f.pkg.Grants[0], &f.privC.PublicKey, "")
			require.NoError(t, err)
			child, err := ParseAndVerifyGrant(f.pkg.Grants[1], &f.privU.PublicKey, "")
			require.NoError(t, err)
			expand.apply(&root.Claims)
			rootRaw, rootDigest, err := SignGrant(f.privC, root.KeyID, &root.Claims)
			require.NoError(t, err)
			child.Claims.ParentDigest = &rootDigest
			childRaw, childDigest, err := SignGrant(f.privU, child.KeyID, &child.Claims)
			require.NoError(t, err)
			rootRecord := f.snap.Grants[root.Claims.ID]
			rootRecord.Digest = rootDigest
			f.snap.Grants[rootRecord.ID] = rootRecord
			childRecord := f.snap.Grants[child.Claims.ID]
			childRecord.ParentDigest, childRecord.Digest = rootDigest, childDigest
			f.snap.Grants[childRecord.ID] = childRecord
			slices.SortFunc(f.pkg.AncestorCredentials, func(a, b AncestorCredential) int {
				return CompareUTF16(a.CredentialID, b.CredentialID)
			})
			bundle := DelegationEvidence{
				TaskID: f.pkg.Request.TaskID, TaskSpec: f.pkg.TaskSpec, Holder: f.pkg.Request.Actor,
				HolderPresentation: f.sdB1Dept.PresentationPrefix, AncestorCredentials: f.pkg.AncestorCredentials,
				Grants: []string{rootRaw, childRaw}, TrustPaths: f.pkg.TrustPaths,
			}
			var operators *OperatorRegistry
			_, err = operators.VerifyDelegation(t.Context(), bundle, f.snap, f.dids)
			require.ErrorContains(t, err, "root grant resources or actions exceed the task spec")
		})
	}
}
