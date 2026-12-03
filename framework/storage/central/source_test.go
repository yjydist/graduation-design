package central

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/ledger"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestCheckFreshValidation(t *testing.T) {
	src := &Source{DeploymentID: registry.Digest([]byte("dep-central"))}
	now := time.Now().UTC()

	for _, tc := range []struct {
		name string
		snap *ledger.StateSnapshot
		want bool
	}{
		{"nil snapshot", nil, false},
		{"wrong source", &ledger.StateSnapshot{
			StateSource: ledger.SourceFabric,
			Centralized: &ledger.CentralSnapshotMeta{Revision: 1, StateReadAt: now},
		}, false},
		{"nil centralized metadata", &ledger.StateSnapshot{StateSource: ledger.SourceCentralized}, false},
		{"zero revision", &ledger.StateSnapshot{
			StateSource: ledger.SourceCentralized,
			Centralized: &ledger.CentralSnapshotMeta{Revision: 0, StateReadAt: now},
		}, false},
		{"zero read time", &ledger.StateSnapshot{
			StateSource: ledger.SourceCentralized,
			Centralized: &ledger.CentralSnapshotMeta{Revision: 1},
		}, false},
		{"valid centralized", &ledger.StateSnapshot{
			StateSource: ledger.SourceCentralized,
			Centralized: &ledger.CentralSnapshotMeta{Revision: 1, StateReadAt: now},
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh, err := src.CheckFresh(context.Background(), tc.snap)
			if tc.want {
				require.NoError(t, err)
				assert.Equal(t, ledger.SourceCentralized, fresh.StateSource)
				assert.Nil(t, fresh.FabricProbe)
				require.NotNil(t, fresh.Centralized)
				assert.Equal(t, int64(1), fresh.Centralized.Revision)
				assert.True(t, fresh.Centralized.StateReadAt.Equal(now))
			} else {
				require.Error(t, err)
				assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
			}
		})
	}
}

func TestCentralClosureParityWithFabricRules(t *testing.T) {
	snap := sampleCentralSnapshot()
	// Add unrelated domain B which must be pruned from A/C grant closure.
	snap.Domains["B"] = registry.Domain{ID: "B", DID: "did:web:b.local", Certification: "cert-B", Version: registry.Version{Status: registry.Active, Revision: 1}}
	snap.Certifications["cert-B"] = registry.Certification{ID: "cert-B", Domain: "B", Version: registry.Version{Status: registry.Active, Revision: 1}}

	reader, err := newSnapshotStateReader(snap)
	require.NoError(t, err)
	closure, err := ledger.AssembleDependencyClosure(reader, "g1", ledger.ClosureOptions{
		DeploymentID:  snap.DeploymentID,
		Root:          snap.Root,
		ResourceOwner: snap.ResourceOwner,
		Now:           time.Now().UTC(),
		IncludeLinks:  true,
	})
	require.NoError(t, err)
	assert.Contains(t, closure.Snapshot.Grants, "g1")
	assert.Contains(t, closure.Snapshot.Grants, "g0")
	assert.Contains(t, closure.Snapshot.AuthModeRules, registry.ModeResourcePreauth)
	assert.Contains(t, closure.Snapshot.Domains, "A")
	assert.Contains(t, closure.Snapshot.Domains, "C")
	assert.NotContains(t, closure.Snapshot.Domains, "B")

	// Parent digest mismatch must now fail identically to Fabric views.
	badDigest := sampleCentralSnapshot()
	g1 := badDigest.Grants["g1"]
	g1.ParentDigest = registry.Digest([]byte("tampered-parent"))
	badDigest.Grants["g1"] = g1
	badReader, err := newSnapshotStateReader(badDigest)
	require.NoError(t, err)
	_, err = ledger.AssembleDependencyClosure(badReader, "g1", ledger.ClosureOptions{
		DeploymentID: badDigest.DeploymentID,
		Root:         badDigest.Root,
		IncludeLinks: true,
	})
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeGrantChainInvalid))

	// Cycle detection must fail closed.
	cyclic := sampleCentralSnapshot()
	g0 := cyclic.Grants["g0"]
	g0.Parent = "g1"
	cyclic.Grants["g0"] = g0
	cycReader, err := newSnapshotStateReader(cyclic)
	require.NoError(t, err)
	_, err = ledger.AssembleDependencyClosure(cycReader, "g1", ledger.ClosureOptions{
		DeploymentID: cyclic.DeploymentID,
		Root:         cyclic.Root,
		IncludeLinks: true,
	})
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeGrantChainInvalid))

	// MaxGrantDepth (>32 hops) must fail closed identically to Fabric views.
	deep := sampleCentralSnapshot()
	prevID := "g0"
	prevDig := deep.Grants["g0"].Digest
	for hop := 1; hop <= registry.MaxGrantDepth+1; hop++ {
		id := fmt.Sprintf("g-hop-%d", hop)
		dig := registry.Digest([]byte(id))
		deep.Grants[id] = registry.Grant{
			Bound:             registry.Bound{DeploymentID: deep.DeploymentID},
			ID:                id,
			Parent:            prevID,
			ParentDigest:      prevDig,
			Root:              "g0",
			Task:              "task-1",
			Mode:              registry.ModeResourcePreauth,
			Domain:            "A",
			Issuer:            "did:web:a.local:u",
			Grantee:           "did:web:a.local:a1",
			IssuerCredential:  "cred-u",
			GranteeCredential: "cred-a1",
			Digest:            dig,
			Version:           registry.Version{Status: registry.Active, Revision: 1},
		}
		prevID = id
		prevDig = dig
	}
	deepReader, err := newSnapshotStateReader(deep)
	require.NoError(t, err)
	_, err = ledger.AssembleDependencyClosure(deepReader, prevID, ledger.ClosureOptions{
		DeploymentID: deep.DeploymentID,
		Root:         deep.Root,
		IncludeLinks: true,
	})
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeGrantChainInvalid))

	// Missing root mode fails closed, even if the other registry records are complete.
	unregistered := sampleCentralSnapshot()
	delete(unregistered.AuthModeRules, registry.ModeResourcePreauth)
	unregisteredReader, err := newSnapshotStateReader(unregistered)
	require.NoError(t, err)
	_, err = ledger.AssembleDependencyClosure(unregisteredReader, "g1", ledger.ClosureOptions{
		DeploymentID: unregistered.DeploymentID,
		Root:         unregistered.Root,
		IncludeLinks: true,
	})
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, registry.ErrCodeMissingDependency))

}

func sampleCentralSnapshot() *protocol.SnapshotView {
	depID := registry.Digest([]byte("central-deployment"))
	bound := registry.Bound{DeploymentID: depID}
	g0Digest := registry.Digest([]byte("g0-jws"))
	g1Digest := registry.Digest([]byte("g1-jws"))
	modes := make(map[string]registry.AuthModeRule)
	for _, mode := range registry.StandardAuthModeRules("delegation") {
		modes[mode.ModeID] = mode
	}
	return &protocol.SnapshotView{
		DeploymentID:  depID,
		ResourceOwner: "did:web:c.local:resource",
		AuthModeRules: modes,
		Root: registry.RootRecord{
			DID:            "did:web:t.local",
			Management:     registry.Management{MSPID: "TMsp", CertificateSHA256: registry.Digest([]byte("t-cert"))},
			DocumentDigest: registry.Digest([]byte("t-doc")),
			KeyID:          "did:web:t.local#key-1",
			KeyVersion:     1,
			PublicKey:      "04" + registry.Digest([]byte("pub-x")) + registry.Digest([]byte("pub-y")),
		},
		Domains: map[string]registry.Domain{
			"A": {Bound: bound, ID: "A", DID: "did:web:a.local", Certification: "cert-A", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"C": {Bound: bound, ID: "C", DID: "did:web:c.local", Certification: "cert-C", Version: registry.Version{Status: registry.Active, Revision: 1}},
		},
		Certifications: map[string]registry.Certification{
			"cert-A": {Bound: bound, ID: "cert-A", Domain: "A", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"cert-C": {Bound: bound, ID: "cert-C", Domain: "C", Version: registry.Version{Status: registry.Active, Revision: 1}},
		},
		Identities: map[string]registry.Identity{
			"did:web:a.local":          {Bound: bound, ID: "did:web:a.local", Domain: "A", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"did:web:c.local":          {Bound: bound, ID: "did:web:c.local", Domain: "C", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"did:web:a.local:ia":       {Bound: bound, ID: "did:web:a.local:ia", Domain: "A", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"did:web:c.local:ic":       {Bound: bound, ID: "did:web:c.local:ic", Domain: "C", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"did:web:a.local:u":        {Bound: bound, ID: "did:web:a.local:u", Domain: "A", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"did:web:a.local:a1":       {Bound: bound, ID: "did:web:a.local:a1", Domain: "A", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"did:web:c.local:resource": {Bound: bound, ID: "did:web:c.local:resource", Domain: "C", Version: registry.Version{Status: registry.Active, Revision: 1}},
		},
		Credentials: map[string]registry.Credential{
			"cred-u":  {Bound: bound, ID: "cred-u", Issuer: "did:web:a.local:ia", Subject: "did:web:a.local:u", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"cred-a1": {Bound: bound, ID: "cred-a1", Issuer: "did:web:a.local:ia", Subject: "did:web:a.local:a1", Version: registry.Version{Status: registry.Active, Revision: 1}},
			"cred-c":  {Bound: bound, ID: "cred-c", Issuer: "did:web:c.local:ic", Subject: "did:web:c.local:resource", Version: registry.Version{Status: registry.Active, Revision: 1}},
		},
		Tasks: map[string]registry.Task{
			"task-1": {Bound: bound, ID: "task-1", Creator: "did:web:a.local:u", CreatorCredential: "cred-u", Domain: "A", Mode: registry.ModeResourcePreauth, Version: registry.Version{Status: registry.Active, Revision: 1}},
		},
		Grants: map[string]registry.Grant{
			"g0": {
				Bound: bound, ID: "g0", Root: "g0", Task: "task-1", Mode: registry.ModeResourcePreauth, Domain: "A",
				Issuer: "did:web:c.local:resource", Grantee: "did:web:a.local:u",
				IssuerCredential: "cred-c", GranteeCredential: "cred-u",
				Digest: g0Digest, Version: registry.Version{Status: registry.Active, Revision: 1},
			},
			"g1": {
				Bound: bound, ID: "g1", Parent: "g0", ParentDigest: g0Digest, Root: "g0", Task: "task-1", Mode: registry.ModeResourcePreauth, Domain: "A",
				Issuer: "did:web:a.local:u", Grantee: "did:web:a.local:a1",
				IssuerCredential: "cred-u", GranteeCredential: "cred-a1",
				Digest: g1Digest, Version: registry.Version{Status: registry.Active, Revision: 1},
			},
		},
		Links: map[string]registry.IdentityLink{},
	}
}
