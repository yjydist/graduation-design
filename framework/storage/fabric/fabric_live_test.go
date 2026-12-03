//go:build fabriclive

package fabric_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/asn1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hyperledger/fabric-gateway/pkg/client"
	"github.com/hyperledger/fabric-gateway/pkg/identity"
	cb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	ab "github.com/hyperledger/fabric-protos-go-apiv2/orderer"
	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	grpcpeer "google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	liveSubjectU = "did:web:a.local:u"
	liveSubjectC = "did:web:c.local:resource"
)

func liveRoles() map[string]fabric.RoleSpec {
	return map[string]fabric.RoleSpec{
		"init":       {Org: "a", User: "User1"},
		"T":          {Org: "t", User: "User1"},
		"domainA":    {Org: "a", User: "User2"},
		"registrarA": {Org: "a", User: "User3"},
		"IA":         {Org: "a", User: "User4"},
		"U":          {Org: "a", User: "User5"},
		"A1":         {Org: "a", User: "User6"},
		"alt":        {Org: "a", User: "User7"},
		"wrongA":     {Org: "a", User: "User8"},
		"domainC":    {Org: "c", User: "User2"},
		"registrarC": {Org: "c", User: "User3"},
		"IC":         {Org: "c", User: "User4"},
		"C":          {Org: "c", User: "User5"},
		"probe1":     {Org: "c", User: "User6"},
		"probe2":     {Org: "c", User: "User7"},
		"read":       {Org: "c", User: "User8"},
		"rogue":      {Org: "x", User: "User1"},
	}
}

func liveRandomID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

type liveFixtures struct {
	Domains        map[string]registry.DomainBootstrap
	Certifications map[string]registry.Certify
	Identities     map[string]registry.Identity
	Credentials    map[string]registry.Credential
	Task           registry.Task
	G0             registry.Grant
	G1             registry.Grant
}

type liveHarness struct {
	t   *testing.T
	ctx context.Context
	i   *fabric.Instance
	d   *fabric.Deployment
	j   fabric.Journal
	v   fabric.View
	p   *fabric.PeerClient
	f   *liveFixtures
	id  string
}

func openLiveHarness(t *testing.T) *liveHarness {
	t.Helper()
	dir := os.Getenv("FABRIC_INSTANCE")
	if dir == "" {
		t.Skip("set FABRIC_INSTANCE to a running Fabric instance directory")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)

	inst, err := fabric.OpenInstance(dir, fabric.WithRoles(liveRoles()), fabric.WithReadRole("c", "read"))
	require.NoError(t, err)
	dep, err := provision.Deploy(ctx, inst, provision.DeployOptions{
		ResourceOwner: liveSubjectC,
		TaskCreators:  []provision.TaskCreatorEnrollment{{Domain: "A", Subject: liveSubjectU, Role: "U"}},
	})
	require.NoError(t, err)
	db, err := inst.Database(ctx)
	require.NoError(t, err)
	t.Cleanup(db.Close)
	require.NoError(t, postgres.Up(ctx, db))
	p, err := inst.ReadPeer()
	require.NoError(t, err)
	t.Cleanup(p.Close)

	h := &liveHarness{
		t:   t,
		ctx: ctx,
		i:   inst,
		d:   dep,
		j:   fabric.NewJournal(inst, db, dep.DeploymentID),
		v:   fabric.View{DB: db, Deployment: dep},
		p:   p,
		id:  "live-" + liveRandomID()[:12],
	}
	h.seedMinimalFixtures()
	return h
}

func mustJSON(v any) []byte {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func livePublicKey(t *testing.T) string {
	t.Helper()
	k, err := protocol.GenerateP256Key()
	require.NoError(t, err)
	hexPub, err := protocol.FormatAppPublicKey(&k.PublicKey)
	require.NoError(t, err)
	return hexPub
}

func (h *liveHarness) seedMinimalFixtures() {
	h.t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	iv := registry.Interval{NBF: now.Add(-time.Hour).Unix(), EXP: now.Add(24 * time.Hour).Unix()}
	bound := registry.Bound{DeploymentID: h.d.DeploymentID}

	roleMgmt := func(role string) registry.Management {
		m, _, err := h.i.Role(role)
		require.NoError(h.t, err)
		return m
	}
	mkID := func(did, dom, kind, role string) registry.Identity {
		pub := livePublicKey(h.t)
		return registry.Identity{
			Bound:             bound,
			ID:                did,
			Domain:            dom,
			Kind:              kind,
			Management:        roleMgmt(role),
			DocumentDigest:    registry.Digest([]byte("doc:" + did)),
			KeyID:             did + "#key-1",
			KeyVersion:        1,
			PublicKey:         pub,
			AccountCommitment: registry.Digest([]byte("acct:" + did)),
		}
	}

	f := &liveFixtures{
		Domains:        map[string]registry.DomainBootstrap{},
		Certifications: map[string]registry.Certify{},
		Identities:     map[string]registry.Identity{},
		Credentials:    map[string]registry.Credential{},
	}

	ensure := func(key, role, method string, val any) {
		op, err := h.j.Write(h.ctx, "live-seed/"+key, role, method, mustJSON(val))
		require.NoError(h.t, err)
		if op.Status == "CONFIRMED" && op.Commit != nil && op.Commit.Code == "VALID" {
			require.NoError(h.t, h.i.AwaitEndorsers(h.ctx, *op.Commit))
			return
		}
		if op.FailureCode != nil && *op.FailureCode == registry.ErrCodeIDAlreadyUsed {
			return
		}
		h.t.Fatalf("seed %s failed: status=%s code=%v obs=%s", key, op.Status, op.FailureCode, op.Observation)
	}

	domIssuerScope := map[string]registry.IssuerScope{}
	domInterval := map[string]registry.Interval{}
	for _, dom := range []struct {
		id, did, admin, reg, issuer, issuerDID string
	}{
		{"A", "did:web:a.local", "domainA", "registrarA", "IA", "did:web:a.local:ia"},
		{"C", "did:web:c.local", "domainC", "registrarC", "IC", "did:web:c.local:ic"},
	} {
		domID := mkID(dom.did, dom.id, registry.EntityDomain, dom.admin)
		issID := mkID(dom.issuerDID, dom.id, registry.EntityIssuer, dom.issuer)
		db := registry.DomainBootstrap{
			Domain: registry.Domain{
				Bound:     bound,
				ID:        dom.id,
				DID:       dom.did,
				Admin:     roleMgmt(dom.admin),
				Registrar: roleMgmt(dom.reg),
			},
			Identity: domID,
			Issuers:  []registry.Identity{issID},
		}
		f.Domains[dom.id] = db
		curDom, dErr := fabric.ReadLedgerRecord[registry.Domain](h.ctx, h.p, "domain", dom.id)
		if fabric.IsMissingRecord(dErr) {
			ensure("domain-"+dom.id, "T", "BootstrapDomain", db)
			curDom, dErr = fabric.ReadLedgerRecord[registry.Domain](h.ctx, h.p, "domain", dom.id)
		}
		require.NoError(h.t, dErr)

		cert := registry.Certify{
			Certification: registry.Certification{
				Bound:          bound,
				ID:             "live-cert-" + dom.id,
				Domain:         dom.id,
				RootKeyVersion: 1,
				Digest:         registry.Digest([]byte("live-cert-" + dom.id)),
				Scopes: []registry.IssuerScope{{
					ID:              dom.issuerDID,
					AppKeyVersion:   1,
					CredentialTypes: []string{"EnterpriseIdentityCredential"},
					ClaimNames:      []string{"domain", "role"},
				}},
				Interval: iv,
			},
			ExpectedRevision: curDom.Revision,
		}
		f.Certifications[dom.id] = cert
		if curDom.Certification == "" {
			ensure("cert-"+dom.id, "T", "CertifyDomain", cert)
			curDom, dErr = fabric.ReadLedgerRecord[registry.Domain](h.ctx, h.p, "domain", dom.id)
			require.NoError(h.t, dErr)
		}
		storedCert, cErr := fabric.ReadLedgerRecord[registry.Certification](h.ctx, h.p, "certification", curDom.Certification)
		require.NoError(h.t, cErr)
		require.NotEmpty(h.t, storedCert.Scopes)
		domIssuerScope[dom.id] = storedCert.Scopes[0]
		domInterval[dom.id] = storedCert.Interval
	}

	sharedIV := iv
	for _, div := range domInterval {
		if div.NBF > sharedIV.NBF {
			sharedIV.NBF = div.NBF
		}
		if div.EXP < sharedIV.EXP {
			sharedIV.EXP = div.EXP
		}
	}

	for _, entry := range []struct {
		role, did, dom, kind, reg, issuer string
	}{
		{"U", liveSubjectU, "A", registry.EntityUser, "registrarA", "IA"},
		{"A1", "did:web:a.local:a1", "A", registry.EntityAgent, "registrarA", "IA"},
		{"alt", "did:web:a.local:other", "A", registry.EntityUser, "registrarA", "IA"},
		{"C", liveSubjectC, "C", registry.EntityService, "registrarC", "IC"},
	} {
		storedID, idErr := fabric.ReadLedgerRecord[registry.Identity](h.ctx, h.p, "identity", entry.did)
		if fabric.IsMissingRecord(idErr) {
			id := mkID(entry.did, entry.dom, entry.kind, entry.role)
			ensure("id-"+entry.role, entry.reg, "RegisterIdentity", id)
			storedID, idErr = fabric.ReadLedgerRecord[registry.Identity](h.ctx, h.p, "identity", entry.did)
		}
		require.NoError(h.t, idErr)
		f.Identities[entry.role] = storedID

		credID := "live-cred-" + entry.role
		storedCred, cErr := fabric.ReadLedgerRecord[registry.Credential](h.ctx, h.p, "credential", credID)
		if fabric.IsMissingRecord(cErr) {
			scope := domIssuerScope[entry.dom]
			credType := "EnterpriseIdentityCredential"
			if len(scope.CredentialTypes) > 0 {
				credType = scope.CredentialTypes[0]
			}
			claimNames := scope.ClaimNames
			if len(claimNames) == 0 {
				claimNames = []string{"domain", "role"}
			}
			cred := registry.Credential{
				Bound:             bound,
				ID:                credID,
				Issuer:            scope.ID,
				Subject:           entry.did,
				IssuerKeyVersion:  scope.AppKeyVersion,
				SubjectKeyVersion: storedID.KeyVersion,
				Type:              credType,
				ClaimNames:        claimNames,
				Digest:            registry.Digest([]byte(credID)),
				Interval:          sharedIV,
			}
			ensure("cred-"+entry.role, entry.issuer, "RegisterCredential", cred)
			storedCred, cErr = fabric.ReadLedgerRecord[registry.Credential](h.ctx, h.p, "credential", credID)
		}
		require.NoError(h.t, cErr)
		f.Credentials[entry.role] = storedCred
	}

	liveTaskID := registry.Digest([]byte("live-task-1"))
	if storedTask, tErr := fabric.ReadLedgerRecord[registry.Task](h.ctx, h.p, "task", liveTaskID); tErr == nil {
		f.Task = storedTask
	} else {
		f.Task = registry.Task{
			Bound:             bound,
			ID:                liveTaskID,
			Creator:           f.Identities["U"].ID,
			CreatorCredential: f.Credentials["U"].ID,
			CreatorKeyVersion: f.Identities["U"].KeyVersion,
			Domain:            "A",
			Mode:              registry.ModeResourcePreauth,
			Resource:          h.d.Bootstrap.ResourceID,
			Digest:            registry.Digest([]byte("live-task-1-spec")),
			Interval:          sharedIV,
		}
		ensure("task-1", "U", "RegisterTask", f.Task)
	}

	liveG0ID := registry.Digest([]byte("live-g0"))
	if storedG0, gErr := fabric.ReadLedgerRecord[registry.Grant](h.ctx, h.p, "grant", liveG0ID); gErr == nil {
		f.G0 = storedG0
	} else {
		f.G0 = registry.Grant{
			Bound: bound,
			ID:    liveG0ID,

			Root:              liveG0ID,
			Task:              f.Task.ID,
			Mode:              registry.ModeResourcePreauth,
			Domain:            "A",
			Resource:          h.d.Bootstrap.ResourceID,
			Issuer:            f.Identities["C"].ID,
			Grantee:           f.Identities["U"].ID,
			IssuerKeyVersion:  f.Identities["C"].KeyVersion,
			GranteeKeyVersion: f.Identities["U"].KeyVersion,
			IssuerCredential:  f.Credentials["C"].ID,
			GranteeCredential: f.Credentials["U"].ID,
			Depth:             2,
			Digest:            registry.Digest([]byte("live-g0-doc")),
			Interval:          sharedIV,
		}
		ensure("g0", "C", "RegisterGrant", f.G0)
	}

	liveG1ID := registry.Digest([]byte("live-g1"))
	if storedG1, gErr := fabric.ReadLedgerRecord[registry.Grant](h.ctx, h.p, "grant", liveG1ID); gErr == nil {
		f.G1 = storedG1
	} else {
		f.G1 = registry.Grant{
			Bound: bound,
			ID:    liveG1ID,

			Parent:            f.G0.ID,
			ParentDigest:      f.G0.Digest,
			Root:              f.G0.ID,
			Task:              f.Task.ID,
			Mode:              registry.ModeResourcePreauth,
			Domain:            "A",
			Resource:          h.d.Bootstrap.ResourceID,
			Issuer:            f.Identities["U"].ID,
			Grantee:           f.Identities["A1"].ID,
			IssuerKeyVersion:  f.Identities["U"].KeyVersion,
			GranteeKeyVersion: f.Identities["A1"].KeyVersion,
			IssuerCredential:  f.Credentials["U"].ID,
			GranteeCredential: f.Credentials["A1"].ID,
			Depth:             1,
			Digest:            registry.Digest([]byte("live-g1-doc")),
			Interval:          sharedIV,
		}
		ensure("g1", "U", "RegisterGrant", f.G1)
	}
	h.f = f
}

func (h *liveHarness) op(label, role, method string, value any, expected string) (*fabric.Operation, error) {
	op, err := h.j.Write(h.ctx, h.id+"/"+label, role, method, mustJSON(value))
	if err != nil {
		return op, err
	}
	return op, fabric.ExpectOperation(op, expected)
}

func (h *liveHarness) prepared(label, role, method string, value any, orgs ...string) (*fabric.Operation, error) {
	op, err := h.j.Prepare(h.ctx, h.id+"/"+label, role, method, mustJSON(value), orgs...)
	if err == nil && (op.Status != "PENDING" || len(op.Signed) == 0 || op.BroadcastAt != nil) {
		err = fmt.Errorf("expected signed unbroadcast transaction: %s (%s)", label, op.Observation)
	}
	return op, err
}

func (h *liveHarness) finish(op *fabric.Operation, expected string) (*fabric.Operation, error) {
	op, err := h.j.Recover(h.ctx, op.Key)
	if err != nil {
		return op, err
	}
	return op, fabric.ExpectOperation(op, expected)
}

func (h *liveHarness) cloneGrant(label string) registry.Grant {
	g := h.f.G1
	g.ID = registry.Digest([]byte(h.id + "/" + label))
	g.Digest = registry.Digest([]byte("grant:" + g.ID))
	return g
}

func liveRevokeOf(g registry.Grant) registry.Mutation {
	rev := g.Revision
	if rev == 0 {
		rev = 1
	}
	return registry.Mutation{Bound: g.Bound, ID: g.ID, ExpectedRevision: rev, ExpectedDigest: g.Digest}
}

func (h *liveHarness) absent(kind, id string) error {
	_, err := h.p.Direct(h.ctx, registry.Registry, "Read", registry.Key(kind, id))
	if !fabric.IsMissingRecord(err) {
		return fmt.Errorf("expected absent %s/%s: %v", kind, id, err)
	}
	return nil
}

func (h *liveHarness) newRuntime() *fabric.Online {
	return &fabric.Online{
		View:      h.v,
		Instance:  h.i,
		Role:      "probe1",
		Interval:  registry.ProbeInterval,
		TimeLimit: registry.ProbeLifetime,
	}
}

func (h *liveHarness) waitApplied(blockNo uint64) error {
	return fabric.Poll(h.ctx, 8*time.Second, func() (bool, error) {
		head, err := h.v.Head(h.ctx, h.v.DB, false)
		return head != nil && head.Number >= blockNo, err
	})
}

func TestFabricLiveChannelAndBFT(t *testing.T) {
	h := openLiveHarness(t)

	b, err := h.p.GetBlock(h.ctx, 0)
	require.NoError(t, err)
	for _, org := range []string{"a", "b", "c"} {
		peer, err := h.i.Peer(org, "read")
		require.NoError(t, err)
		seen, err := peer.GetBlock(h.ctx, 0)
		peer.Close()
		require.NoError(t, err)
		require.Equal(t, b.Hash, seen.Hash)
	}
	pl, _, err := fabric.LiveEnvelopeHeader(b, 0)
	require.NoError(t, err)
	cfg, err := fabric.LiveDecodeProto(pl.Data, &cb.ConfigEnvelope{})
	require.NoError(t, err)
	orderer := cfg.GetConfig().GetChannelGroup().GetGroups()["Orderer"]
	consensus, err := fabric.LiveDecodeProto(orderer.GetValues()["ConsensusType"].GetValue(), &ab.ConsensusType{})
	require.NoError(t, err)
	require.Equal(t, "BFT", consensus.Type)
	mapping, err := fabric.LiveDecodeProto(orderer.GetValues()["Orderers"].GetValue(), &cb.Orderers{})
	require.NoError(t, err)
	require.Len(t, mapping.ConsenterMapping, 4)

	policy, err := fabric.LiveDecodeProto(orderer.GetPolicies()["BlockValidation"].GetPolicy().GetValue(), &cb.SignaturePolicyEnvelope{})
	require.NoError(t, err)
	require.Equal(t, int32(3), policy.GetRule().GetNOutOf().GetN())
	require.Len(t, policy.GetIdentities(), 4)

	rogue, err := h.i.Peer("c", "rogue")
	require.NoError(t, err)
	defer rogue.Close()
	_, writeErr := rogue.Direct(h.ctx, registry.Registry, "RegisterTask", string(mustJSON(h.f.Task)))
	require.Error(t, writeErr)
	require.Contains(t, writeErr.Error(), "access denied")

	c, cancel := context.WithTimeout(h.ctx, 4*time.Second)
	defer cancel()
	_, err = fabric.LiveDeliverAndReceiveOnce(c, rogue, 0, 0)
	require.Error(t, err)
	require.Contains(t, err.Error(), "FORBIDDEN")

	addr, err := h.i.Port("FABRIC_ORDERER_A")
	require.NoError(t, err)
	dir := filepath.Join(h.i.Dir(), "crypto", "ordererOrganizations")
	conn, err := fabric.LiveDialTLS(addr, "orderer-a", filepath.Join(dir, "oa.local", "orderers", "orderer-a.oa.local", "tls", "ca.crt"))
	require.NoError(t, err)
	defer conn.Close()
	stepCtx, stepCancel := context.WithTimeout(h.ctx, 4*time.Second)
	defer stepCancel()
	stepStream, err := ab.NewClusterNodeServiceClient(conn).Step(stepCtx)
	require.NoError(t, err)
	gp, ok := grpcpeer.FromContext(stepStream.Context())
	require.True(t, ok)
	tlsInfo, ok := gp.AuthInfo.(credentials.TLSInfo)
	require.True(t, ok)
	req := &ab.NodeAuthRequest{Version: 0, FromId: 5, ToId: 1, Timestamp: timestamppb.Now(), Channel: h.i.ChannelID()}
	ts := binary.LittleEndian.AppendUint64(nil, uint64(req.Timestamp.Seconds))
	fields := bytes.Join([][]byte{[]byte("0"), ts, []byte("5"), []byte("1"), []byte(h.i.ChannelID())}, nil)
	req.SessionBinding, err = tlsInfo.State.ExportKeyingMaterial("orderer v3 authentication label", fabric.LiveDigestBytes(fields), 32)
	require.NoError(t, err)
	toSign, err := asn1.Marshal(struct {
		Version           int64
		Timestamp         []byte
		From, To, Channel string
		Binding           []byte
	}{0, ts, "5", "1", h.i.ChannelID(), req.SessionBinding})
	require.NoError(t, err)
	keys, err := filepath.Glob(filepath.Join(dir, "ox.local", "orderers", "orderer-rogue.ox.local", "msp", "keystore", "*"))
	require.NoError(t, err)
	require.Len(t, keys, 1)
	pemBytes, err := os.ReadFile(keys[0])
	require.NoError(t, err)
	key, err := identity.PrivateKeyFromPEM(pemBytes)
	require.NoError(t, err)
	sign, err := identity.NewPrivateKeySign(key)
	require.NoError(t, err)
	req.Signature, err = sign(fabric.LiveDigestBytes(toSign))
	require.NoError(t, err)
	require.NoError(t, stepStream.Send(&ab.ClusterNodeServiceStepRequest{Payload: &ab.ClusterNodeServiceStepRequest_NodeAuthrequest{NodeAuthrequest: req}}))
	_, err = stepStream.Recv()
	require.Equal(t, codes.Unauthenticated, status.Code(err))
}

func TestFabricLiveDeploymentBindingAndResume(t *testing.T) {
	h := openLiveHarness(t)

	for _, tc := range []struct {
		name   string
		modify func(*fabric.Deployment)
	}{
		{"channel", func(d *fabric.Deployment) { d.ChannelID = "wrong-channel" }},
		{"genesis", func(d *fabric.Deployment) {
			d.GenesisHash = liveRandomID()
			d.DeploymentID = d.DeploymentFields.DeploymentID()
			d.Bootstrap.GenesisHash = d.GenesisHash
		}},
		{"instance", func(d *fabric.Deployment) {
			d.InstanceID = liveRandomID()
			d.DeploymentID = d.DeploymentFields.DeploymentID()
			d.Bootstrap.InstanceID = d.InstanceID
		}},
		{"root", func(d *fabric.Deployment) { d.Bootstrap.Root.DocumentDigest = liveRandomID() }},
		{"auth-mode-rules", func(d *fabric.Deployment) {
			d.Bootstrap.AuthModeRules = slices.Clone(d.Bootstrap.AuthModeRules)
			d.Bootstrap.AuthModeRules[0].RequireSameDomain = !d.Bootstrap.AuthModeRules[0].RequireSameDomain
			d.BootstrapDigest = registry.Digest(mustJSON(d.Bootstrap))
		}},
		{"policy", func(d *fabric.Deployment) { d.ConfigDigest = liveRandomID() }},
		{"definition", func(d *fabric.Deployment) { d.DefinitionDigest = liveRandomID() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := *h.d
			tc.modify(&bad)
			err := bad.ValidatePeer(h.ctx, h.p)
			require.ErrorIs(t, err, ledger.ErrDeploymentMismatch)
		})
	}

	// Negative Initialize checks (migrated out of production Deploy()):
	// wrong caller -> UNAUTHORIZED; mutated bootstrap fields -> INVALID_STRUCTURE.
	raw, err := os.ReadFile(h.i.RegistryPath("bootstrap.json"))
	require.NoError(t, err)
	wrongCaller, err := h.j.Write(h.ctx, h.id+"/init-wrong-client", "wrongA", "Initialize", raw)
	require.NoError(t, err)
	require.NoError(t, fabric.ExpectOperation(wrongCaller, registry.ErrCodeUnauthorized))

	for _, change := range []struct {
		name   string
		mutate func(*registry.Bootstrap)
	}{
		{"root", func(b *registry.Bootstrap) {
			b.Root.DocumentDigest = registry.Digest([]byte("changed-root/" + b.Root.DocumentDigest))
		}},
		{"instance", func(b *registry.Bootstrap) {
			b.InstanceID = registry.Digest([]byte("changed-instance/" + b.InstanceID))
		}},
		{"task-authority", func(b *registry.Bootstrap) {
			b.TaskCreators[0].Subject = "did:web:a.local:unapproved"
		}},
	} {
		mutated := h.d.Bootstrap
		change.mutate(&mutated)
		op, err := h.j.Write(h.ctx, h.id+"/init-changed-"+change.name, "init", "Initialize", mustJSON(mutated))
		require.NoError(t, err)
		require.NoError(t, fabric.ExpectOperation(op, registry.ErrCodeInvalidStructure))
	}

	// Wrong deploymentId grant is rejected.
	old := h.cloneGrant("old-deployment")
	old.DeploymentID = liveRandomID()
	_, err = h.op("old-deployment", "U", "RegisterGrant", old, registry.ErrCodeInvalidStructure)
	require.NoError(t, err)
	require.NoError(t, h.absent("grant", old.ID))

	// Repeat Initialize is rejected with ID_ALREADY_USED.
	repeat, err := h.j.Write(h.ctx, h.id+"/repeat-init", "init", "Initialize", raw)
	require.NoError(t, err)
	require.NoError(t, fabric.ExpectOperation(repeat, registry.ErrCodeIDAlreadyUsed))
}

func TestFabricLiveBusinessEndorsementQuorum(t *testing.T) {
	h := openLiveHarness(t)
	grant := h.cloneGrant("endorsement-quorum")

	single, err := h.prepared("one-endorsement", "U", "RegisterGrant", grant, "AMsp")
	require.NoError(t, err)
	rejected, err := h.finish(single, "ENDORSEMENT_POLICY_FAILURE")
	require.NoError(t, err)
	require.Equal(t, single.TxID, rejected.TxID)
	require.NotNil(t, rejected.Commit)
	require.NoError(t, h.absent("grant", grant.ID))

	pair, err := h.prepared("two-endorsements", "U", "RegisterGrant", grant, "AMsp", "BMsp")
	require.NoError(t, err)
	committed, err := h.finish(pair, "VALID")
	require.NoError(t, err)
	require.Equal(t, pair.TxID, committed.TxID)
	stored, err := fabric.ReadLedgerRecord[registry.Grant](h.ctx, h.p, registry.KeyKindGrant, grant.ID)
	require.NoError(t, err)
	require.Equal(t, grant.Digest, stored.Digest)
}

func TestFabricLiveRolesPathAndMutations(t *testing.T) {
	h := openLiveHarness(t)

	// Non-T trust management operations uniformly return TRUST_MANAGEMENT_FORBIDDEN.
	_, err := h.op("non-t-bootstrap", "registrarA", "BootstrapDomain", h.f.Domains["A"], registry.ErrCodeTrustManagementForbidden)
	require.NoError(t, err)
	_, err = h.op("non-t-certify", "registrarA", "CertifyDomain", h.f.Certifications["A"], registry.ErrCodeTrustManagementForbidden)
	require.NoError(t, err)

	// Revocation and atomic 2-write ReplaceGrant.
	g := h.cloneGrant("revoke")
	_, err = h.op("register-revoke", "U", "RegisterGrant", g, "VALID")
	require.NoError(t, err)
	m := liveRevokeOf(g)
	_, err = h.op("revoke-T", "T", "RevokeGrant", m, registry.ErrCodeUnauthorized)
	require.NoError(t, err)
	_, err = h.op("revoke-grantee", "A1", "RevokeGrant", m, "VALID")
	require.NoError(t, err)
	gone, err := fabric.ReadLedgerRecord[registry.Grant](h.ctx, h.p, "grant", g.ID)
	require.NoError(t, err)
	require.Equal(t, registry.Revoked, gone.Status)
	require.Equal(t, uint64(2), gone.Revision)
	_, err = h.op("reuse-terminal", "U", "RegisterGrant", g, registry.ErrCodeIDAlreadyUsed)
	require.NoError(t, err)

	oldG, nextG := h.cloneGrant("old"), h.cloneGrant("new")
	_, err = h.op("register-old", "U", "RegisterGrant", oldG, "VALID")
	require.NoError(t, err)
	rep := registry.Replacement{Old: liveRevokeOf(oldG), New: nextG}
	_, err = h.op("replace-grantee", "A1", "ReplaceGrant", rep, registry.ErrCodeUnauthorized)
	require.NoError(t, err)
	res, err := h.op("replace-issuer", "U", "ReplaceGrant", rep, "VALID")
	require.NoError(t, err)
	blk, err := h.p.GetBlock(h.ctx, res.Commit.Number)
	require.NoError(t, err)
	require.Equal(t, 2, blk.Transactions[res.Commit.Index].WriteCount())
}

func TestFabricLiveTimestampsConcurrencyAndReplay(t *testing.T) {
	h := openLiveHarness(t)

	pU, err := h.i.Peer("c", "U")
	require.NoError(t, err)
	defer pU.Close()
	backfill := time.Now().Add(-12 * time.Second)
	resp, rpcErr := fabric.LiveSendTimedProposal(h.ctx, pU, "RegisterGrant", mustJSON(h.cloneGrant("backfill")), backfill)
	require.True(t, rpcErr != nil || resp.GetResponse().GetStatus() != 200)

	g := h.cloneGrant("concurrent")
	key := h.id + "/concurrent"
	var ops [2]*fabric.Operation
	var errs [2]error
	var wg sync.WaitGroup
	for n := range ops {
		wg.Go(func() { ops[n], errs[n] = h.j.Prepare(h.ctx, key, "U", "RegisterGrant", mustJSON(g)) })
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Equal(t, ops[0].TxID, ops[1].TxID)
	require.Equal(t, ops[0].Signed, ops[1].Signed)

	bad := g
	bad.Digest = liveRandomID()
	_, err = h.j.Prepare(h.ctx, key, "U", "RegisterGrant", mustJSON(bad))
	require.Error(t, err)
	require.Contains(t, err.Error(), "OPERATION_KEY_CONFLICT")

	_, err = h.finish(ops[0], "VALID")
	require.NoError(t, err)

	revoke, err := h.prepared("race-revoke", "A1", "RevokeGrant", liveRevokeOf(g))
	require.NoError(t, err)
	replace, err := h.prepared("race-replace", "U", "ReplaceGrant", registry.Replacement{Old: liveRevokeOf(g), New: h.cloneGrant("race-next")})
	require.NoError(t, err)
	_, err = h.finish(revoke, "VALID")
	require.NoError(t, err)
	invalid, err := h.finish(replace, "MVCC_READ_CONFLICT")
	require.NoError(t, err)
	require.NotNil(t, invalid.FailureCode)
	require.Equal(t, registry.ErrCodeStateChanged, *invalid.FailureCode)

	gLost := h.cloneGrant("lost-resp")
	before, err := h.prepared("lost-resp", "U", "RegisterGrant", gLost)
	require.NoError(t, err)
	pending, err := fabric.LiveRecoverWithSubmit(h.ctx, h.j, before.Key, func(ctx context.Context, tx *client.Transaction) error {
		if _, err := tx.SubmitWithContext(ctx); err != nil {
			return err
		}
		return status.Error(codes.Unavailable, "injected loss")
	})
	require.NoError(t, err)
	require.NoError(t, fabric.ExpectOperation(pending, "PENDING"))
	final, err := h.finish(pending, "VALID")
	require.NoError(t, err)
	require.Equal(t, before.TxID, final.TxID)
}

func TestFabricLiveViewFaultsAndProbes(t *testing.T) {
	h := openLiveHarness(t)

	depCopy := *h.d
	depCopy.DeploymentID = "injected-view-" + h.id
	v := fabric.View{DB: h.v.DB, Deployment: &depCopy}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		for _, name := range []string{"fabric_version", "fabric_current", "fabric_block", "fabric_head"} {
			_, _ = v.DB.Exec(ctx, "DELETE FROM "+name+" WHERE deployment=$1", depCopy.DeploymentID)
		}
	})

	var blocks []*fabric.Block
	for n := uint64(0); n < 4; n++ {
		b, err := h.p.GetBlock(h.ctx, n)
		require.NoError(t, err)
		blocks = append(blocks, b)
	}
	require.NoError(t, v.Apply(h.ctx, blocks[0], nil))
	require.Error(t, v.Apply(h.ctx, blocks[2], nil))

	require.Error(t, fabric.LiveParseCorruptDataHash(blocks[1]))

	key := "injected-key"
	injected := fabric.LiveCloneBlockWithInjectedKV(blocks[1], key)
	stopErr := errors.New("injected interruption")
	require.ErrorIs(t, v.Apply(h.ctx, injected, func() error { return stopErr }), stopErr)
	head, err := v.Head(h.ctx, v.DB, false)
	require.NoError(t, err)
	require.Equal(t, uint64(0), head.Number)

	require.NoError(t, v.Apply(h.ctx, injected, nil))
	require.NoError(t, v.Apply(h.ctx, injected, nil))
	var curVal []byte
	require.NoError(t, v.DB.QueryRow(h.ctx, "SELECT value FROM fabric_current WHERE deployment=$1 AND key=$2", depCopy.DeploymentID, key).Scan(&curVal))
	require.Equal(t, "two", string(curVal))

	rt := h.newRuntime()
	stop, err := rt.Start(h.ctx)
	require.NoError(t, err)
	defer stop()
	waitCtx, waitCancel := context.WithTimeout(h.ctx, 15*time.Second)
	_, err = rt.WaitOnline(waitCtx, h.f.G1.ID)
	waitCancel()
	require.NoError(t, err)

	g := h.cloneGrant("interleaved")
	created, err := h.op("interleaved-create", "U", "RegisterGrant", g, "VALID")
	require.NoError(t, err)
	require.NoError(t, h.i.AwaitEndorsers(h.ctx, *created.Commit))
	require.NoError(t, h.waitApplied(created.Commit.Number))

	var revoked *fabric.Operation
	oldSnap, err := h.v.RawSnapshot(h.ctx, g.ID, nil, rt, func() error {
		op, err := h.op("interleaved-revoke", "A1", "RevokeGrant", liveRevokeOf(g), "VALID")
		revoked = op
		if err != nil {
			return err
		}
		return h.waitApplied(revoked.Commit.Number)
	})
	require.NoError(t, err)
	require.Equal(t, registry.Active, oldSnap.Grants[0].Status)
	require.Less(t, oldSnap.Number, revoked.Commit.Number)

	histActive, err := h.v.RawSnapshot(h.ctx, g.ID, &oldSnap.Number, nil, nil)
	require.NoError(t, err)
	require.Equal(t, registry.Active, histActive.Grants[0].Status)
	require.Nil(t, histActive.Probe)

	histRevoked, err := h.v.RawSnapshot(h.ctx, g.ID, &revoked.Commit.Number, nil, nil)
	require.NoError(t, err)
	require.Equal(t, registry.Revoked, histRevoked.Grants[0].Status)

	last, err := h.v.Head(h.ctx, h.v.DB, false)
	require.NoError(t, err)
	require.NotNil(t, last)
	addr, err := h.i.Port("FABRIC_PEER_C")
	require.NoError(t, err)
	heightStr := strconv.FormatUint(last.Number, 10)
	var injectedCode codes.Code
	intercept := func(ctx context.Context, method string, req, reply any, conn *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if method == pb.Endorser_ProcessProposal_FullMethodName {
			p, err := fabric.LiveDecodeProto(req.(*pb.SignedProposal).GetProposalBytes(), &pb.Proposal{})
			if err == nil {
				pl, err := fabric.LiveDecodeProto(p.Payload, &pb.ChaincodeProposalPayload{})
				if err == nil {
					spec, err := fabric.LiveDecodeProto(pl.Input, &pb.ChaincodeInvocationSpec{})
					if err == nil {
						args := spec.GetChaincodeSpec().GetInput().GetArgs()
						if spec.GetChaincodeSpec().GetChaincodeId().GetName() == "qscc" && len(args) == 3 &&
							string(args[0]) == "GetBlockByNumber" && string(args[2]) == heightStr {
							return status.Error(injectedCode, "injected checkpoint query failure")
						}
					}
				}
			}
		}
		return invoke(ctx, method, req, reply, conn, opts...)
	}
	conn, err := fabric.LiveDialTLS(addr, "peer-c", h.i.PeerTLS("c"), grpc.WithUnaryInterceptor(intercept))
	require.NoError(t, err)
	defer conn.Close()
	rtCheck := h.newRuntime()
	for _, tc := range []struct {
		code codes.Code
		want error
	}{
		{codes.Unavailable, ledger.ErrStale},
		{codes.NotFound, ledger.ErrUnavailable},
	} {
		injectedCode = tc.code
		ctx, cancel := context.WithTimeout(h.ctx, 8*time.Second)
		fetchErr := fabric.LiveFollowOnceWithConn(ctx, rtCheck, h.p, conn)
		cancel()
		require.Equal(t, tc.code, status.Code(fetchErr))
		_, err := h.v.RawSnapshot(h.ctx, h.f.G1.ID, nil, rtCheck, nil)
		require.ErrorIs(t, err, tc.want)
	}
}
