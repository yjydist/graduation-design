//go:build fabriclive

package document_test

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/delegation"
	"grad/framework/identity"
	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestDocumentAccessOnFabric(t *testing.T) {
	dir := os.Getenv("FABRIC_DOCUMENT_INSTANCE")
	if dir == "" {
		t.Skip("set FABRIC_DOCUMENT_INSTANCE to a fresh isolated Fabric network")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	inst, err := fabric.OpenInstance(dir)
	require.NoError(t, err)
	dep, err := provision.Deploy(ctx, inst, provision.DeployOptions{
		RootDID: rootDID, ResourceOwner: serviceDID, ResourceRole: "c:User5",
		TaskCreators: []provision.TaskCreatorEnrollment{{Domain: clientDomain, Subject: principalDID, Role: "a:User5"}},
	})
	require.NoError(t, err)
	root, err := provision.LoadECPrivateKeyPEM(inst.PrivatePath("app", "T.key.pem"))
	require.NoError(t, err)
	pool, err := inst.Database(ctx)
	require.NoError(t, err)
	defer pool.Close()
	f := buildFixture(t, dep.Bootstrap, root, func(role string) registry.Management {
		m, _, err := inst.Role(role)
		require.NoError(t, err)
		return m
	})
	journal := fabric.NewJournal(inst, pool, dep.DeploymentID)
	registryStore := postgres.NewRegistryStore(pool)
	register := identity.NewRegistrationCoordinator(registryStore)
	for _, domain := range f.domains {
		input := registry.DomainBootstrap{Domain: domain.record, Identity: domain.domain.record, Issuers: []registry.Identity{domain.issuer.record}}
		input.Domain.Certification = ""
		writeAndConfirm(t, ctx, journal, "domain-"+domain.record.ID, "t:User1", "BootstrapDomain", input)
		writeAndConfirm(t, ctx, journal, "certify-"+domain.record.ID, "t:User1", "CertifyDomain", registry.Certify{
			Certification: domain.cert, ExpectedRevision: 1,
		})
	}
	for _, subject := range []struct {
		actor  signingIdentity
		role   string
		domain domainFixture
	}{
		{f.principal, "a:User5", f.domains[0]},
		{f.agent, "a:User6", f.domains[0]},
		{f.service, "c:User5", f.domains[1]},
	} {
		registerAndIssue(t, ctx, inst, journal, register, f, subject.actor, subject.role, subject.domain)
	}
	writeAndConfirm(t, ctx, journal, "task-"+f.task.ID, "a:User5", "RegisterTask", f.task)
	require.NoError(t, inst.SyncCommittedRegistry(ctx, pool, dep))
	state, stop, err := inst.StartStateProvider(ctx, pool, dep, "c:User6", "")
	require.NoError(t, err)
	defer stop()

	delegator, err := delegation.New(delegation.Config{
		DeploymentID: dep.DeploymentID, State: state, Materials: registryStore, DIDs: f.dids,
		Initiation: func(ctx context.Context, claims protocol.GrantClaims, now time.Time) (*protocol.SnapshotView, error) {
			return fixedGrantDependencies(ctx, pool, dep, f, claims, now)
		},
		Write: func(ctx context.Context, key string, caller registry.Management, method string, input json.RawMessage) (*ledger.OperationReceipt, error) {
			role := "c:User5"
			if caller == f.principal.record.Management {
				role = "a:User5"
			}
			op, err := journal.Write(ctx, key, role, method, input)
			if err != nil {
				return nil, err
			}
			if err := inst.SyncCommittedRegistry(ctx, pool, dep); err != nil {
				return nil, err
			}
			return op.Receipt(), nil
		},
	})
	require.NoError(t, err)
	for _, grant := range []struct {
		record registry.Grant
		proof  protocol.DelegationEvidence
		issuer registry.Management
	}{
		{f.rootGrant, f.rootProof, f.service.record.Management},
		{f.leafGrant, f.leafProof, f.principal.record.Management},
	} {
		registered, err := delegator.Submit(ctx, delegation.Submission{Key: "grant-" + grant.record.ID, Caller: grant.issuer, Evidence: grant.proof})
		require.NoError(t, err)
		require.True(t, registered.Receipt.Confirmed())
		require.Equal(t, grant.record, registered.Record)
		_, err = delegator.Receive(ctx, grant.record.Grantee, grant.proof)
		require.NoError(t, err)
	}
	f.leafProof, err = delegator.Delivery(ctx, agentDID, f.leafGrant.ID, true)
	require.NoError(t, err)
	intents, err := postgres.NewWalletIntentStore(pool, dep.DeploymentID)
	require.NoError(t, err)
	r := openRuntime(t, pool, state, f, intents, nil)
	assertAccessAndBoundaries(t, r, f)

	before := r.catalog.Executions()
	revoke := writeAndConfirm(t, ctx, journal, "revoke-"+f.rootGrant.ID, "c:User5", "RevokeGrant", registry.Mutation{
		Bound: f.rootGrant.Bound, ID: f.rootGrant.ID, ExpectedRevision: 1, ExpectedDigest: f.rootGrant.Digest,
	})
	require.NoError(t, inst.SyncCommittedRegistry(ctx, pool, dep))
	current, err := state.AssembleSnapshot(ctx, f.leafGrant.ID, time.Now().UTC())
	require.NoError(t, err)
	require.NotNil(t, current.Fabric)
	require.GreaterOrEqual(t, current.Fabric.BlockNumber, int64(revoke.Commit.Number))
	scope := boundScope(t, r.wallet, f, "ancestor-revoked")
	_, err = scope.InvokeAction(ctx, readAction(t, "guide", 1))
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeAncestorInactive), "%v", err)
	assert.Equal(t, before, r.catalog.Executions())
	observed, err := r.gateway.ObservePrechecks(ctx, r.transport.requestID)
	require.NoError(t, err)
	require.Len(t, observed, 1)
	require.Equal(t, f.rootGrant.ID, observed[0].FailedGrantID)
	require.Equal(t, r.transport.challengeID, observed[0].ChallengeID)
	require.NotNil(t, observed[0].Fabric)
	require.GreaterOrEqual(t, observed[0].Fabric.BlockNumber, int64(revoke.Commit.Number))
	require.NotEmpty(t, observed[0].Fabric.BlockHash)
	probe := observed[0].Fabric.Probe
	require.NotNil(t, probe)
	require.NotEmpty(t, probe.TxID)
	require.Less(t, probe.CheckedMonoNs, probe.DeadlineMonoNs)
}

func writeAndConfirm(t *testing.T, ctx context.Context, journal fabric.Journal, key, role, method string, value any) *ledger.OperationReceipt {
	t.Helper()
	raw, err := protocol.MarshalJCS(value)
	require.NoError(t, err)
	op, err := journal.Write(ctx, key, role, method, raw)
	require.NoError(t, err)
	receipt := op.Receipt()
	require.True(t, receipt.Confirmed(), "%s %v", method, receipt)
	return receipt
}

func registerAndIssue(t *testing.T, ctx context.Context, inst *fabric.Instance, journal fabric.Journal, rc *identity.RegistrationCoordinator, f *documentFixture, actor signingIdentity, role string, domain domainFixture) {
	t.Helper()
	person := actor.record
	_, directory, err := inst.Role(role)
	require.NoError(t, err)
	certs, err := filepath.Glob(filepath.Join(directory, "signcerts", "*.pem"))
	require.NoError(t, err)
	require.Len(t, certs, 1)
	certPEM, err := os.ReadFile(certs[0])
	require.NoError(t, err)
	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	keys, err := filepath.Glob(filepath.Join(directory, "keystore", "*"))
	require.NoError(t, err)
	require.Len(t, keys, 1)
	managementKey, err := provision.LoadECPrivateKeyPEM(keys[0])
	require.NoError(t, err)
	now := time.Now().Unix()
	challenge, _, err := rc.IssueRegistrationChallenge(ctx, f.bootstrap.DeploymentFields, identity.IssueChallengeRequest{
		DomainID: person.Domain, SubjectID: person.ID, AppKeyID: person.KeyID, AppKeyVersion: person.KeyVersion,
		AppPublicKey: person.PublicKey, DIDDocumentDigest: person.DocumentDigest, AccountCommitment: person.AccountCommitment,
		MSPID: person.Management.MSPID, CertificateSHA256: person.Management.CertificateSHA256, IssuedAt: now,
	})
	require.NoError(t, err)
	proof, err := protocol.SignManagementDualProofBundle(f.bootstrap.DeploymentFields, *challenge, cert.Raw, managementKey, actor.key)
	require.NoError(t, err)
	err = rc.AcceptRegistrationBundle(ctx, "register-"+person.ID, domain.record.Registrar, proof, person.Management.MSPID,
		[]*x509.Certificate{cert}, f.docs[person.ID], now,
		func(ctx context.Context, operationID string) (*ledger.OperationReceipt, error) {
			raw, err := protocol.MarshalJCS(person)
			if err != nil {
				return nil, err
			}
			op, err := journal.Write(ctx, operationID, domain.registrarRole, "RegisterIdentity", raw)
			if err != nil {
				return nil, err
			}
			return op.Receipt(), nil
		})
	require.NoError(t, err)
	credential := f.state.Credentials[actor.cred.Claims.ID]
	writeAndConfirm(t, ctx, journal, "credential-"+credential.ID, domain.issuerRole, "RegisterCredential", credential)
}

// fixedGrantDependencies compares the locally held signed anchors to one
// committed view before the delegation service adds the candidate grant.
func fixedGrantDependencies(ctx context.Context, pool *postgres.Database, dep *fabric.Deployment, f *documentFixture, claims protocol.GrantClaims, now time.Time) (*protocol.SnapshotView, error) {
	trusted := *f.state
	trusted.Now = now
	trusted.Grants = make(map[string]registry.Grant)
	out := make(map[string]any)
	recordSet(out, registry.KeyKindMode, trusted.AuthModeRules)
	recordSet(out, registry.KeyKindDomain, trusted.Domains)
	recordSet(out, registry.KeyKindIdentity, trusted.Identities)
	recordSet(out, registry.KeyKindCertification, trusted.Certifications)
	recordSet(out, registry.KeyKindCredential, trusted.Credentials)
	recordSet(out, registry.KeyKindTask, trusted.Tasks)
	if claims.ParentID != nil {
		parent := f.state.Grants[*claims.ParentID]
		trusted.Grants[parent.ID] = parent
		recordSet(out, registry.KeyKindGrant, trusted.Grants)
	}
	keys := make([]string, 0, len(out))
	for key := range out {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	view, err := fabric.ReadAppliedRegistry(ctx, pool, dep, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		expected, err := protocol.MarshalJCS(out[key])
		if err != nil {
			return nil, err
		}
		committed, err := protocol.CanonicalizeJSON(view.Records[key])
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(expected, committed) {
			return nil, fmt.Errorf("committed record %q differs from its signed anchor", key)
		}
	}
	trusted.Height = view.Number
	return &trusted, nil
}

func recordSet[T any](dst map[string]any, kind string, records map[string]T) {
	for id, record := range records {
		dst[registry.Key(kind, id)] = record
	}
}
