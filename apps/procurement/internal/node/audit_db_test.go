//go:build db

package node

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/delegation"
	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	frameworkdb "grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/framework/transport/didweb"
	"grad/framework/transport/mtls"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/seed"
	appdb "grad/procurement/storage/postgres"
	procurementkit "grad/procurement/testkit"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestBuyerDecisionUsesSupplierHistoryAfterOwnershipCheck(t *testing.T) {
	ctx := t.Context()
	materials, snapshot := procurementkit.NewMaterials(t)
	deployment := materials.Deployment
	supplier := &runtime{fixtures: materials.Fixtures, dids: materials.DIDs, state: &state{deploy: deployment}}
	deployment.Bootstrap.AuthModeRules = registry.StandardAuthModeRules("delegation")
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, appdb.ApplySchema(ctx, db))
	supplier.database = db
	supplier.state.provider = fabric.NewStateProvider(db, deployment, nil)
	supplier.actions = appdb.NewActionStore(db, deployment.DeploymentID)
	now := time.Now().UTC().Truncate(time.Second)
	draft := domain.Draft{DraftID: "draft", ProductID: domain.ProductP1, Quantity: 1, Mode: registry.ModeResourcePreauth,
		MaxAmountMinor: 100000, ExpiresAt: now.Add(time.Hour).Unix(), Description: "historical decision"}
	spec := draft.TaskSpec()
	digest, err := spec.Digest()
	require.NoError(t, err)
	task := registry.Task{Bound: registry.Bound{DeploymentID: deployment.DeploymentID}, ID: "task", Mode: draft.Mode,
		Creator: seed.SubjectU, CreatorCredential: supplier.fixtures.Credentials["U"].ID, CreatorKeyVersion: 1,
		Domain: "A", Resource: deployment.Bootstrap.ResourceID, Digest: digest,
		Interval: registry.Interval{NBF: now.Add(-time.Minute).Unix(), EXP: draft.ExpiresAt},
		Version:  registry.Version{Status: registry.Active, Revision: 1}}
	_, path, signer := materials.Proof(t, snapshot, task, spec, 90000)

	var parent string
	blockHashes := []string{registry.Digest([]byte("genesis")), registry.Digest([]byte("decision block")), registry.Digest([]byte("later block"))}
	for height, hash := range blockHashes {
		_, err := db.Exec(ctx, `INSERT INTO fabric_block (deployment,block_no,hash,parent,data) VALUES ($1,$2,$3,$4,$5)`, deployment.DeploymentID, height, hash, parent, []byte("block"))
		require.NoError(t, err)
		parent = hash
	}
	_, err = db.Exec(ctx, `INSERT INTO fabric_head (deployment,block_no,hash) VALUES ($1,2,$2)`, deployment.DeploymentID, blockHashes[2])
	require.NoError(t, err)
	put := func(height int, key string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		_, err = db.Exec(ctx, `INSERT INTO fabric_version (deployment,key,block_no,tx_index,tx_id,value) VALUES ($1,$2,$3,0,'fixture',$4)`, deployment.DeploymentID, key, height, raw)
		require.NoError(t, err)
	}
	put(1, registry.BootstrapKey, deployment.Bootstrap)
	put(1, registry.Key(registry.KeyKindTask, task.ID), task)
	for id, record := range snapshot.AuthModeRules {
		put(1, registry.Key(registry.KeyKindMode, id), record)
	}
	for id, record := range snapshot.Domains {
		put(1, registry.Key(registry.KeyKindDomain, id), record)
	}
	for id, record := range snapshot.Certifications {
		put(1, registry.Key(registry.KeyKindCertification, id), record)
	}
	for id, record := range snapshot.Identities {
		put(1, registry.Key(registry.KeyKindIdentity, id), record)
	}
	for id, record := range snapshot.Credentials {
		put(1, registry.Key(registry.KeyKindCredential, id), record)
	}
	for id, record := range snapshot.Grants {
		put(1, registry.Key(registry.KeyKindGrant, id), record)
	}
	executionDomain := snapshot.Domains["B"]
	later := executionDomain
	later.Revision++
	put(2, registry.Key(registry.KeyKindDomain, "B"), later)

	ca, err := didweb.NewCertificateAuthority("buyer-decision", now)
	require.NoError(t, err)
	role, did := seed.TransportRole("A")
	cert := auditTestCertificate(t, ca, did, role, "AMsp")
	supplier.cfg = seed.Config{DomainID: "C", DeploymentID: deployment.DeploymentID, Peers: map[string]seed.PeerBinding{
		"A": {Fingerprint: registry.Digest(cert.Certificate[0])}, "C": {URL: procurementkit.SupplierAudience},
	}}
	require.NoError(t, supplier.configureGateway(ctx))
	challenge, err := supplier.gateway.CreateChallenge(ctx, protocol.ChallengeRequest{Actor: signer.DID, TaskID: task.ID, RequestHash: registry.Digest([]byte("request"))})
	require.NoError(t, err)
	decision := gateway.DecisionRecord{DecisionID: "quote-denied", ChallengeID: challenge.ChallengeID, TaskID: task.ID,
		Actor: signer.DID, Action: domain.QuoteRead, PrincipalDomain: "A", GrantPath: path,
		Fabric:     &ledger.FabricCheckpoint{BlockNumber: 1, BlockHash: blockHashes[1]},
		DecisionAt: now, EffectiveDeadline: task.EXP, Outcome: gateway.DecisionDeny, Code: protocol.ErrCodePolicyDenied}
	require.NoError(t, frameworkdb.RunInTx(ctx, db, func(tx frameworkdb.Tx) error {
		return supplier.gatewayStore.InsertDecision(frameworkdb.TransactionContext(ctx, tx), decision, nil)
	}))

	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	server := httptest.NewUnstartedServer(supplier.internalHandler())
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	t.Cleanup(server.Close)
	client := server.Client()
	client.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{cert}
	buyer := &runtime{cfg: seed.Config{DomainID: "A", Peers: map[string]seed.PeerBinding{"C": {URL: server.URL}}},
		clients: map[string]*http.Client{"C": client}, workflow: appdb.NewWorkflowStore(db, deployment.DeploymentID)}
	saved, err := buyer.workflow.SaveDraft(ctx, seed.SubjectU, draft)
	require.NoError(t, err)
	_, err = buyer.workflow.Confirm(ctx, seed.SubjectU, saved.DraftID, saved.Version, func(d domain.Draft) (domain.Run, error) {
		return domain.Run{RunID: "run", DraftID: d.DraftID, TaskID: task.ID, Task: d, Stage: "EXECUTE", Status: "PENDING"}, nil
	})
	require.NoError(t, err)

	owner := auth.Principal{DomainID: "A", Role: auth.RoleBuyer, SubjectID: seed.SubjectU}
	details, err := buyer.Decision(ctx, owner, decision.DecisionID)
	require.NoError(t, err)
	certification := snapshot.Certifications[executionDomain.Certification]
	require.Equal(t, domain.DecisionTrust{DomainID: "B", DomainRevision: executionDomain.Revision,
		CertificationID: certification.ID, CertificationDigest: certification.Digest, EffectiveDeadline: task.EXP,
		IdentityIssuer: snapshot.Credentials[signer.CredentialID].Issuer, RootDID: snapshot.Root.DID, RootKeyVersion: snapshot.Root.KeyVersion}, details.Trust)
	foreign := owner
	foreign.SubjectID = "did:web:a.local:another-buyer"
	_, err = buyer.Decision(ctx, foreign, decision.DecisionID)
	require.Equal(t, "NOT_FOUND", registry.CodeOf(err))
}

func TestAuditorAuthorityRequiresFreshRegistry(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	deployment := &fabric.Deployment{DeploymentID: registry.Digest([]byte(t.Name()))}
	now := time.Now()
	management := registry.Management{MSPID: "CMsp", CertificateSHA256: registry.Digest([]byte("auditor"))}
	const did, certID = "did:web:c.local", "cert-c"
	active := registry.Version{Status: registry.Active, Revision: 1}
	_, err := db.Exec(ctx, `INSERT INTO fabric_head (deployment, block_no, hash) VALUES ($1, 1, $2)`,
		deployment.DeploymentID, registry.Digest([]byte("block")))
	require.NoError(t, err)
	for key, record := range map[string]any{
		registry.BootstrapKey: deployment.Bootstrap,
		registry.Key(registry.KeyKindDomain, "C"): registry.Domain{
			ID: "C", DID: did, Certification: certID, Admin: management, Issuers: []string{}, Version: active,
		},
		registry.Key(registry.KeyKindCertification, certID): registry.Certification{
			ID: certID, Scopes: []registry.IssuerScope{},
			Interval: registry.Interval{NBF: now.Add(-time.Hour).Unix(), EXP: now.Add(time.Hour).Unix()}, Version: active,
		},
		registry.Key(registry.KeyKindIdentity, did): registry.Identity{
			ID: did, Domain: "C", Management: management, Version: active,
		},
	} {
		raw, err := json.Marshal(record)
		require.NoError(t, err)
		_, err = db.Exec(ctx, `INSERT INTO fabric_current (deployment, key, value) VALUES ($1, $2, $3)`,
			deployment.DeploymentID, key, raw)
		require.NoError(t, err)
	}
	provider := fabric.NewStateProvider(db, deployment, nil)
	probe := ledger.ProbeLease{TxID: "probe", ProbeBlock: 1, SentAt: now, Deadline: now.Add(time.Second)}
	provider.SetStaticProbe(&probe)
	provider.SetMonoClock(func() time.Time { return now })
	check := authority{domain: "C", state: &state{deploy: deployment, db: db, provider: provider, online: true}}
	auditor := auth.Principal{DomainID: "C", SubjectID: did, Role: auth.RoleAuditor, Management: management}
	require.NoError(t, check.VerifyPrincipal(ctx, auditor))

	provider.SetMonoClock(func() time.Time { return probe.Deadline })
	err = check.VerifyPrincipal(ctx, auditor)
	require.True(t, registry.HasCode(err, protocol.ErrCodeStateStale), "%v", err)
}

func TestReconciliationSeparatesRecoveryVerifierAndReceiptCustody(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, appdb.ApplySchema(ctx, db))
	deployment := registry.Digest([]byte("audit-deployment"))
	ca, err := didweb.NewCertificateAuthority("workbench-audit-test", time.Now())
	require.NoError(t, err)
	certificates := make(map[string]tls.Certificate)
	peers := map[string]seed.PeerBinding{
		"C": {URL: "https://c.internal"},
		"B": {URL: "https://b.internal"},
	}
	for peer, binding := range peers {
		role, did := seed.TransportRole(peer)
		cert := auditTestCertificate(t, ca, did, role, peer+"Msp")
		binding.Fingerprint = registry.Digest(cert.Certificate[0])
		certificates[peer], peers[peer] = cert, binding
	}
	const auditorDID = "did:web:c.local"
	const actorDID = "did:web:b.local:b1"
	auditor := auditTestCertificate(t, ca, auditorDID, string(auth.RoleAuditor), "CMsp")
	rt := &runtime{
		cfg:       seed.Config{DomainID: "C", DeploymentID: deployment, Peers: peers, AuditorFingerprint: registry.Digest(auditor.Certificate[0])},
		database:  db,
		actions:   appdb.NewActionStore(db, deployment),
		proposals: appdb.NewProposalStore(db, deployment, "C"),
		fixtures: &seed.Fixtures{
			Domains:    map[string]registry.DomainBootstrap{"C": {Domain: registry.Domain{DID: auditorDID}}},
			Identities: map[string]registry.Identity{"B1": {ID: actorDID}},
		},
		state: &state{deploy: &fabric.Deployment{Bootstrap: registry.Bootstrap{
			Root: registry.RootRecord{DID: "did:web:t.local", KeyVersion: 1},
		}}},
		dids: &protocol.ArchivedDIDResolver{},
	}
	require.NoError(t, rt.configureGateway(ctx))
	request := protocol.AccessRequest{
		DeploymentID: deployment, Actor: actorDID, PrincipalDomain: "A", AuthorizationMode: protocol.ModeResourcePreauth,
		TaskID: "task-audit", Audience: peers["C"].URL, Resource: domain.OrdersURI, Action: domain.OrderCreate,
		IdempotencyKey: "audit-original-order", Payload: json.RawMessage(`{"amountMinor":80000}`),
	}
	hash, err := request.Hash(false)
	require.NoError(t, err)
	challenge, err := rt.gateway.CreateChallenge(ctx, protocol.ChallengeRequest{Actor: actorDID, TaskID: request.TaskID, RequestHash: hash})
	require.NoError(t, err)
	caseID := "urn:grad:reconciliation:" + protocol.NewUUID()
	reconciliation := protocol.ReconciliationCaseRequest{
		CaseID: caseID, DeploymentID: deployment, SendRevision: 2, Request: request, RequestHash: hash,
		ChallengeIDs: []string{challenge.ChallengeID},
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	server := httptest.NewUnstartedServer(rt.internalHandler())
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	defer server.Close()
	callAs := func(cert tls.Certificate, path string, body any) (int, []byte) {
		t.Helper()
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, bytes.NewReader(raw))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Caller-Role", string(auth.RoleAuditor))
		req.Header.Set("X-Caller-DID", auditorDID)
		transport := server.Client().Transport.(*http.Transport).Clone()
		transport.TLSClientConfig.Certificates = []tls.Certificate{cert}
		client := &http.Client{Transport: transport}
		defer client.CloseIdleConnections()
		reply, err := client.Do(req)
		require.NoError(t, err)
		defer reply.Body.Close()
		raw, err = io.ReadAll(reply.Body)
		require.NoError(t, err)
		return reply.StatusCode, raw
	}
	status, body := callAs(certificates["B"], "/internal/reconciliation-cases", reconciliation)
	require.Equal(t, http.StatusAccepted, status, string(body))
	for _, peer := range []string{"B", "C"} {
		for _, id := range []string{caseID, "absent"} {
			status, body := callAs(certificates[peer], "/audit/reconciliations", protocol.AuditReconciliationRequest{CaseID: id})
			require.Equal(t, http.StatusForbidden, status)
			require.Contains(t, string(body), protocol.ErrCodeAuditForbidden)
		}
	}

	// The scheduled verifier settles an existing case and emits a receipt.
	_, err = db.Exec(ctx, "UPDATE challenges SET expires_at=$1 WHERE deployment_id=$2 AND challenge_id=$3",
		time.Now().Add(-time.Second).Unix(), deployment, challenge.ChallengeID)
	require.NoError(t, err)
	require.NoError(t, rt.auditNextReconciliation(ctx))
	keys, err := rt.gatewayStore.PendingReceipts(ctx)
	require.NoError(t, err)
	require.Equal(t, []gateway.ReceiptKey{{CaseID: caseID, CheckNo: 1}}, keys)
	receipt, err := rt.gatewayStore.ClaimReceipt(ctx, keys[0], time.Minute)
	require.NoError(t, err)
	require.Equal(t, gateway.OutcomeNotCreated, receipt.Receipt.Outcome)
	require.Equal(t, hash, receipt.Receipt.RequestHash)

	human := auth.Principal{DomainID: "C", Role: auth.RoleAuditor, SubjectID: auditorDID}
	audit, err := rt.AuditReconciliation(ctx, human, caseID)
	require.NoError(t, err)
	require.Equal(t, gateway.OutcomeNotCreated, audit.Outcome)
	require.Equal(t, auditorDID, audit.VerifierID)
	require.EqualValues(t, 2, audit.CheckNo)

	auditRequest := protocol.AuditReconciliationRequest{CaseID: caseID}
	unpinned := auditTestCertificate(t, ca, auditorDID, string(auth.RoleAuditor), "CMsp")
	status, _ = callAs(unpinned, "/audit/reconciliations", auditRequest)
	require.Equal(t, http.StatusForbidden, status)
	status, _ = callAs(auditor, "/auth/challenges", request)
	require.Equal(t, http.StatusForbidden, status)
	status, body = callAs(auditor, "/audit/reconciliations", auditRequest)
	require.Equal(t, http.StatusOK, status, string(body))
	var remote protocol.AuditReconciliationResponse
	require.NoError(t, json.Unmarshal(body, &remote))
	require.Equal(t, auditorDID, remote.VerifierID)
	require.EqualValues(t, 3, remote.CheckNo)

	scope := domain.ProposalScope{Principal: human, Session: auth.BindSession("audit login")}
	err = db.QueryRow(ctx, `INSERT INTO accounts(deployment_id,domain_id,username,subject_id,role,
		management_msp_id,management_fingerprint,password_hash) VALUES ($1,'C','auditor',$2,'AUDITOR','CMsp',$3,decode('00','hex'))
		RETURNING auth_revision`, deployment, auditorDID, registry.Digest([]byte(auditorDID))).Scan(&scope.Principal.AccountRevision)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO sessions(deployment_id,domain_id,username,session_digest,expires_at)
		VALUES ($1,'C','auditor',$2,clock_timestamp()+interval '1 hour')`, deployment, scope.Session[:])
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO mcp_tokens(deployment_id,domain_id,token_id,token_digest,issuer_id,issuer_role,
		issuer_revision,subject_did,kind,scopes,assistant,assistant_session_digest,expires_at)
		VALUES ($1,'C','assistant-request',$2,$3,'AUDITOR',$4,$3,'USER',ARRAY['propose_reconciliation_audit'],true,$5,clock_timestamp()+interval '2 minutes')`,
		deployment, make([]byte, 32), auditorDID, scope.Principal.AccountRevision, scope.Session[:])
	require.NoError(t, err)
	card, err := rt.prepareProposal(ctx, scope, "assistant-request", proposalInput{kind: domain.ProposeAudit, caseID: caseID})
	require.NoError(t, err)
	_, err = rt.proposals.ProposalsForRequest(ctx, scope, "assistant-request")
	require.NoError(t, err)
	ref := domain.ProposalRef{ID: card.ID, Version: card.Version}
	claim, err := rt.proposals.ClaimProposal(ctx, scope, ref, time.Minute)
	require.NoError(t, err)
	// Lose the HTTP reply immediately after the gateway commits its audit.
	confirmed, err := rt.applyProposal(ctx, scope, claim)
	require.NoError(t, err)
	require.EqualValues(t, 4, confirmed.CheckNo)
	replayed, err := rt.proposalService().Confirm(ctx, scope, ref)
	require.NoError(t, err)
	require.Equal(t, confirmed, replayed)
	originalCheck, err := rt.ReadReconciliationAudit(ctx, human, caseID, confirmed.CheckNo)
	require.NoError(t, err)
	require.Equal(t, confirmed, auditReceipt(*originalCheck))
	var checks int
	require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM reconciliation_audits WHERE deployment_id=$1 AND case_id=$2`, deployment, caseID).Scan(&checks))
	require.Equal(t, 4, checks)
}

func TestInterdomainEvidencePaginationExceedsSingleResponseLimit(t *testing.T) {
	ctx := t.Context()
	materials, snapshot := procurementkit.NewMaterials(t)
	deployment := materials.Deployment
	deployment.Bootstrap.AuthModeRules = registry.StandardAuthModeRules("delegation")
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, appdb.ApplySchema(ctx, db))

	now := time.Now().UTC().Truncate(time.Second)
	draft := domain.Draft{DraftID: "draft-page", ProductID: domain.ProductP1, Quantity: 1, Mode: registry.ModeResourcePreauth,
		MaxAmountMinor: 100000, ExpiresAt: now.Add(time.Hour).Unix(), Description: "paginated evidence"}
	spec := draft.TaskSpec()
	digest, err := spec.Digest()
	require.NoError(t, err)
	task := registry.Task{
		Bound: registry.Bound{DeploymentID: deployment.DeploymentID}, ID: "task-paginated", Mode: draft.Mode,
		Creator: seed.SubjectU, CreatorCredential: materials.Fixtures.Credentials["U"].ID, CreatorKeyVersion: 1,
		Domain: "A", Resource: deployment.Bootstrap.ResourceID, Digest: digest,
		Interval: registry.Interval{NBF: now.Add(-time.Minute).Unix(), EXP: draft.ExpiresAt},
		Version:  registry.Version{Status: registry.Active, Revision: 1},
	}
	_, path, signer := materials.Proof(t, snapshot, task, spec, 90000)

	var parent string
	blockHashes := []string{registry.Digest([]byte("page-genesis")), registry.Digest([]byte("page-block-1"))}
	for height, hash := range blockHashes {
		_, err := db.Exec(ctx, `INSERT INTO fabric_block (deployment,block_no,hash,parent,data) VALUES ($1,$2,$3,$4,$5)`,
			deployment.DeploymentID, height, hash, parent, []byte("block"))
		require.NoError(t, err)
		parent = hash
	}
	_, err = db.Exec(ctx, `INSERT INTO fabric_head (deployment,block_no,hash) VALUES ($1,1,$2)`, deployment.DeploymentID, blockHashes[1])
	require.NoError(t, err)
	put := func(key string, value any) {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		_, err = db.Exec(ctx, `INSERT INTO fabric_version (deployment,key,block_no,tx_index,tx_id,value) VALUES ($1,$2,1,0,'fixture',$3)`,
			deployment.DeploymentID, key, raw)
		require.NoError(t, err)
		_, err = db.Exec(ctx, `INSERT INTO fabric_current (deployment,key,value) VALUES ($1,$2,$3)`,
			deployment.DeploymentID, key, raw)
		require.NoError(t, err)
	}
	put(registry.BootstrapKey, deployment.Bootstrap)
	put(registry.Key(registry.KeyKindTask, task.ID), task)
	for id, record := range snapshot.AuthModeRules {
		put(registry.Key(registry.KeyKindMode, id), record)
	}
	for id, record := range snapshot.Domains {
		put(registry.Key(registry.KeyKindDomain, id), record)
	}
	for id, record := range snapshot.Certifications {
		put(registry.Key(registry.KeyKindCertification, id), record)
	}
	for id, record := range snapshot.Identities {
		put(registry.Key(registry.KeyKindIdentity, id), record)
	}
	for id, record := range snapshot.Credentials {
		put(registry.Key(registry.KeyKindCredential, id), record)
	}
	for id, record := range snapshot.Grants {
		put(registry.Key(registry.KeyKindGrant, id), record)
	}

	ca, err := didweb.NewCertificateAuthority("evidence-page-test", now)
	require.NoError(t, err)
	roleA, didA := seed.TransportRole("A")
	certA := auditTestCertificate(t, ca, didA, roleA, "AMsp")
	provider := fabric.NewStateProvider(db, deployment, nil)
	provider.SetStaticProbe(&ledger.ProbeLease{
		TxID: "probe-tx-1", ProbeBlock: 1, SentAt: now, Deadline: now.Add(time.Hour),
		SentMonoNs: 1, DeadlineMonoNs: time.Now().Add(time.Hour).UnixNano(),
	})
	st := &state{deploy: deployment, db: db, provider: provider, online: true}
	delSvc, err := delegation.New(delegation.Config{
		DeploymentID: deployment.DeploymentID, State: st,
		Initiation: st.full, Materials: frameworkdb.NewRegistryStore(db), DIDs: materials.DIDs,
		Write: func(context.Context, string, registry.Management, string, json.RawMessage) (*ledger.OperationReceipt, error) {
			return &ledger.OperationReceipt{}, nil
		},
	})
	require.NoError(t, err)
	supplier := &runtime{
		fixtures: materials.Fixtures, dids: materials.DIDs, database: db,
		delegation: delSvc,
		actions:    appdb.NewActionStore(db, deployment.DeploymentID),
		state:      st,
		cfg: seed.Config{
			DomainID: "C", DeploymentID: deployment.DeploymentID,
			Peers: map[string]seed.PeerBinding{
				"A": {Fingerprint: registry.Digest(certA.Certificate[0])},
				"C": {URL: procurementkit.SupplierAudience},
			},
		},
	}
	require.NoError(t, supplier.configureGateway(ctx))

	// Insert 20 decisions (> evidencePageSize=16) with large request IDs so the
	// combined unpaginated JSON exceeds protocol.MaxJSONBytes (256 KiB).
	filler := string(bytes.Repeat([]byte("x"), 14*1024))
	for i := 0; i < 20; i++ {
		chal, err := supplier.gateway.CreateChallenge(ctx, protocol.ChallengeRequest{
			Actor: signer.DID, TaskID: task.ID, RequestHash: registry.Digest([]byte("req-" + time.Duration(i).String())),
		})
		require.NoError(t, err)
		dec := gateway.DecisionRecord{
			DecisionID: "dec-" + protocol.NewUUID(), RequestID: filler, ChallengeID: chal.ChallengeID, TaskID: task.ID,
			Actor: signer.DID, Action: domain.QuoteRead, Resource: domain.QuotesURI, PrincipalDomain: "A", GrantPath: path,
			Fabric:     &ledger.FabricCheckpoint{BlockNumber: 1, BlockHash: blockHashes[1]},
			DecisionAt: now.Add(time.Duration(i) * time.Second), EffectiveDeadline: task.EXP,
			Outcome: gateway.DecisionAllow, Code: gateway.DecisionAllow,
		}
		require.NoError(t, frameworkdb.RunInTx(ctx, db, func(tx frameworkdb.Tx) error {
			return supplier.gatewayStore.InsertDecision(frameworkdb.TransactionContext(ctx, tx), dec, nil)
		}))
	}

	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	server := httptest.NewUnstartedServer(supplier.internalHandler())
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	server.StartTLS()
	defer server.Close()

	client := server.Client()
	client.Transport.(*http.Transport).TLSClientConfig.Certificates = []tls.Certificate{certA}

	// Confirm the combined full evidence actually exceeds protocol.MaxJSONBytes (256 KiB).
	full, err := supplier.Evidence(ctx, task.ID)
	require.NoError(t, err)
	fullJSON, err := json.Marshal(full)
	require.NoError(t, err)
	require.Greater(t, len(fullJSON), protocol.MaxJSONBytes)

	// Domain A calls C's GET /internal/task-evidence/{task}?offset= in bounded pages.
	buyer := &runtime{
		cfg:        seed.Config{DomainID: "A", Peers: map[string]seed.PeerBinding{"C": {URL: server.URL}}},
		clients:    map[string]*http.Client{"C": client},
		state:      st,
		delegation: delSvc,
	}
	collected, err := buyer.Evidence(ctx, task.ID)
	require.NoError(t, err)
	require.Len(t, collected.Decisions, 20)

	// Invalid negative/non-numeric offset query parameters are rejected with 400 INVALID_SCHEMA.
	for _, badOffset := range []string{"-1", "abc"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/internal/task-evidence/"+task.ID+"?offset="+badOffset, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, string(body))
		require.Contains(t, string(body), registry.ErrCodeInvalidSchema)
	}
}

func auditTestCertificate(t *testing.T, ca *didweb.CertificateAuthority, did, role, mspID string) tls.Certificate {
	t.Helper()
	key, err := protocol.GenerateP256Key()
	require.NoError(t, err)
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	require.NoError(t, err)
	didURI, err := url.Parse(did)
	require.NoError(t, err)
	mspURI, err := url.Parse(mtls.MSPIDURIPrefix + mspID)
	require.NoError(t, err)
	leaf := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{OrganizationalUnit: []string{role}}, URIs: []*url.URL{didURI, mspURI},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca.Cert, &key.PublicKey, ca.Key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
