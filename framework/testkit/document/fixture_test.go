//go:build db || fabriclive

package document_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/testkit/document"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	rootDID      = "did:web:trust.example.test"
	principalDID = "did:web:clients.example.test:principal"
	agentDID     = "did:web:clients.example.test:reader"
	serviceDID   = "did:web:archive.example.test:service"
	clientDomain = "document-clients"
	serverDomain = "document-service"
	audience     = "https://archive.example.test"
)

type signingIdentity struct {
	record registry.Identity
	key    *ecdsa.PrivateKey
	cred   *protocol.SignedSDJWTCredential
}

type domainFixture struct {
	registrarRole, adminRole, issuerRole string
	domain, issuer                       signingIdentity
	record                               registry.Domain
	cert                                 registry.Certification
	signedCertification                  string
}

type documentFixture struct {
	now                  time.Time
	bootstrap            registry.Bootstrap
	state                *protocol.SnapshotView
	docs                 map[string]json.RawMessage
	dids                 protocol.DIDResolver
	domains              []domainFixture
	principal, agent     signingIdentity
	service              signingIdentity
	spec                 protocol.TaskSpec
	task                 registry.Task
	rootGrant, leafGrant registry.Grant
	rootProof, leafProof protocol.DelegationEvidence
}

func syntheticRoles(role string) registry.Management {
	org, _, _ := strings.Cut(role, ":")
	return registry.Management{
		MSPID: strings.ToUpper(org) + "Msp", CertificateSHA256: registry.Digest([]byte(role)),
	}
}

func offlineBootstrap(t *testing.T) (registry.Bootstrap, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := protocol.GenerateP256Key()
	require.NoError(t, err)
	root := makeSigningIdentity(t, "", "", rootDID, "", syntheticRoles("t:User1"), key, protocol.KeyPurposeAssertionMethod)
	return registry.Bootstrap{
		DeploymentFields: registry.DeploymentFields{
			ChannelID: registry.DefaultChannel, RegistryName: registry.Registry,
			InstanceID: registry.Digest([]byte(t.Name() + "-instance")), GenesisHash: registry.Digest([]byte(t.Name() + "-genesis")),
		},
		Root: registry.RootRecord{
			DID: rootDID, Management: root.record.Management, DocumentDigest: root.record.DocumentDigest,
			KeyID: root.record.KeyID, KeyVersion: root.record.KeyVersion, PublicKey: root.record.PublicKey,
		},
		Initializer: syntheticRoles("a:User1"),
		TaskCreators: []registry.TaskAuthority{
			{Domain: clientDomain, Subject: principalDID, Management: syntheticRoles("a:User5")},
		},
		AuthModeRules: registry.StandardAuthModeRules("delegation"),
		ResourceID:    registry.Digest([]byte("resource:" + serviceDID)),
		ResourceOwner: serviceDID, ResourceManagement: syntheticRoles("c:User5"),
	}, key
}

func makeSigningIdentity(t *testing.T, deployID, domain, did, kind string, management registry.Management, key *ecdsa.PrivateKey, purposes ...string) signingIdentity {
	t.Helper()
	if key == nil {
		var err error
		key, err = protocol.GenerateP256Key()
		require.NoError(t, err)
	}
	pub, err := protocol.FormatAppPublicKey(&key.PublicKey)
	require.NoError(t, err)
	doc := makeDocument(t, did, key, purposes...)
	return signingIdentity{key: key, record: registry.Identity{
		Bound: registry.Bound{DeploymentID: deployID}, ID: did, Domain: domain, Kind: kind,
		Management: management, DocumentDigest: registry.Digest(doc), KeyID: did + "#key-1",
		KeyVersion: 1, PublicKey: pub, AccountCommitment: registry.Digest([]byte(deployID + ":" + did)),
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}}
}

func makeDocument(t *testing.T, did string, key *ecdsa.PrivateKey, purposes ...string) json.RawMessage {
	t.Helper()
	doc, err := protocol.NewDIDDocument(did, did+"#key-1", &key.PublicKey, purposes...)
	require.NoError(t, err)
	raw, err := protocol.MarshalJCS(doc)
	require.NoError(t, err)
	return raw
}

func buildFixture(t *testing.T, boot registry.Bootstrap, rootKey *ecdsa.PrivateKey, who func(string) registry.Management) *documentFixture {
	t.Helper()
	require.True(t, boot.Valid())
	deployID := boot.DeploymentID()
	now := time.Now().UTC().Truncate(time.Second)
	iv := registry.Interval{NBF: now.Add(-time.Minute).Unix(), EXP: now.Add(time.Hour).Unix()}
	bound := registry.Bound{DeploymentID: deployID}
	active := registry.Version{Status: registry.Active, Revision: 1}
	validFrom, validUntil := time.Unix(iv.NBF, 0).UTC().Format(time.RFC3339), time.Unix(iv.EXP, 0).UTC().Format(time.RFC3339)
	f := &documentFixture{
		now: now, bootstrap: boot, docs: make(map[string]json.RawMessage),
		state: &protocol.SnapshotView{
			Now: now, DeploymentID: deployID, Root: boot.Root, ResourceOwner: boot.ResourceOwner,
			AuthModeRules: make(map[string]registry.AuthModeRule), Domains: make(map[string]registry.Domain),
			Certifications: make(map[string]registry.Certification), Identities: make(map[string]registry.Identity),
			Credentials: make(map[string]registry.Credential), Tasks: make(map[string]registry.Task),
			Grants: make(map[string]registry.Grant),
		},
	}
	for _, rule := range boot.AuthModeRules {
		f.state.AuthModeRules[rule.ModeID] = rule
	}
	f.docs[boot.Root.DID] = makeDocument(t, boot.Root.DID, rootKey, protocol.KeyPurposeAssertionMethod)
	subject := func(did, domain, kind, role string) signingIdentity {
		id := makeSigningIdentity(t, deployID, domain, did, kind, who(role), nil, protocol.KeyPurposeAssertionMethod, protocol.KeyPurposeAuthentication)
		f.state.Identities[did] = id.record
		f.docs[did] = makeDocument(t, did, id.key, protocol.KeyPurposeAssertionMethod, protocol.KeyPurposeAuthentication)
		return id
	}
	makeDomain := func(id, domainDID, org string) domainFixture {
		d := domainFixture{adminRole: org + ":User2", registrarRole: org + ":User3", issuerRole: org + ":User4"}
		d.domain = subject(domainDID, id, registry.EntityDomain, d.adminRole)
		d.issuer = subject(domainDID+":issuer", id, registry.EntityIssuer, d.issuerRole)
		issuer := d.issuer.record.ID
		scopes := []registry.IssuerScope{{
			ID: issuer, AppKeyVersion: 1, CredentialTypes: []string{protocol.CredentialTypeEnterpriseIdentity},
			ClaimNames: []string{"domain", "role"},
		}}
		certID := "urn:grad:cert:" + registry.Digest([]byte(deployID+id))
		jws, digest, err := protocol.SignDomainAuthorityCredential(rootKey, boot.Root.KeyID, &protocol.DomainAuthorityCredential{
			Type: []string{protocol.CredentialTypeVC, protocol.CredentialTypeDomainAuthority},
			ID:   certID, DeploymentID: deployID, Issuer: boot.Root.DID, Iss: boot.Root.DID, Sub: domainDID,
			IssuerKeyVersion: 1, ValidFrom: validFrom, ValidUntil: validUntil, NBF: iv.NBF, EXP: iv.EXP,
			CredentialStatus:  protocol.CredentialStatus{ID: certID, Type: protocol.StatusTypeDomainCertification},
			CredentialSubject: protocol.DomainAuthoritySubject{ID: domainDID, DomainID: id, IdentityIssuers: scopes},
		})
		require.NoError(t, err)
		d.signedCertification = jws
		d.record = registry.Domain{
			Bound: bound, ID: id, DID: domainDID, Admin: d.domain.record.Management, Registrar: who(d.registrarRole),
			Issuers: []string{issuer}, Certification: certID, Version: registry.Version{Status: registry.Active, Revision: 2},
		}
		d.cert = registry.Certification{Bound: bound, ID: certID, Domain: id, RootKeyVersion: 1,
			Digest: digest, Scopes: scopes, Interval: iv, Version: active}
		f.state.Domains[id], f.state.Certifications[certID] = d.record, d.cert
		return d
	}
	clients := makeDomain(clientDomain, "did:web:clients.example.test", "a")
	server := makeDomain(serverDomain, "did:web:archive.example.test", "c")
	f.domains = []domainFixture{clients, server}
	credential := func(who signingIdentity, domain domainFixture, role string) signingIdentity {
		issuer := domain.issuer.record
		id := "urn:grad:credential:" + registry.Digest([]byte(deployID+who.record.ID))
		jwk, err := protocol.JWKFromPublicKey(&who.key.PublicKey)
		require.NoError(t, err)
		who.cred, err = protocol.IssueEnterpriseIdentityCredential(domain.issuer.key, issuer.KeyID, protocol.EnterpriseIdentityCredential{
			Type: []string{protocol.CredentialTypeVC, protocol.CredentialTypeEnterpriseIdentity},
			ID:   id, DeploymentID: deployID, Issuer: issuer.ID, Iss: issuer.ID, Sub: who.record.ID,
			IssuerKeyVersion: 1, AppKeyVersion: 1, ValidFrom: validFrom, ValidUntil: validUntil, NBF: iv.NBF, EXP: iv.EXP,
			CredentialStatus:  protocol.CredentialStatus{ID: id, Type: protocol.StatusTypeCredential},
			Cnf:               protocol.ConfirmationKey{JWK: jwk},
			CredentialSubject: protocol.SDJWTCredentialSubject{ID: who.record.ID},
		}, who.record.Domain, role, nil)
		require.NoError(t, err)
		f.state.Credentials[id] = registry.Credential{Bound: bound, ID: id, Issuer: issuer.ID,
			Subject: who.record.ID, IssuerKeyVersion: 1, SubjectKeyVersion: 1, Type: protocol.CredentialTypeEnterpriseIdentity,
			ClaimNames: []string{"domain", "role"}, Digest: who.cred.AnchorDigest, Interval: iv, Version: active}
		return who
	}
	f.principal = credential(subject(principalDID, clientDomain, registry.EntityUser, "a:User5"), clients, "operator")
	f.agent = credential(subject(agentDID, clientDomain, registry.EntityAgent, "a:User6"), clients, "reader")
	f.service = credential(subject(serviceDID, serverDomain, registry.EntityService, "c:User5"), server, "archive")

	f.spec = protocol.TaskSpec{Resources: []string{document.Resource}, Actions: []string{document.Action},
		Description: "Read documents needed to answer one question.",
		Constraints: documentConstraints(`["fieldnotes","guide","policy"]`, `4`)}
	specDigest, err := f.spec.Digest()
	require.NoError(t, err)
	f.task = registry.Task{Bound: bound, ID: registry.Digest([]byte(deployID + "-document-task")),
		Creator: principalDID, CreatorCredential: f.principal.cred.Claims.ID, CreatorKeyVersion: 1,
		Domain: clientDomain, Mode: registry.ModeResourcePreauth, Resource: boot.ResourceID,
		Digest: specDigest, Interval: iv, Version: active}
	f.state.Tasks[f.task.ID] = f.task

	rootClaims := f.claims("document-root", f.service, f.principal, documentConstraints(`["guide","policy"]`, `3`), 1)
	signedRoot, rootDigest, err := protocol.SignGrant(f.service.key, f.service.record.KeyID, &rootClaims)
	require.NoError(t, err)
	f.rootGrant = anchor(rootClaims, rootDigest)
	f.state.Grants[f.rootGrant.ID] = f.rootGrant

	leafClaims := f.claims("document-leaf", f.principal, f.agent, documentConstraints(`["guide"]`, `2`), 0)
	leafClaims.ParentID, leafClaims.ParentDigest, leafClaims.RootID = &f.rootGrant.ID, &f.rootGrant.Digest, f.rootGrant.ID
	signedLeaf, leafDigest, err := protocol.SignGrant(f.principal.key, f.principal.record.KeyID, &leafClaims)
	require.NoError(t, err)
	f.leafGrant = anchor(leafClaims, leafDigest)
	f.state.Grants[f.leafGrant.ID] = f.leafGrant

	trust := []protocol.TrustPathEntry{
		{Issuer: server.issuer.record.ID, DomainCertification: server.signedCertification},
		{Issuer: clients.issuer.record.ID, DomainCertification: clients.signedCertification},
	}
	slices.SortFunc(trust, func(a, b protocol.TrustPathEntry) int { return strings.Compare(a.Issuer, b.Issuer) })
	serviceCredential := protocol.AncestorCredential{CredentialID: f.service.cred.Claims.ID, Presentation: f.service.cred.PresentationPrefix}
	principalCredential := protocol.AncestorCredential{CredentialID: f.principal.cred.Claims.ID, Presentation: f.principal.cred.PresentationPrefix}
	f.rootProof = protocol.DelegationEvidence{
		TaskID: f.task.ID, TaskSpec: f.spec, Holder: principalDID, HolderPresentation: f.principal.cred.PresentationPrefix,
		Grants: []string{signedRoot}, AncestorCredentials: []protocol.AncestorCredential{serviceCredential}, TrustPaths: trust,
	}
	f.leafProof = protocol.DelegationEvidence{
		TaskID: f.task.ID, TaskSpec: f.spec, Holder: agentDID, HolderPresentation: f.agent.cred.PresentationPrefix,
		Grants: []string{signedRoot, signedLeaf}, AncestorCredentials: []protocol.AncestorCredential{serviceCredential, principalCredential},
		TrustPaths: trust,
	}
	slices.SortFunc(f.leafProof.AncestorCredentials, func(a, b protocol.AncestorCredential) int {
		return strings.Compare(a.CredentialID, b.CredentialID)
	})
	f.dids, err = protocol.NewArchivedDIDResolver(f.docs, protocol.RootPreseed{
		DID: boot.Root.DID, KeyID: boot.Root.KeyID, KeyVersion: boot.Root.KeyVersion, PublicKeyHex: boot.Root.PublicKey,
		DIDDocumentDigest: boot.Root.DocumentDigest, RawDocument: f.docs[boot.Root.DID],
	})
	require.NoError(t, err)
	_, err = (*protocol.OperatorRegistry)(nil).VerifyDelegation(t.Context(), f.leafProof, f.state, f.dids)
	require.NoError(t, err)
	return f
}

func documentConstraints(documents, rows string) protocol.Constraints {
	return protocol.Constraints{
		"documentId": {Operator: protocol.OperatorIn, Value: json.RawMessage(documents)},
		"rowCount":   {Operator: protocol.OperatorMax, Value: json.RawMessage(rows)},
	}
}

func (f *documentFixture) claims(label string, issuer, grantee signingIdentity, constraints protocol.Constraints, depth uint8) protocol.GrantClaims {
	id := registry.Digest([]byte(f.state.DeploymentID + ":" + label))
	return protocol.GrantClaims{
		ID: id, DeploymentID: f.state.DeploymentID, RootID: id, TaskID: f.task.ID, TaskSpecDigest: f.task.Digest,
		AuthorizationMode: f.task.Mode, PrincipalDomain: f.task.Domain, ResourceID: f.task.Resource,
		Issuer: issuer.record.ID, Grantee: grantee.record.ID, IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredentialID: issuer.cred.Claims.ID, GranteeCredentialID: grantee.cred.Claims.ID,
		Resources: []string{document.Resource}, Actions: []string{document.Action}, Audiences: []string{audience},
		Constraints: constraints, NBF: f.task.NBF, EXP: f.task.EXP, RemainingDepth: depth,
	}
}

func anchor(claims protocol.GrantClaims, digest string) registry.Grant {
	g := registry.Grant{
		Bound: registry.Bound{DeploymentID: claims.DeploymentID}, ID: claims.ID, Root: claims.RootID, Task: claims.TaskID,
		Mode: claims.AuthorizationMode, Domain: claims.PrincipalDomain, Resource: claims.ResourceID,
		Issuer: claims.Issuer, Grantee: claims.Grantee, IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredential: claims.IssuerCredentialID, GranteeCredential: claims.GranteeCredentialID,
		Depth: claims.RemainingDepth, Digest: digest, Interval: registry.Interval{NBF: claims.NBF, EXP: claims.EXP},
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}
	if claims.ParentID != nil {
		g.Parent, g.ParentDigest = *claims.ParentID, *claims.ParentDigest
	}
	return g
}
