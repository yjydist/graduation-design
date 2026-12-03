//go:build db

package fabric

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	cb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/ledger"
	"grad/framework/storage/central"
	"grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	testSubjectU = "did:web:a.local:u"
	testSubjectC = "did:web:c.local:resource"
)

func TestMain(m *testing.M) {
	os.Exit(testkit.RunWithPostgres(m))
}

func TestApplicationTimeIsCapturedWithTheCommittedCheckpoint(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenMigratedPool(t)
	deployment := &Deployment{
		DeploymentFields: registry.DeploymentFields{GenesisHash: "genesis"}, DeploymentID: registry.Digest([]byte(t.Name())),
		DefinitionBlock: Point{Number: 1}, InitBlock: Point{Number: 2},
	}
	view := View{DB: pool, Deployment: deployment}
	block := &Block{Point: Point{Hash: deployment.GenesisHash}, raw: &cb.Block{Header: &cb.BlockHeader{}}}
	interrupted := errors.New("interrupted replay")
	event, err := view.apply(ctx, block, func() error { return interrupted })
	require.ErrorIs(t, err, interrupted)
	require.Nil(t, event)

	var beforeCommit time.Time
	event, err = view.apply(ctx, block, func() error {
		beforeCommit = time.Now().UTC()
		return nil
	})
	require.NoError(t, err)
	require.NotNil(t, event)
	head, err := view.Head(ctx, pool, false)
	readAt := time.Now().UTC()
	require.NoError(t, err)
	require.Equal(t, *head, Point{Number: event.BlockNumber, Hash: event.BlockHash})
	require.False(t, event.AppliedAt.Before(beforeCommit))
	require.False(t, event.AppliedAt.After(readAt))

	event, err = view.apply(ctx, block, nil)
	require.NoError(t, err)
	require.Nil(t, event, "replayed checkpoint must not get a new application time")
}

type testFixtureSet struct {
	dep   *Deployment
	domA  registry.Domain
	domB  registry.Domain
	domC  registry.Domain
	certA registry.Certification
	certB registry.Certification
	certC registry.Certification
	ids   map[string]registry.Identity
	creds map[string]registry.Credential
	task  registry.Task
	g0    registry.Grant
	g1    registry.Grant
}

func makeTestFixtureSet(t *testing.T, label string) *testFixtureSet {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	iv := registry.Interval{NBF: now.Add(-time.Hour).Unix(), EXP: now.Add(time.Hour).Unix()}

	mkPub := func() string {
		k, err := protocol.GenerateP256Key()
		require.NoError(t, err)
		hexPub, err := protocol.FormatAppPublicKey(&k.PublicKey)
		require.NoError(t, err)
		return hexPub
	}
	mkMgmt := func(msp, tag string) registry.Management {
		return registry.Management{MSPID: msp, CertificateSHA256: registry.Digest([]byte(label + ":" + msp + ":" + tag))}
	}

	df := registry.DeploymentFields{
		ChannelID:    registry.DefaultChannel,
		GenesisHash:  registry.Digest([]byte("genesis-" + label)),
		InstanceID:   registry.Digest([]byte("instance-" + label)),
		RegistryName: registry.Registry,
	}
	depID := df.DeploymentID()
	bound := registry.Bound{DeploymentID: depID}
	boot := registry.Bootstrap{
		DeploymentFields: df,
		Root: registry.RootRecord{
			DID:            "did:web:t.local",
			Management:     mkMgmt("TMsp", "T"),
			DocumentDigest: registry.Digest([]byte("t-doc-" + label)),
			KeyID:          "did:web:t.local#key-1",
			KeyVersion:     1,
			PublicKey:      mkPub(),
		},
		Initializer:        mkMgmt("AMsp", "init"),
		TaskCreators:       []registry.TaskAuthority{{Domain: "A", Subject: testSubjectU, Management: mkMgmt("AMsp", "U")}},
		AuthModeRules:      registry.StandardAuthModeRules("delegation"),
		ResourceID:         registry.Digest([]byte("resource:" + testSubjectC)),
		ResourceOwner:      testSubjectC,
		ResourceManagement: mkMgmt("CMsp", "C"),
	}
	bootRaw, err := json.Marshal(boot)
	require.NoError(t, err)
	dep := &Deployment{
		DeploymentFields: df,
		DeploymentID:     depID,
		BootstrapDigest:  registry.Digest(bootRaw),
		Bootstrap:        boot,
	}

	mkID := func(did, dom, kind, msp, tag string) registry.Identity {
		return registry.Identity{
			Bound:             bound,
			ID:                did,
			Domain:            dom,
			Kind:              kind,
			Management:        mkMgmt(msp, tag),
			DocumentDigest:    registry.Digest([]byte("doc-" + did)),
			KeyID:             did + "#key-1",
			KeyVersion:        1,
			PublicKey:         mkPub(),
			AccountCommitment: registry.Digest([]byte("acct-" + did)),
			Version:           registry.Version{Status: registry.Active, Revision: 1},
		}
	}

	ids := map[string]registry.Identity{
		"domA": mkID("did:web:a.local", "A", registry.EntityDomain, "AMsp", "domA"),
		"domB": mkID("did:web:b.local", "B", registry.EntityDomain, "BMsp", "domB"),
		"domC": mkID("did:web:c.local", "C", registry.EntityDomain, "CMsp", "domC"),
		"IA":   mkID("did:web:a.local:ia", "A", registry.EntityIssuer, "AMsp", "IA"),
		"IB":   mkID("did:web:b.local:ib", "B", registry.EntityIssuer, "BMsp", "IB"),
		"IC":   mkID("did:web:c.local:ic", "C", registry.EntityIssuer, "CMsp", "IC"),
		"U":    mkID(testSubjectU, "A", registry.EntityUser, "AMsp", "U"),
		"A1":   mkID("did:web:a.local:a1", "A", registry.EntityAgent, "AMsp", "A1"),
		"PA":   mkID("did:web:a.local:pa", "A", registry.EntityService, "AMsp", "PA"),
		"B1":   mkID("did:web:b.local:b1", "B", registry.EntityAgent, "BMsp", "B1"),
		"C":    mkID(testSubjectC, "C", registry.EntityService, "CMsp", "C"),
	}

	certA := registry.Certification{
		Bound: bound, ID: "cert-A-" + label, Domain: "A", RootKeyVersion: 1,
		Digest: registry.Digest([]byte("cert-A-" + label)), Interval: iv,
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}
	certB := registry.Certification{
		Bound: bound, ID: "cert-B-" + label, Domain: "B", RootKeyVersion: 1,
		Digest: registry.Digest([]byte("cert-B-" + label)), Interval: iv,
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}
	certC := registry.Certification{
		Bound: bound, ID: "cert-C-" + label, Domain: "C", RootKeyVersion: 1,
		Digest: registry.Digest([]byte("cert-C-" + label)), Interval: iv,
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}

	domA := registry.Domain{
		Bound: bound, ID: "A", DID: "did:web:a.local", Admin: mkMgmt("AMsp", "adminA"),
		Registrar: mkMgmt("AMsp", "regA"), Issuers: []string{ids["IA"].ID},
		Certification: certA.ID, Version: registry.Version{Status: registry.Active, Revision: 1},
	}
	domB := registry.Domain{
		Bound: bound, ID: "B", DID: "did:web:b.local", Admin: mkMgmt("BMsp", "adminB"),
		Registrar: mkMgmt("BMsp", "regB"), Issuers: []string{ids["IB"].ID},
		Certification: certB.ID, Version: registry.Version{Status: registry.Active, Revision: 1},
	}
	domC := registry.Domain{
		Bound: bound, ID: "C", DID: "did:web:c.local", Admin: mkMgmt("CMsp", "adminC"),
		Registrar: mkMgmt("CMsp", "regC"), Issuers: []string{ids["IC"].ID},
		Certification: certC.ID, Version: registry.Version{Status: registry.Active, Revision: 1},
	}

	mkCred := func(id, iss, sub string) registry.Credential {
		return registry.Credential{
			Bound: bound, ID: id, Issuer: iss, Subject: sub,
			IssuerKeyVersion: 1, SubjectKeyVersion: 1, Type: "EnterpriseIdentityCredential",
			ClaimNames: []string{"domain", "role"}, Digest: registry.Digest([]byte("cred-" + id)),
			Interval: iv, Version: registry.Version{Status: registry.Active, Revision: 1},
		}
	}
	creds := map[string]registry.Credential{
		"U":  mkCred("cred-u-"+label, ids["IA"].ID, ids["U"].ID),
		"A1": mkCred("cred-a1-"+label, ids["IA"].ID, ids["A1"].ID),
		"PA": mkCred("cred-pa-"+label, ids["IA"].ID, ids["PA"].ID),
		"B1": mkCred("cred-b1-"+label, ids["IB"].ID, ids["B1"].ID),
		"C":  mkCred("cred-c-"+label, ids["IC"].ID, ids["C"].ID),
	}

	task := registry.Task{
		Bound: bound, ID: "task-" + label, Creator: ids["U"].ID,
		CreatorCredential: creds["U"].ID, CreatorKeyVersion: 1,
		Domain: "A", Mode: registry.ModeResourcePreauth, Resource: boot.ResourceID,
		Digest: registry.Digest([]byte("task-" + label)), Interval: iv,
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}

	g0ID := "g0-" + label
	g0Digest := registry.Digest([]byte("g0-jws-" + label))
	g0 := registry.Grant{
		Bound: bound, ID: g0ID, Root: g0ID, Task: task.ID,
		Mode: registry.ModeResourcePreauth, Domain: "A", Resource: boot.ResourceID,
		Issuer: ids["C"].ID, Grantee: ids["U"].ID, IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredential: creds["C"].ID, GranteeCredential: creds["U"].ID,
		Depth: 2, Digest: g0Digest, Interval: iv,
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}
	g1 := registry.Grant{
		Bound: bound, ID: "g1-" + label, Parent: g0ID, ParentDigest: g0Digest,
		Root: g0ID, Task: task.ID, Mode: registry.ModeResourcePreauth, Domain: "A", Resource: boot.ResourceID,
		Issuer: ids["U"].ID, Grantee: ids["A1"].ID, IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredential: creds["U"].ID, GranteeCredential: creds["A1"].ID,
		Depth: 1, Digest: registry.Digest([]byte("g1-jws-" + label)), Interval: iv,
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}

	return &testFixtureSet{
		dep: dep, domA: domA, domB: domB, domC: domC,
		certA: certA, certB: certB, certC: certC,
		ids: ids, creds: creds, task: task, g0: g0, g1: g1,
	}
}

func seedViewState(t *testing.T, pool *pgxpool.Pool, f *testFixtureSet, blockNo int64, blockHash string) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(context.Background())

	putKV := func(k string, v any) {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		_, err = tx.Exec(ctx, `INSERT INTO fabric_current(deployment, key, value) VALUES($1,$2,$3)
			ON CONFLICT(deployment,key) DO UPDATE SET value=EXCLUDED.value`, f.dep.DeploymentID, k, raw)
		require.NoError(t, err)
	}

	_, err = tx.Exec(ctx, `INSERT INTO fabric_head(deployment, block_no, hash) VALUES($1,$2,$3)
		ON CONFLICT(deployment) DO UPDATE SET block_no=EXCLUDED.block_no, hash=EXCLUDED.hash`,
		f.dep.DeploymentID, blockNo, blockHash)
	require.NoError(t, err)

	putKV(registry.BootstrapKey, f.dep.Bootstrap)
	for _, rule := range f.dep.Bootstrap.AuthModeRules {
		putKV(registry.Key(registry.KeyKindMode, rule.ModeID), rule)
	}
	putKV(registry.Key("domain", "A"), f.domA)
	putKV(registry.Key("domain", "B"), f.domB)
	putKV(registry.Key("domain", "C"), f.domC)
	putKV(registry.Key("certification", f.certA.ID), f.certA)
	putKV(registry.Key("certification", f.certB.ID), f.certB)
	putKV(registry.Key("certification", f.certC.ID), f.certC)
	for _, id := range f.ids {
		putKV(registry.Key("identity", id.ID), id)
	}
	for _, cred := range f.creds {
		putKV(registry.Key("credential", cred.ID), cred)
	}
	putKV(registry.Key("task", f.task.ID), f.task)
	putKV(registry.Key("grant", f.g0.ID), f.g0)
	putKV(registry.Key("grant", f.g1.ID), f.g1)

	require.NoError(t, tx.Commit(ctx))
}

func TestStateProviderAssembleSnapshotAndLockCheckpoint(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()
	f := makeTestFixtureSet(t, "repeatable")

	sp := NewStateProvider(pool, f.dep, nil)

	_, err := sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))

	h5Hash := registry.Digest([]byte("block-5"))
	seedViewState(t, pool, f, 5, h5Hash)

	_, err = sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateStale))

	baseMono := time.Now()
	sp.SetStaticProbe(&ledger.ProbeLease{
		TxID:           registry.Digest([]byte("probe-tx-1")),
		ProbeBlock:     5,
		SentAt:         baseMono,
		Deadline:       baseMono.Add(5 * time.Second),
		SentMonoNs:     1000,
		DeadlineMonoNs: 5_000_001_000,
	})
	sp.SetMonoClock(func() time.Time { return baseMono.Add(5 * time.Second) })
	_, err = sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateStale))

	sp.SetMonoClock(func() time.Time { return baseMono.Add(2 * time.Second) })
	checkedAt := baseMono.Add(2 * time.Second)
	sp.SetMonoClock(func() time.Time { return checkedAt })
	sp.SetAfterRootHook(func() error {
		checkedAt = baseMono.Add(5 * time.Second)
		return nil
	})
	_, err = sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.True(t, registry.HasCode(err, protocol.ErrCodeStateStale), "%v", err)

	sp.SetMonoClock(func() time.Time { return baseMono.Add(2 * time.Second) })
	h6Hash := registry.Digest([]byte("block-6"))
	sp.SetAfterRootHook(func() error {
		g1Rev := f.g1
		g1Rev.Status = registry.Revoked
		g1Rev.Revision = 2
		raw, err := json.Marshal(g1Rev)
		if err != nil {
			return err
		}
		if _, err := pool.Exec(ctx, "UPDATE fabric_current SET value=$3 WHERE deployment=$1 AND key=$2",
			f.dep.DeploymentID, registry.Key("grant", f.g1.ID), raw); err != nil {
			return err
		}
		_, err = pool.Exec(ctx, "UPDATE fabric_head SET block_no=6, hash=$2 WHERE deployment=$1",
			f.dep.DeploymentID, h6Hash)
		return err
	})

	snap5, err := sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	sp.SetAfterRootHook(nil)
	require.NoError(t, err)
	assert.Equal(t, ledger.SourceFabric, snap5.StateSource)
	require.NotNil(t, snap5.Fabric)
	assert.Nil(t, snap5.Centralized)
	assert.Equal(t, int64(5), snap5.Fabric.BlockNumber)
	assert.Equal(t, h5Hash, snap5.Fabric.BlockHash)
	require.NotNil(t, snap5.Fabric.Probe)
	assert.Equal(t, registry.Active, snap5.Snapshot.Grants[f.g1.ID].Status)
	assert.Equal(t, f.dep.Bootstrap.ResourceOwner, snap5.Snapshot.ResourceOwner)

	require.NoError(t, postgres.RunInTx(ctx, pool, func(tx postgres.Tx) error {
		same, err := sp.LockCheckpoint(postgres.TransactionContext(ctx, tx), snap5)
		require.NoError(t, err)
		assert.False(t, same)
		return nil
	}))

	snap6, err := sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.NoError(t, err)
	require.NotNil(t, snap6.Fabric)
	assert.Equal(t, int64(6), snap6.Fabric.BlockNumber)
	assert.Equal(t, registry.Revoked, snap6.Snapshot.Grants[f.g1.ID].Status)

	require.NoError(t, postgres.RunInTx(ctx, pool, func(tx postgres.Tx) error {
		same, err := sp.LockCheckpoint(postgres.TransactionContext(ctx, tx), snap6)
		require.NoError(t, err)
		assert.True(t, same)
		return nil
	}))

	fresh, err := sp.CheckFresh(ctx, snap6)
	require.NoError(t, err)
	assert.Equal(t, ledger.SourceFabric, fresh.StateSource)
	require.NotNil(t, fresh.FabricProbe)
	assert.Nil(t, fresh.Centralized)
	assert.Equal(t, snap6.Fabric.Probe.TxID, fresh.FabricProbe.TxID)

	sp.SetMonoClock(func() time.Time { return baseMono.Add(5 * time.Second) })
	_, err = sp.CheckFresh(ctx, snap6)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateStale))

	sp.SetMonoClock(func() time.Time { return baseMono.Add(2 * time.Second) })
	_, err = pool.Exec(ctx, "DELETE FROM fabric_current WHERE deployment=$1 AND key=$2",
		f.dep.DeploymentID, registry.Key("credential", f.creds["C"].ID))
	require.NoError(t, err)
	_, err = sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
	assert.True(t, registry.HasCode(err, registry.ErrCodeMissingDependency))
}

func TestStateProviderScopedRootAndIdentityLink(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()
	f := makeTestFixtureSet(t, "scoped-link")

	sp := NewStateProvider(pool, f.dep, nil)
	baseMono := time.Now()
	sp.SetStaticProbe(&ledger.ProbeLease{
		TxID:       registry.Digest([]byte("probe-tx-scoped")),
		ProbeBlock: 10,
		SentAt:     baseMono,
		Deadline:   baseMono.Add(30 * time.Second),
	})
	sp.SetMonoClock(func() time.Time { return baseMono })

	seedViewState(t, pool, f, 10, registry.Digest([]byte("block-10")))

	scopedTask := f.task
	scopedTask.ID = "scoped-task"
	scopedTask.Mode = registry.ModeDomainAuthority
	scopedRoot := f.g0
	scopedRoot.ID = "scoped-g0"
	scopedRoot.Root = scopedRoot.ID
	scopedRoot.Task = scopedTask.ID
	scopedRoot.Mode = registry.ModeDomainAuthority
	scopedRoot.Issuer = f.ids["PA"].ID
	scopedRoot.IssuerCredential = f.creds["PA"].ID

	putRec := func(k string, v any) {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO fabric_current(deployment, key, value) VALUES($1,$2,$3)
			ON CONFLICT(deployment,key) DO UPDATE SET value=EXCLUDED.value`, f.dep.DeploymentID, k, raw)
		require.NoError(t, err)
	}
	putRec(registry.Key("task", scopedTask.ID), scopedTask)
	putRec(registry.Key("grant", scopedRoot.ID), scopedRoot)

	withoutScope, err := sp.AssembleSnapshot(ctx, scopedRoot.ID, time.Now().UTC())
	require.NoError(t, err)
	rule := withoutScope.Snapshot.AuthModeRules[registry.ModeDomainAuthority]
	require.False(t, rule.AllowsRoot(scopedTask, f.ids["PA"], f.ids["U"], withoutScope.Snapshot.Domains[f.domA.ID], f.dep.Bootstrap.ResourceOwner))

	domA := f.domA
	domA.Authorities = map[string]string{"delegation": f.ids["PA"].ID}
	domA.Revision = 2
	putRec(registry.Key("domain", "A"), domA)

	now := time.Now().UTC()
	link := registry.IdentityLink{
		Bound:                   registry.Bound{DeploymentID: f.dep.DeploymentID},
		ID:                      "urn:grad:link:view-test",
		SourceDomain:            "A",
		SourceSubject:           f.ids["U"].ID,
		SourceKeyVersion:        1,
		SourceAccountCommitment: f.ids["U"].AccountCommitment,
		TargetDomain:            "B",
		TargetSubject:           f.ids["B1"].ID,
		TargetKeyVersion:        1,
		TargetAccountCommitment: f.ids["B1"].AccountCommitment,
		ProposalDigest:          registry.Digest([]byte("link-prop")),
		ProposedAt:              now.Add(-time.Minute).Unix(),
		ExpiresAt:               now.Add(time.Hour).Unix(),
		EffectiveActive:         true,
		Version:                 registry.Version{Status: registry.Active, Revision: 2},
	}
	putRec(registry.Key("link", link.ID), link)

	snap, err := sp.AssembleSnapshot(ctx, scopedRoot.ID, now)
	require.NoError(t, err)
	assert.True(t, snap.Snapshot.IsIdentityLinkEffective(link.ID))
	assert.True(t, rule.AllowsRoot(scopedTask, f.ids["PA"], f.ids["U"], snap.Snapshot.Domains[f.domA.ID], f.dep.Bootstrap.ResourceOwner))

	link.Status = registry.Revoked
	link.EffectiveActive = false
	putRec(registry.Key("link", link.ID), link)
	snapRev, err := sp.AssembleSnapshot(ctx, scopedRoot.ID, now)
	require.NoError(t, err)
	assert.False(t, snapRev.Snapshot.IsIdentityLinkEffective(link.ID))

	rule.RequiredAuthorityScope = "unapproved"
	putRec(registry.Key(registry.KeyKindMode, rule.ModeID), rule)
	_, err = sp.AssembleSnapshot(ctx, scopedRoot.ID, now)
	require.ErrorIs(t, err, ledger.ErrDeploymentMismatch)
}

func TestStateProviderHistoricalSnapshotAndFindInactiveBlock(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()
	f := makeTestFixtureSet(t, "hist")

	var hashes [5]string
	for n := 0; n <= 4; n++ {
		hashes[n] = registry.Digest([]byte{byte('b'), byte(n)})
		parent := ""
		if n > 0 {
			parent = hashes[n-1]
		}
		_, err := pool.Exec(ctx, `INSERT INTO fabric_block(deployment, block_no, hash, parent, data) VALUES($1,$2,$3,$4,$5)`,
			f.dep.DeploymentID, n, hashes[n], parent, []byte("raw"))
		require.NoError(t, err)
	}
	_, err := pool.Exec(ctx, `INSERT INTO fabric_head(deployment, block_no, hash) VALUES($1, 4, $2)`, f.dep.DeploymentID, hashes[4])
	require.NoError(t, err)

	putVer := func(blk int64, txIdx int, txID, key string, v any) {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO fabric_version(deployment, key, block_no, tx_index, tx_id, value)
			VALUES($1,$2,$3,$4,$5,$6)`, f.dep.DeploymentID, key, blk, txIdx, txID, raw)
		require.NoError(t, err)
	}

	putVer(1, 0, "tx-boot", registry.BootstrapKey, f.dep.Bootstrap)
	putVer(1, 1, "tx-domA", registry.Key("domain", "A"), f.domA)
	putVer(1, 2, "tx-domC", registry.Key("domain", "C"), f.domC)
	putVer(1, 3, "tx-certA", registry.Key("certification", f.certA.ID), f.certA)
	putVer(1, 4, "tx-certC", registry.Key("certification", f.certC.ID), f.certC)
	idx := 5
	for _, rule := range f.dep.Bootstrap.AuthModeRules {
		putVer(1, idx, "tx-mode", registry.Key(registry.KeyKindMode, rule.ModeID), rule)
		idx++
	}
	for _, id := range f.ids {
		putVer(1, idx, "tx-id", registry.Key("identity", id.ID), id)
		idx++
	}
	for _, cred := range f.creds {
		putVer(1, idx, "tx-cred", registry.Key("credential", cred.ID), cred)
		idx++
	}
	putVer(1, idx, "tx-task", registry.Key("task", f.task.ID), f.task)
	putVer(2, 0, "tx-g0", registry.Key("grant", f.g0.ID), f.g0)
	putVer(2, 1, "tx-g1-active", registry.Key("grant", f.g1.ID), f.g1)

	g1Rev := f.g1
	g1Rev.Status = registry.Revoked
	g1Rev.Revision = 2
	revokeTxID := registry.Digest([]byte("tx-g1-revoke"))
	putVer(4, 0, revokeTxID, registry.Key("grant", f.g1.ID), g1Rev)

	sp := NewStateProvider(pool, f.dep, nil)
	now := time.Now().UTC()

	hist2, err := sp.AssembleHistoricalSnapshot(ctx, f.g1.ID, 2, now)
	require.NoError(t, err)
	require.NotNil(t, hist2.Fabric)
	assert.Nil(t, hist2.Fabric.Probe)
	assert.Equal(t, int64(2), hist2.Fabric.BlockNumber)
	assert.Equal(t, hashes[2], hist2.Fabric.BlockHash)
	assert.Equal(t, registry.Active, hist2.Snapshot.Grants[f.g1.ID].Status)

	hist4, err := sp.AssembleHistoricalSnapshot(ctx, f.g1.ID, 4, now)
	require.NoError(t, err)
	require.NotNil(t, hist4.Fabric)
	assert.Equal(t, int64(4), hist4.Fabric.BlockNumber)
	assert.Equal(t, registry.Revoked, hist4.Snapshot.Grants[f.g1.ID].Status)

	_, err = sp.AssembleHistoricalSnapshot(ctx, f.g1.ID, 0, now)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
	_, err = sp.AssembleHistoricalSnapshot(ctx, f.g1.ID, 5, now)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))

	blk, txID, found, err := sp.FindInactiveBlock(ctx, "grant", f.g1.ID, 1)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, int64(4), blk)
	assert.Equal(t, revokeTxID, txID)

	_, _, found, err = sp.FindInactiveBlock(ctx, "grant", f.g1.ID, 5)
	require.NoError(t, err)
	assert.False(t, found)

	_, err = pool.Exec(ctx, "DELETE FROM fabric_block WHERE deployment=$1 AND block_no=3", f.dep.DeploymentID)
	require.NoError(t, err)
	_, err = sp.AssembleHistoricalSnapshot(ctx, f.g1.ID, 4, now)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
}

func TestStateProviderFailClosedOnCorruptOrBrokenLinks(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()
	f := makeTestFixtureSet(t, "link-fail-closed")
	seedViewState(t, pool, f, 12, registry.Digest([]byte("block-12")))

	sp := NewStateProvider(pool, f.dep, nil)
	baseMono := time.Now()
	sp.SetStaticProbe(&ledger.ProbeLease{
		TxID:       registry.Digest([]byte("probe-tx-link")),
		ProbeBlock: 12,
		SentAt:     baseMono,
		Deadline:   baseMono.Add(30 * time.Second),
	})
	sp.SetMonoClock(func() time.Time { return baseMono })

	badLinkKey := registry.Key(registry.KeyKindLink, "urn:grad:link:corrupt")
	_, err := pool.Exec(ctx, `INSERT INTO fabric_current(deployment, key, value) VALUES($1,$2,$3)`,
		f.dep.DeploymentID, badLinkKey, []byte(`{"id":"corrupt",`))
	require.NoError(t, err)

	_, err = sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))

	missingDomLink, err := json.Marshal(registry.IdentityLink{
		Bound:         registry.Bound{DeploymentID: f.dep.DeploymentID},
		ID:            "urn:grad:link:dangling",
		SourceDomain:  "A",
		SourceSubject: f.ids["U"].ID,
		TargetDomain:  "NO_SUCH_DOMAIN",
		TargetSubject: f.ids["B1"].ID,
		Version:       registry.Version{Status: registry.Active, Revision: 1},
	})
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `UPDATE fabric_current SET value=$3 WHERE deployment=$1 AND key=$2`,
		f.dep.DeploymentID, badLinkKey, missingDomLink)
	require.NoError(t, err)

	_, err = sp.AssembleSnapshot(ctx, f.g1.ID, time.Now().UTC())
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
	assert.True(t, registry.HasCode(err, registry.ErrCodeMissingDependency))
}

func TestOnlineLeaseUsesEstablishedProbeIdentity(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()
	fixture := makeTestFixtureSet(t, "lease-identity")
	point := Point{Number: 2, Hash: registry.Digest([]byte("probe block"))}
	_, err := pool.Exec(ctx, `INSERT INTO fabric_block(deployment, block_no, hash, parent, data) VALUES($1,$2,$3,$4,$5)`,
		fixture.dep.DeploymentID, point.Number, point.Hash, registry.Digest([]byte("parent")), []byte("raw"))
	require.NoError(t, err)
	identity := registry.Management{MSPID: "CMsp", CertificateSHA256: registry.Digest([]byte("connected probe sender"))}
	probe := registry.Probe{TxID: registry.Digest([]byte("lease transaction")), Identity: identity}
	raw, err := json.Marshal(probe)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO fabric_version(deployment, key, block_no, tx_index, tx_id, value) VALUES($1,$2,$3,0,$4,$5)`,
		fixture.dep.DeploymentID, registry.ProbeKey(identity), point.Number, probe.TxID, raw)
	require.NoError(t, err)
	started := time.Now()
	runtime := Online{
		View:          View{DB: pool, Deployment: fixture.dep},
		started:       started,
		probeIdentity: identity,
		TimeLimit:     time.Minute,
		ready:         true,
		attempts:      map[string]time.Time{probe.TxID: started},
	}
	// Lease reads remain independent of the connection's enrollment files.
	err = postgres.RunRepeatableReadTx(ctx, pool, func(tx postgres.Tx) error {
		lease, _, err := runtime.lease(ctx, tx, point)
		if err != nil {
			return err
		}
		assert.Equal(t, probe.TxID, lease.TxID)
		assert.Equal(t, identity, lease.Identity)
		assert.Equal(t, point, lease.View)
		return nil
	})
	require.NoError(t, err)

	seedViewState(t, pool, fixture, int64(point.Number), point.Hash)
	provider := NewStateProvider(pool, fixture.dep, &runtime)
	registryKinds := []string{registry.KeyKindDomain, registry.KeyKindIdentity, registry.KeyKindCertification}
	read, err := provider.ReadCurrentRegistryKinds(ctx, registryKinds...)
	require.NoError(t, err)
	assert.Equal(t, point.Number, read.Number)
	assert.Equal(t, point.Hash, read.Hash)
	assert.Contains(t, read.Records, registry.Key(registry.KeyKindDomain, "C"))

	firstCheck := true
	provider.SetMonoClock(func() time.Time {
		if firstCheck {
			firstCheck = false
			return started.Add(time.Second)
		}
		return started.Add(runtime.TimeLimit)
	})
	_, err = provider.ReadCurrentRegistryKinds(ctx, registryKinds...)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateStale))
	_, err = runtime.View.ReadAppliedRegistryKinds(ctx, registryKinds...)
	require.NoError(t, err)
}

func TestViewFirstVersionCommitAndAppliedVersionValue(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()
	f := makeTestFixtureSet(t, "version-helpers")

	var hashes [4]string
	for n := 0; n <= 3; n++ {
		hashes[n] = registry.Digest([]byte{byte('v'), byte(n)})
		parent := ""
		if n > 0 {
			parent = hashes[n-1]
		}
		_, err := pool.Exec(ctx, `INSERT INTO fabric_block(deployment, block_no, hash, parent, data) VALUES($1,$2,$3,$4,$5)`,
			f.dep.DeploymentID, n, hashes[n], parent, []byte("raw"))
		require.NoError(t, err)
	}

	certKey := registry.Key("certification", f.certA.ID)
	grantKey := registry.Key("grant", f.g1.ID)
	certTx1 := registry.Digest([]byte("tx-cert-1"))
	certTx2 := registry.Digest([]byte("tx-cert-2"))
	grantTx := registry.Digest([]byte("tx-grant-1"))

	certRaw, err := json.Marshal(f.certA)
	require.NoError(t, err)
	grantRaw, err := json.Marshal(f.g1)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `INSERT INTO fabric_version(deployment, key, block_no, tx_index, tx_id, value) VALUES($1,$2,1,0,$3,NULL)`,
		f.dep.DeploymentID, certKey, registry.Digest([]byte("tx-null")))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO fabric_version(deployment, key, block_no, tx_index, tx_id, value) VALUES($1,$2,2,1,$3,$4)`,
		f.dep.DeploymentID, certKey, certTx1, certRaw)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO fabric_version(deployment, key, block_no, tx_index, tx_id, value) VALUES($1,$2,3,0,$3,$4)`,
		f.dep.DeploymentID, certKey, certTx2, certRaw)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO fabric_version(deployment, key, block_no, tx_index, tx_id, value) VALUES($1,$2,3,2,$3,$4)`,
		f.dep.DeploymentID, grantKey, grantTx, grantRaw)
	require.NoError(t, err)

	v := View{DB: pool, Deployment: f.dep}

	txID, blk, found, err := v.FirstVersionCommit(ctx, certKey, 0)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, certTx1, txID)
	assert.Equal(t, int64(2), blk)

	_, _, found, err = v.FirstVersionCommit(ctx, certKey, 1)
	require.NoError(t, err)
	assert.False(t, found)

	txID, blk, found, err = v.FirstVersionCommit(ctx, certKey, 2)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, certTx1, txID)
	assert.Equal(t, int64(2), blk)

	_, _, found, err = v.FirstVersionCommit(ctx, registry.Key("certification", "missing"), 0)
	require.NoError(t, err)
	assert.False(t, found)

	gotRaw, found, err := v.AppliedVersionValue(ctx, grantKey, grantTx, 3, hashes[3], 2)
	require.NoError(t, err)
	assert.True(t, found)
	assert.JSONEq(t, string(grantRaw), string(gotRaw))

	_, found, err = v.AppliedVersionValue(ctx, grantKey, grantTx, 3, hashes[2], 2)
	require.NoError(t, err)
	assert.False(t, found)

	_, found, err = v.AppliedVersionValue(ctx, grantKey, grantTx, 3, hashes[3], 1)
	require.NoError(t, err)
	assert.False(t, found)

	_, found, err = v.AppliedVersionValue(ctx, grantKey, certTx1, 3, hashes[3], 2)
	require.NoError(t, err)
	assert.False(t, found)
}

func TestFabricAndCentralAssembleSnapshotEquivalenceAndCorruptInactiveBlock(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()
	f := makeTestFixtureSet(t, "fabric-central-parity")

	// Add an active IdentityLink plus an unrelated domain Z to verify identical link loading and pruning.
	link := registry.IdentityLink{
		Bound:           registry.Bound{DeploymentID: f.dep.DeploymentID},
		ID:              "urn:grad:link:u-a-b",
		SourceDomain:    "A",
		SourceSubject:   f.ids["U"].ID,
		TargetDomain:    "B",
		TargetSubject:   f.ids["B1"].ID,
		EffectiveActive: true,
		Version:         registry.Version{Status: registry.Active, Revision: 1},
	}
	domZ := registry.Domain{
		Bound:         registry.Bound{DeploymentID: f.dep.DeploymentID},
		ID:            "Z",
		DID:           "did:web:z.local",
		Certification: "urn:grad:cert:Z",
		Version:       registry.Version{Status: registry.Active, Revision: 1},
	}
	certZ := registry.Certification{
		Bound:   registry.Bound{DeploymentID: f.dep.DeploymentID},
		ID:      "urn:grad:cert:Z",
		Domain:  "Z",
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}

	seedViewState(t, pool, f, 10, registry.Digest([]byte("parity-blk-10")))
	putCurrent := func(k string, v any) {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, `INSERT INTO fabric_current(deployment, key, value) VALUES($1,$2,$3) ON CONFLICT (deployment, key) DO UPDATE SET value=EXCLUDED.value`,
			f.dep.DeploymentID, k, raw)
		require.NoError(t, err)
	}
	putCurrent(registry.Key(registry.KeyKindLink, link.ID), link)
	putCurrent(registry.Key(registry.KeyKindDomain, domZ.ID), domZ)
	putCurrent(registry.Key(registry.KeyKindCertification, certZ.ID), certZ)

	now := time.Unix(1770000100, 0).UTC()
	sp := NewStateProvider(pool, f.dep, nil)
	baseMono := time.Now()
	sp.SetStaticProbe(&ledger.ProbeLease{
		TxID:       registry.Digest([]byte("probe-parity")),
		ProbeBlock: 10,
		SentAt:     baseMono,
		Deadline:   baseMono.Add(30 * time.Second),
	})
	sp.SetMonoClock(func() time.Time { return baseMono })

	fabricSnap, err := sp.AssembleSnapshot(ctx, f.g1.ID, now)
	require.NoError(t, err)

	// Build full centralized input containing all identical records including unrelated domain Z.
	centralInput := &protocol.SnapshotView{
		DeploymentID:  f.dep.DeploymentID,
		ResourceOwner: f.dep.Bootstrap.ResourceOwner,
		Root:          f.dep.Bootstrap.Root,
		AuthModeRules: make(map[string]registry.AuthModeRule),
		Domains: map[string]registry.Domain{
			f.domA.ID: f.domA, f.domB.ID: f.domB, f.domC.ID: f.domC, domZ.ID: domZ,
		},
		Certifications: map[string]registry.Certification{
			f.certA.ID: f.certA, f.certB.ID: f.certB, f.certC.ID: f.certC, certZ.ID: certZ,
		},
		Identities:  map[string]registry.Identity{},
		Credentials: map[string]registry.Credential{},
		Tasks:       map[string]registry.Task{f.task.ID: f.task},
		Grants:      map[string]registry.Grant{f.g0.ID: f.g0, f.g1.ID: f.g1},
		Links:       map[string]registry.IdentityLink{link.ID: link},
	}
	for _, rule := range f.dep.Bootstrap.AuthModeRules {
		centralInput.AuthModeRules[rule.ModeID] = rule
	}
	for _, id := range f.ids {
		centralInput.Identities[id.ID] = id
	}
	for _, cred := range f.creds {
		centralInput.Credentials[cred.ID] = cred
	}
	centralSrc, err := central.Initialize(ctx, pool, centralInput)
	require.NoError(t, err)

	centralSnap, err := centralSrc.AssembleSnapshot(ctx, f.g1.ID, now)
	require.NoError(t, err)

	// Both backends must produce identical dependency closures (same domains, certs, identities, creds, tasks, grants, links; domain Z pruned).
	assert.Equal(t, fabricSnap.Snapshot.AuthModeRules, centralSnap.Snapshot.AuthModeRules)
	assert.Equal(t, fabricSnap.Snapshot.Domains, centralSnap.Snapshot.Domains)
	assert.Equal(t, fabricSnap.Snapshot.Certifications, centralSnap.Snapshot.Certifications)
	assert.Equal(t, fabricSnap.Snapshot.Identities, centralSnap.Snapshot.Identities)
	assert.Equal(t, fabricSnap.Snapshot.Credentials, centralSnap.Snapshot.Credentials)
	assert.Equal(t, fabricSnap.Snapshot.Tasks, centralSnap.Snapshot.Tasks)
	assert.Equal(t, fabricSnap.Snapshot.Grants, centralSnap.Snapshot.Grants)
	assert.Equal(t, fabricSnap.Snapshot.Links, centralSnap.Snapshot.Links)
	assert.NotContains(t, fabricSnap.Snapshot.Domains, "Z")
	assert.Contains(t, fabricSnap.Snapshot.Links, link.ID)

	// FindInactiveBlock must fail closed when a non-empty fabric_version payload is corrupt JSON.
	corruptKey := registry.Key(registry.KeyKindGrant, "corrupt-history-grant")
	_, err = pool.Exec(ctx, `INSERT INTO fabric_block(deployment, block_no, hash, parent, data) VALUES($1,10,$2,$3,$4) ON CONFLICT DO NOTHING`,
		f.dep.DeploymentID, registry.Digest([]byte("parity-blk-10")), registry.Digest([]byte("parity-blk-9")), []byte("raw"))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO fabric_version(deployment, key, block_no, tx_index, tx_id, value) VALUES($1,$2,10,0,$3,$4)`,
		f.dep.DeploymentID, corruptKey, registry.Digest([]byte("tx-corrupt")), []byte(`{"status":`))
	require.NoError(t, err)
	_, _, _, err = sp.FindInactiveBlock(ctx, registry.KeyKindGrant, "corrupt-history-grant", 1)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateUnavailable))
}
