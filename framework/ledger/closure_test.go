package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/protocol"
	"grad/protocol/registry"
)

type memStateReader struct {
	records   map[string][]byte
	readErr   map[string]error
	listErr   map[string]error
	readCount map[string]int
}

func newMemStateReader() *memStateReader {
	return &memStateReader{
		records:   make(map[string][]byte),
		readErr:   make(map[string]error),
		listErr:   make(map[string]error),
		readCount: make(map[string]int),
	}
}

func (m *memStateReader) put(t *testing.T, key string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	m.records[key] = raw
}

func (m *memStateReader) ReadRecord(key string) ([]byte, error) {
	m.readCount[key]++
	if err := m.readErr[key]; err != nil {
		return nil, err
	}
	raw, ok := m.records[key]
	if !ok || len(raw) == 0 {
		return nil, ErrRecordNotFound
	}
	return raw, nil
}

func (m *memStateReader) ListPrefix(prefix string) (map[string][]byte, error) {
	if err := m.listErr[prefix]; err != nil {
		return nil, err
	}
	out := make(map[string][]byte)
	for k, v := range m.records {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

func seedClosureFixture(t *testing.T, depID string) (*memStateReader, registry.RootRecord) {
	t.Helper()
	r := newMemStateReader()
	bound := registry.Bound{DeploymentID: depID}
	active := registry.Version{Status: registry.Active, Revision: 1}
	root := registry.RootRecord{
		DID:        "did:web:t.local",
		KeyID:      "did:web:t.local#key-1",
		KeyVersion: 1,
	}

	// Use custom domain names "X", "Y", "Z" and a configured authority DID.
	r.put(t, registry.Key(registry.KeyKindDomain, "X"), registry.Domain{
		Bound: bound, ID: "X", DID: "did:web:x.local", Certification: "cert-X",
		Authorities: map[string]string{"documents": "did:web:x.local:document-authority"}, Version: active,
	})
	r.put(t, registry.Key(registry.KeyKindDomain, "Y"), registry.Domain{
		Bound: bound, ID: "Y", DID: "did:web:y.local", Certification: "cert-Y", Version: active,
	})
	r.put(t, registry.Key(registry.KeyKindDomain, "Z"), registry.Domain{
		Bound: bound, ID: "Z", DID: "did:web:z.local", Certification: "cert-Z", Version: active,
	})
	r.put(t, registry.Key(registry.KeyKindCertification, "cert-X"), registry.Certification{Bound: bound, ID: "cert-X", Domain: "X", Version: active})
	r.put(t, registry.Key(registry.KeyKindCertification, "cert-Y"), registry.Certification{Bound: bound, ID: "cert-Y", Domain: "Y", Version: active})
	r.put(t, registry.Key(registry.KeyKindCertification, "cert-Z"), registry.Certification{Bound: bound, ID: "cert-Z", Domain: "Z", Version: active})

	for _, id := range []registry.Identity{
		{Bound: bound, ID: "did:web:x.local", Domain: "X", Kind: registry.EntityDomain, Version: active},
		{Bound: bound, ID: "did:web:y.local", Domain: "Y", Kind: registry.EntityDomain, Version: active},
		{Bound: bound, ID: "did:web:z.local", Domain: "Z", Kind: registry.EntityDomain, Version: active},
		{Bound: bound, ID: "did:web:x.local:ix", Domain: "X", Kind: registry.EntityIssuer, Version: active},
		{Bound: bound, ID: "did:web:y.local:iy", Domain: "Y", Kind: registry.EntityIssuer, Version: active},
		{Bound: bound, ID: "did:web:z.local:iz", Domain: "Z", Kind: registry.EntityIssuer, Version: active},
		{Bound: bound, ID: "did:web:x.local:u", Domain: "X", Kind: registry.EntityUser, Version: active},
		{Bound: bound, ID: "did:web:x.local:a1", Domain: "X", Kind: registry.EntityAgent, Version: active},
		{Bound: bound, ID: "did:web:x.local:document-authority", Domain: "X", Kind: registry.EntityService, Version: active},
		{Bound: bound, ID: "did:web:y.local:owner", Domain: "Y", Kind: registry.EntityService, Version: active},
		{Bound: bound, ID: "did:web:z.local:broker", Domain: "Z", Kind: registry.EntityAgent, Version: active},
	} {
		r.put(t, registry.Key(registry.KeyKindIdentity, id.ID), id)
	}

	for _, c := range []registry.Credential{
		{Bound: bound, ID: "cred-u", Issuer: "did:web:x.local:ix", Subject: "did:web:x.local:u", Version: active},
		{Bound: bound, ID: "cred-a1", Issuer: "did:web:x.local:ix", Subject: "did:web:x.local:a1", Version: active},
		{Bound: bound, ID: "cred-pa", Issuer: "did:web:x.local:ix", Subject: "did:web:x.local:document-authority", Version: active},
		{Bound: bound, ID: "cred-y", Issuer: "did:web:y.local:iy", Subject: "did:web:y.local:owner", Version: active},
	} {
		r.put(t, registry.Key(registry.KeyKindCredential, c.ID), c)
	}

	for _, mode := range registry.StandardAuthModeRules("documents") {
		r.put(t, registry.Key(registry.KeyKindMode, mode.ModeID), mode)
	}

	r.put(t, registry.Key(registry.KeyKindTask, "task-1"), registry.Task{
		Bound: bound, ID: "task-1", Creator: "did:web:x.local:u", CreatorCredential: "cred-u",
		Domain: "X", Mode: registry.ModeResourcePreauth, Version: active,
	})
	g0Dig := registry.Digest([]byte("g0-jws"))
	r.put(t, registry.Key(registry.KeyKindGrant, "g0"), registry.Grant{
		Bound: bound, ID: "g0", Root: "g0", Task: "task-1", Mode: registry.ModeResourcePreauth, Domain: "X",
		Issuer: "did:web:y.local:owner", Grantee: "did:web:x.local:u",
		IssuerCredential: "cred-y", GranteeCredential: "cred-u",
		Digest: g0Dig, Version: active,
	})
	r.put(t, registry.Key(registry.KeyKindGrant, "g1"), registry.Grant{
		Bound: bound, ID: "g1", Parent: "g0", ParentDigest: g0Dig, Root: "g0", Task: "task-1", Mode: registry.ModeResourcePreauth, Domain: "X",
		Issuer: "did:web:x.local:u", Grantee: "did:web:x.local:a1",
		IssuerCredential: "cred-u", GranteeCredential: "cred-a1",
		Digest: registry.Digest([]byte("g1-jws")), Version: active,
	})
	return r, root
}

func TestAssembleDependencyClosureNonHardcodedDomainsAndDynamicAuthority(t *testing.T) {
	depID := registry.Digest([]byte("dep-closure-1"))
	r, root := seedClosureFixture(t, depID)
	now := time.Now().UTC()

	// 1. Grant closure loads X and Y, prunes unrelated Z, and dynamically loads the configured authority of X.
	closure, err := AssembleDependencyClosure(r, "g1", ClosureOptions{
		DeploymentID:  depID,
		Root:          root,
		ResourceOwner: "did:web:y.local:owner",
		Height:        12,
		Now:           now,
		IncludeLinks:  true,
	})
	require.NoError(t, err)
	assert.Len(t, closure.OrderedGrants, 2)
	assert.Equal(t, "g1", closure.OrderedGrants[0].ID)
	assert.Equal(t, "g0", closure.OrderedGrants[1].ID)
	assert.Equal(t, "did:web:y.local:owner", closure.Snapshot.ResourceOwner)
	assert.Contains(t, closure.Snapshot.Domains, "X")
	assert.Contains(t, closure.Snapshot.Domains, "Y")
	assert.NotContains(t, closure.Snapshot.Domains, "Z")
	assert.Contains(t, closure.Snapshot.Identities, "did:web:x.local:document-authority")

	// 2. Empty leafGrantID loads ALL domains dynamically (X, Y, Z) with without fixed domain names.
	ready, err := AssembleDependencyClosure(r, "", ClosureOptions{
		DeploymentID: depID,
		Root:         root,
		Now:          now,
		IncludeLinks: true,
	})
	require.NoError(t, err)
	assert.Contains(t, ready.Snapshot.Domains, "X")
	assert.Contains(t, ready.Snapshot.Domains, "Y")
	assert.Contains(t, ready.Snapshot.Domains, "Z")
	assert.Contains(t, ready.Snapshot.Certifications, "cert-X")
	assert.Contains(t, ready.Snapshot.Certifications, "cert-Y")
	assert.Contains(t, ready.Snapshot.Certifications, "cert-Z")
	assert.Contains(t, ready.Snapshot.Identities, "did:web:x.local:document-authority")
}

func TestAssembleDependencyClosureRequiresAnchoredMode(t *testing.T) {
	deploymentID := registry.Digest([]byte("dependency-closure"))
	reader, root := seedClosureFixture(t, deploymentID)
	opts := ClosureOptions{DeploymentID: deploymentID, Root: root}
	mode := registry.ModeResourcePreauth
	key := registry.Key(registry.KeyKindMode, mode)

	closure, err := AssembleDependencyClosure(reader, "g1", opts)
	require.NoError(t, err)
	assert.Contains(t, closure.Snapshot.AuthModeRules, mode)

	delete(reader.records, key)
	_, err = AssembleDependencyClosure(reader, "g1", opts)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
}

func TestAssembleDependencyClosureEnforcesParentDigestCycleAndMaxDepth(t *testing.T) {
	depID := registry.Digest([]byte("dep-closure-rules"))

	t.Run("parent digest mismatch fails closed", func(t *testing.T) {
		r, root := seedClosureFixture(t, depID)
		var g1 registry.Grant
		require.NoError(t, json.Unmarshal(r.records[registry.Key(registry.KeyKindGrant, "g1")], &g1))
		g1.ParentDigest = registry.Digest([]byte("wrong-parent-digest"))
		r.put(t, registry.Key(registry.KeyKindGrant, "g1"), g1)

		_, err := AssembleDependencyClosure(r, "g1", ClosureOptions{DeploymentID: depID, Root: root})
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodeGrantChainInvalid))
		assert.True(t, registry.HasCode(err, registry.ErrCodeInvalidState))
	})

	t.Run("cycle fails closed", func(t *testing.T) {
		r, root := seedClosureFixture(t, depID)
		var g0, g1 registry.Grant
		require.NoError(t, json.Unmarshal(r.records[registry.Key(registry.KeyKindGrant, "g0")], &g0))
		require.NoError(t, json.Unmarshal(r.records[registry.Key(registry.KeyKindGrant, "g1")], &g1))
		// g2 -> g1 -> g2 cycle while leaf.Root points to valid g0.
		g2Dig := registry.Digest([]byte("g2-jws"))
		g1.Parent = "g2"
		g1.ParentDigest = g2Dig
		r.put(t, registry.Key(registry.KeyKindGrant, "g1"), g1)
		r.put(t, registry.Key(registry.KeyKindGrant, "g2"), registry.Grant{
			Bound: g1.Bound, ID: "g2", Parent: "g1", ParentDigest: g1.Digest, Root: "g0", Task: "task-1",
			Mode: registry.ModeResourcePreauth, Domain: "X",
			Issuer: "did:web:x.local:u", Grantee: "did:web:x.local:a1",
			IssuerCredential: "cred-u", GranteeCredential: "cred-a1",
			Digest: g2Dig, Version: g1.Version,
		})

		_, err := AssembleDependencyClosure(r, "g2", ClosureOptions{DeploymentID: depID, Root: root})
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodeGrantChainInvalid))
	})

	t.Run("depth exceeding MaxGrantDepth fails closed", func(t *testing.T) {
		r, root := seedClosureFixture(t, depID)
		bound := registry.Bound{DeploymentID: depID}
		active := registry.Version{Status: registry.Active, Revision: 1}
		parentID := "g0"
		parentDig := registry.Digest([]byte("g0-jws"))
		// Create MaxGrantDepth+1 hops on top of root (hops 0..MaxGrantDepth+1 -> exceeds MaxGrantDepth=32).
		for i := 1; i <= registry.MaxGrantDepth+1; i++ {
			id := fmt.Sprintf("deep-%d", i)
			dig := registry.Digest([]byte("jws-" + id))
			r.put(t, registry.Key(registry.KeyKindGrant, id), registry.Grant{
				Bound: bound, ID: id, Parent: parentID, ParentDigest: parentDig, Root: "g0", Task: "task-1",
				Mode: registry.ModeResourcePreauth, Domain: "X",
				Issuer: "did:web:x.local:u", Grantee: "did:web:x.local:a1",
				IssuerCredential: "cred-u", GranteeCredential: "cred-a1",
				Digest: dig, Version: active,
			})
			parentID, parentDig = id, dig
		}

		_, err := AssembleDependencyClosure(r, parentID, ClosureOptions{DeploymentID: depID, Root: root})
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodeGrantChainInvalid))
	})
}

func TestAssembleDependencyClosureLinkFailClosed(t *testing.T) {
	depID := registry.Digest([]byte("dep-closure-links"))

	t.Run("link prefix query error aborts immediately", func(t *testing.T) {
		r, root := seedClosureFixture(t, depID)
		r.listErr[registry.KeyKindLink+"/"] = errors.New("connection reset by peer")

		_, err := AssembleDependencyClosure(r, "g1", ClosureOptions{
			DeploymentID: depID, Root: root, IncludeLinks: true,
		})
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
		assert.Contains(t, err.Error(), "connection reset by peer")
	})

	t.Run("corrupt link JSON aborts immediately", func(t *testing.T) {
		r, root := seedClosureFixture(t, depID)
		r.records[registry.Key(registry.KeyKindLink, "bad-link")] = []byte(`{"id": "bad",`)

		_, err := AssembleDependencyClosure(r, "g1", ClosureOptions{
			DeploymentID: depID, Root: root, IncludeLinks: true,
		})
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
	})

	t.Run("missing linked domain aborts immediately", func(t *testing.T) {
		r, root := seedClosureFixture(t, depID)
		r.put(t, registry.Key(registry.KeyKindLink, "link-missing-dom"), registry.IdentityLink{
			Bound:         registry.Bound{DeploymentID: depID},
			ID:            "link-missing-dom",
			SourceDomain:  "X",
			SourceSubject: "did:web:x.local:u",
			TargetDomain:  "MISSING",
			TargetSubject: "did:web:z.local:broker",
			Version:       registry.Version{Status: registry.Active, Revision: 1},
		})

		_, err := AssembleDependencyClosure(r, "g1", ClosureOptions{
			DeploymentID: depID, Root: root, IncludeLinks: true,
		})
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
		assert.True(t, registry.HasCode(err, registry.ErrCodeMissingDependency))
	})

	t.Run("valid link loads linked domain cert and subjects", func(t *testing.T) {
		r, root := seedClosureFixture(t, depID)
		r.put(t, registry.Key(registry.KeyKindLink, "link-xz"), registry.IdentityLink{
			Bound:           registry.Bound{DeploymentID: depID},
			ID:              "link-xz",
			SourceDomain:    "X",
			SourceSubject:   "did:web:x.local:u",
			TargetDomain:    "Z",
			TargetSubject:   "did:web:z.local:broker",
			EffectiveActive: true,
			Version:         registry.Version{Status: registry.Active, Revision: 1},
		})

		closure, err := AssembleDependencyClosure(r, "g1", ClosureOptions{
			DeploymentID: depID, Root: root, IncludeLinks: true,
		})
		require.NoError(t, err)
		assert.Contains(t, closure.Snapshot.Links, "link-xz")
		assert.Contains(t, closure.Snapshot.Domains, "Z")
		assert.Contains(t, closure.Snapshot.Certifications, "cert-Z")
		assert.Contains(t, closure.Snapshot.Identities, "did:web:z.local:broker")
	})
}
