//go:build db

// Package testkit supplies synthetic procurement materials for integration tests.
package testkit

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/transport/didweb"
	"grad/framework/wallet"
	"grad/procurement/seed"
	"grad/protocol"
	"grad/protocol/registry"
)

// SupplierAudience is the synthetic resource endpoint used by the signed fixtures.
const SupplierAudience = "https://supplier.example.test"

// Materials holds the fixture enrollments, credentials and pinned resolver.
type Materials struct {
	Deployment *fabric.Deployment
	Fixtures   *seed.Fixtures
	DIDs       protocol.DIDResolver
	instance   *fabric.Instance
}

// NewMaterials uses the normal procurement fixture generator
// with temporary enrollments. Only PostgreSQL is needed to run these cases.
func NewMaterials(t *testing.T) (*Materials, *protocol.SnapshotView) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "network.env"), nil, 0o600))
	roles := map[string]fabric.RoleSpec{}
	for org, names := range map[string][]string{
		"a": {"domainA", "registrarA", "IA", "U", "PA", "A1", "alt"},
		"b": {"domainB", "registrarB", "IB", "U-in-B", "B1", "B2", seed.PurchasingAuthorityBRole},
		"c": {"domainC", "registrarC", "IC", "C"},
	} {
		for i, role := range names {
			roles[role] = fabric.RoleSpec{Org: org, User: "User" + strconv.Itoa(i+1)}
		}
	}
	inst, err := fabric.OpenInstance(dir, fabric.WithRoles(roles))
	require.NoError(t, err)
	ca, err := didweb.NewCertificateAuthority("procurement-test-enrollment", time.Now())
	require.NoError(t, err)
	for _, role := range roles {
		user := role.User + "@" + role.Org + ".local"
		leaf, err := ca.IssueHostCert(strings.ToLower(role.User)+"."+role.Org+".example.test", time.Now())
		require.NoError(t, err)
		require.NoError(t, provision.WritePublicFile(filepath.Join(inst.OrgDir(role.Org), "users", user, "msp", "signcerts", user+"-cert.pem"), leaf.CertPEM))
	}
	const did = "did:web:t.local"
	material, err := provision.EnsureBootstrapMaterials(inst, did)
	require.NoError(t, err)
	deployment := &fabric.Deployment{
		DeploymentID: registry.Digest([]byte(t.Name())),
		Bootstrap: registry.Bootstrap{
			Root: registry.RootRecord{DID: did, KeyID: did + "#key-1", KeyVersion: 1,
				PublicKey: material.RootPubHex, DocumentDigest: material.RootDIDDigest},
			ResourceID: registry.Digest([]byte("supplier-resource")), ResourceOwner: seed.SubjectC,
		},
	}
	fixtures, err := seed.PrepareFixtures(inst, deployment)
	require.NoError(t, err)
	dids, err := provision.LoadDIDArchive(inst, deployment.Bootstrap.Root)
	require.NoError(t, err)
	snapshot := &protocol.SnapshotView{
		DeploymentID: deployment.DeploymentID, Root: deployment.Bootstrap.Root, ResourceOwner: seed.SubjectC,
		AuthModeRules: map[string]registry.AuthModeRule{}, Domains: map[string]registry.Domain{},
		Identities: map[string]registry.Identity{}, Certifications: map[string]registry.Certification{},
		Credentials: map[string]registry.Credential{}, Tasks: map[string]registry.Task{}, Grants: map[string]registry.Grant{},
	}
	for _, rule := range registry.StandardAuthModeRules("delegation") {
		snapshot.AuthModeRules[rule.ModeID] = rule
	}
	active := registry.Version{Status: registry.Active, Revision: 1}
	addIdentity := func(identity registry.Identity) {
		identity.Version = active
		snapshot.Identities[identity.ID] = identity
	}
	for id, bootstrap := range fixtures.Domains {
		cert := fixtures.Certifications[id].Certification
		cert.Version = active
		snapshot.Certifications[cert.ID] = cert
		record := bootstrap.Domain
		record.Certification, record.Version = cert.ID, registry.Version{Status: registry.Active, Revision: 2}
		if id == "A" {
			record.Authorities = map[string]string{"delegation": fixtures.Identities["PA"].ID}
		}
		snapshot.Domains[id] = record
		addIdentity(bootstrap.Identity)
		for _, issuer := range bootstrap.Issuers {
			addIdentity(issuer)
		}
	}
	for _, identity := range fixtures.Identities {
		addIdentity(identity)
	}
	for _, credential := range fixtures.Credentials {
		credential.Version = active
		snapshot.Credentials[credential.ID] = credential
	}
	return &Materials{Fixtures: fixtures, DIDs: dids, instance: inst, Deployment: deployment}, snapshot
}

// Proof produces a signed fixture path and gives the last holder to its test wallet.
func (m *Materials) Proof(t *testing.T, snapshot *protocol.SnapshotView, task registry.Task, spec protocol.TaskSpec, limit int64) (protocol.DelegationEvidence, []string, wallet.Signer) {
	t.Helper()
	evidence := protocol.DelegationEvidence{TaskID: task.ID, TaskSpec: spec, Holder: seed.SubjectB1}
	var path []string
	var parent registry.Grant
	roles := []string{"C", "U", "A1", "B1"}
	trustDomains := []string{"A", "B", "C"}
	if task.Mode == protocol.ModeDomainAuthority {
		roles = []string{"PA", "U", "A1", "B1"}
		trustDomains = []string{"A", "B"}
	}
	for i, role := range roles[:len(roles)-1] {
		constraints := spec.Constraints
		if i == len(roles)-2 {
			constraints = maps.Clone(spec.Constraints)
			constraints["amountMinor"] = protocol.Constraint{Operator: protocol.OperatorMax, Value: json.RawMessage(strconv.FormatInt(limit, 10))}
		}
		issuer, grantee := m.Fixtures.Identities[role], m.Fixtures.Identities[roles[i+1]]
		issuerCred, granteeCred := m.Fixtures.Credentials[role], m.Fixtures.Credentials[roles[i+1]]
		id := registry.Digest([]byte("test-grant-" + task.ID + "-" + role))
		claims := protocol.GrantClaims{
			ID: id, RootID: id, TaskID: task.ID, TaskSpecDigest: task.Digest, AuthorizationMode: task.Mode, PrincipalDomain: task.Domain,
			DeploymentID: task.DeploymentID, ResourceID: task.Resource, Issuer: issuer.ID, Grantee: grantee.ID,
			IssuerKeyVersion: issuer.KeyVersion, GranteeKeyVersion: grantee.KeyVersion, IssuerCredentialID: issuerCred.ID, GranteeCredentialID: granteeCred.ID,
			Resources: spec.Resources, Actions: spec.Actions, Audiences: []string{SupplierAudience}, Constraints: constraints,
			NBF: task.NBF, EXP: task.EXP, RemainingDepth: uint8(2 - i),
		}
		if i > 0 {
			parentID, parentDigest := parent.ID, parent.Digest
			claims.RootID, claims.ParentID, claims.ParentDigest = parent.Root, &parentID, &parentDigest
		}
		priv, err := provision.LoadECPrivateKeyPEM(m.instance.PrivatePath("app", role+".key.pem"))
		require.NoError(t, err)
		raw, digest, err := protocol.SignGrant(priv, issuer.KeyID, &claims)
		require.NoError(t, err)
		parent = registry.Grant{
			Bound: task.Bound, ID: id, Parent: parent.ID, ParentDigest: parent.Digest, Root: claims.RootID, Task: task.ID,
			Mode: task.Mode, Domain: task.Domain, Resource: task.Resource, Issuer: issuer.ID, Grantee: grantee.ID,
			IssuerKeyVersion: issuer.KeyVersion, GranteeKeyVersion: grantee.KeyVersion, IssuerCredential: issuerCred.ID, GranteeCredential: granteeCred.ID,
			Digest: digest, Depth: claims.RemainingDepth, Interval: task.Interval, Version: task.Version,
		}
		snapshot.Grants[id] = parent
		path = append(path, id)
		evidence.Grants = append(evidence.Grants, raw)
		presentation, err := m.presentation(role)
		require.NoError(t, err)
		evidence.AncestorCredentials = append(evidence.AncestorCredentials, protocol.AncestorCredential{CredentialID: issuerCred.ID, Presentation: presentation})
	}
	slices.SortFunc(evidence.AncestorCredentials, func(a, b protocol.AncestorCredential) int {
		return protocol.CompareUTF16(a.CredentialID, b.CredentialID)
	})
	for _, domainID := range trustDomains {
		certification, err := readSecret(m.instance.RegistryPath("certifications", domainID+".jws"))
		require.NoError(t, err)
		evidence.TrustPaths = append(evidence.TrustPaths, protocol.TrustPathEntry{
			Issuer: m.Fixtures.Domains[domainID].Issuers[0].ID, DomainCertification: certification,
		})
	}
	holder := m.Fixtures.Identities["B1"]
	priv, err := provision.LoadECPrivateKeyPEM(m.instance.PrivatePath("app", "B1.key.pem"))
	require.NoError(t, err)
	evidence.HolderPresentation, err = m.presentation("B1")
	require.NoError(t, err)
	return evidence, path, wallet.Signer{DID: holder.ID, KeyID: holder.KeyID, KeyVersion: holder.KeyVersion,
		CredentialID: m.Fixtures.Credentials["B1"].ID, PrivateKey: priv, Presentation: evidence.HolderPresentation}
}

func (m *Materials) presentation(role string) (string, error) {
	return readSecret(m.instance.PrivatePath("credentials", role+".sdjwt"))
}

func readSecret(path string) (string, error) {
	raw, err := os.ReadFile(path)
	return strings.TrimSpace(string(raw)), err
}
