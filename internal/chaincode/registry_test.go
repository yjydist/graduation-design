package chaincode

import (
	"strconv"
	"strings"
	"testing"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
	"github.com/hyperledger/fabric-protos-go-apiv2/ledger/queryresult"
)

func TestRegistryTransitionsAndSnapshot(t *testing.T) {
	for _, mode := range []string{protocol.ResourcePreauth, protocol.DomainAuthority} {
		t.Run(mode, func(t *testing.T) { testRegistry(t, mode) })
	}
}

func testRegistry(t *testing.T, mode string) {
	const principalDomain, buyerDomain, resourceDomain = "NorthLab", "PartnerCo", "SupplierOrg"
	root := newActor(t, "T", "root", "root")
	s := &ledgerStub{t: t, state: make(map[string][]byte), history: make(map[string][]*queryresult.KeyModification), at: 20}
	registry := Registry{Channel: "test-channel", Root: protocol.Root{ApplicationKey: root.identity.ApplicationKey, Manager: root.identity.Manager}}
	invoke := func(as actor, code, method string, args ...string) []byte {
		t.Helper()
		s.method, s.args, s.creator = method, args, as.creator
		s.writes, s.pendingEvent = make(map[string][]byte), nil
		reply := registry.Invoke(s)
		if reply.Status == shim.OK {
			s.commit()
		}
		if code == "" && reply.Status != shim.OK || code != "" && (reply.Status == shim.OK || !strings.HasPrefix(reply.Message, code)) {
			t.Fatalf("%s as %s: %d %q, wanted %q", method, as.identity.DID, reply.Status, reply.Message, code)
		}
		return reply.Payload
	}
	write := func(as actor, code, method string, value any) {
		t.Helper()
		raw, err := protocol.MarshalCanonical(value)
		if err != nil {
			t.Fatal(err)
		}
		invoke(as, code, method, string(raw))
	}
	a1 := newActor(t, principalDomain, "a1", "delegate")
	b1 := newActor(t, buyerDomain, "b1", "buyer")
	b2 := newActor(t, buyerDomain, "b2", "buyer")
	c1 := newActor(t, resourceDomain, "c1", "owner")
	a0 := newActor(t, principalDomain, "a0", "owner")
	registry.Channel = "other-channel"
	invoke(root, protocol.Unauthorized, "Initialize")
	registry.Channel = s.GetChannelID()
	invoke(newActor(t, "T", "other", "root"), protocol.Unauthorized, "Initialize")
	invoke(a1, protocol.Unauthorized, "Initialize")
	invoke(root, "", "Initialize")
	invoke(root, protocol.StateConflict, "Initialize")
	invoke(root, protocol.InvalidSchema, "Read", "_internal")
	window := protocol.Window{NotBefore: 1, Expires: 100}
	admins := make(map[string]actor)
	for _, group := range []struct {
		id      string
		members []actor
	}{{principalDomain, []actor{a0, a1}}, {buyerDomain, []actor{b1, b2}}, {resourceDomain, []actor{c1}}} {
		issuer := newActor(t, group.id, "issuer", "issuer")
		admins[group.id] = issuer
		admin := issuer.identity.Manager
		domain := protocol.Domain{ID: group.id, DID: "did:web:" + strings.ToLower(group.id) + ".local", Admin: admin, Registrar: admin}
		registration := protocol.RegisterDomainInput{Domain: domain, RegistrarIdentity: issuer.identity}
		write(a1, protocol.Unauthorized, "RegisterDomain", registration)
		invalid := registration
		invalid.RegistrarIdentity.Manager = a1.identity.Manager
		write(root, protocol.InvalidSchema, "RegisterDomain", invalid)
		invoke(root, protocol.PathInvalid, "Read", "domain/"+domain.ID)
		invoke(root, protocol.PathInvalid, "Read", "identity/"+issuer.identity.DID)
		write(root, "", "RegisterDomain", registration)
		write(root, protocol.StateConflict, "RegisterDomain", registration)
		outsider := newActor(t, "outside", "other", "buyer").identity
		outsider.Domain, outsider.Manager = domain.ID, group.members[0].identity.Manager
		write(issuer, protocol.InvalidSchema, "RegisterIdentity", outsider)
		for _, member := range group.members {
			write(issuer, "", "RegisterIdentity", member.identity)
		}
		token, err := protocol.SignCertification(root.key, root.identity.KeyID, protocol.CertificationClaims{
			ID: "cert-" + group.id, Issuer: root.identity.DID, Domain: group.id, Window: window,
			Scopes: []protocol.IssuerScope{{Issuer: issuer.identity.DID, KeyVersion: 1, Claims: []string{"domain", "role"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		write(issuer, protocol.Unauthorized, "CertifyDomain", protocol.CertifyDomainInput{Domain: group.id, Token: token, ExpectedRevision: 1})
		write(root, "", "CertifyDomain", protocol.CertifyDomainInput{Domain: group.id, Token: token, ExpectedRevision: 1})
		for _, member := range group.members {
			credential := protocol.Credential{
				ID: member.identity.DID, Issuer: issuer.identity.DID, Subject: member.identity.DID,
				SubjectVersion: 1, IssuerVersion: 1, Window: window, Digest: protocol.DigestBytes([]byte(member.identity.DID)),
			}
			s.failRead = "certification/cert-" + group.id
			write(issuer, protocol.StateUnavailable, "RegisterCredential", credential)
			s.failRead = ""
			write(issuer, "", "RegisterCredential", credential)
			credential.ID = ""
			write(issuer, protocol.InvalidSchema, "RegisterCredential", credential)
		}
	}
	write(admins[resourceDomain], protocol.Unauthorized, "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: resourceDomain, ExpectedRevision: 2}, Scope: "catalog", Subject: admins[resourceDomain].identity.DID})
	write(admins[resourceDomain], "", "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: resourceDomain, ExpectedRevision: 2}, Scope: "catalog", Subject: c1.identity.DID})
	limit := int64(100000)
	rights := protocol.Rights{Resources: []string{"catalog"}, Actions: []string{"read", "write"},
		Audiences: []string{resourceDomain}, Constraints: map[string]protocol.Constraint{"business.amount": {Max: &limit}}}
	rootIssuer := c1
	if mode == protocol.DomainAuthority {
		write(admins[principalDomain], "", "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: principalDomain, ExpectedRevision: 2}, Scope: "catalog", Subject: a0.identity.DID})
		rootIssuer = a0
	}
	task := protocol.Task{ID: "task", Mode: mode, PrincipalDomain: principalDomain, Delegate: a1.identity.DID,
		ResourceDomain: resourceDomain, ResourceOwner: c1.identity.DID, AuthorityScope: "catalog", Rights: rights, Window: window}
	emptyTask := task
	emptyTask.ID = ""
	write(admins[principalDomain], protocol.InvalidSchema, "RegisterTask", emptyTask)
	write(admins[principalDomain], "", "RegisterTask", task)
	taskDigest, err := task.Digest()
	if err != nil {
		t.Fatal(err)
	}
	makeGrant := func(id string, depth int, from, to actor, parent protocol.GrantInput) protocol.GrantInput {
		t.Helper()
		claims := protocol.GrantClaims{ID: id, Issuer: from.identity.DID, Subject: to.identity.DID,
			IssuerCredential: from.identity.DID, SubjectCredential: to.identity.DID, TaskID: task.ID,
			TaskDigest: taskDigest, Depth: depth, Rights: rights, Window: window}
		if parent.Token != "" {
			claims.ParentID, claims.ParentDigest = parent.Claims.ID, protocol.DigestBytes([]byte(parent.Token))
		}
		token, err := protocol.SignGrant(from.key, from.identity.KeyID, claims)
		if err != nil {
			t.Fatal(err)
		}
		return protocol.GrantInput{Claims: claims, Token: token}
	}
	// Registration has to leave enough room for cancellation and history.
	large := task
	large.ID = "large"
	large.Rights.Constraints = map[string]protocol.Constraint{"request.note": {In: []string{"x"}}}
	large.State = initialState()
	wire, err := protocol.MarshalCanonical(large)
	if err != nil {
		t.Fatal(err)
	}
	large.State = protocol.State{}
	// Include an HTML-escaped character. It shrinks in canonical storage.
	large.Rights.Constraints["request.note"].In[0] = "<" + strings.Repeat("x", maxRecordBytes-len(wire)-7)
	write(admins[principalDomain], protocol.InvalidSchema, "RegisterTask", large)
	large.Rights.Constraints["request.note"].In[0] = "<" + strings.Repeat("x", maxRecordBytes-len(wire)-8)
	write(admins[principalDomain], "", "RegisterTask", large)
	write(admins[principalDomain], "", "CancelTask", protocol.Mutation{ID: large.ID, ExpectedRevision: 1})
	invoke(root, "", "GetHistoryForKey", "task/large")

	// The first grant fits. A second copy of these legal constraints
	// would make the leaf impossible to query.
	oldTask, oldRights, oldDigest := task, rights, taskDigest
	task.ID = "wide"
	rights.Constraints = map[string]protocol.Constraint{"request.note": {In: []string{strings.Repeat("z", 90000)}}}
	task.Rights = rights
	taskDigest, err = task.Digest()
	if err != nil {
		t.Fatal(err)
	}
	write(admins[principalDomain], "", "RegisterTask", task)
	wide := makeGrant("wide-root", 1, rootIssuer, a1, protocol.GrantInput{})
	write(rootIssuer, "", "RegisterGrant", wide)
	write(a1, protocol.InvalidSchema, "RegisterGrant", makeGrant("wide-child", 0, a1, b1, wide))
	invoke(b1, protocol.PathInvalid, "Read", "grant/wide-child")
	if mode == protocol.ResourcePreauth {
		// Exercise the independent gateway's same-domain owner, issuer and
		// holder roles, alongside an existing unrelated grant in the domain.
		admin := admins[principalDomain]
		write(admin, "", "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: principalDomain, ExpectedRevision: 2}, Scope: "records", Subject: a0.identity.DID})
		rights = protocol.Rights{Resources: []string{"record"}, Actions: []string{"read"}, Audiences: []string{"host"}}
		task = protocol.Task{ID: "archive", Mode: mode, PrincipalDomain: principalDomain, Delegate: a1.identity.DID,
			ResourceDomain: principalDomain, ResourceOwner: a0.identity.DID, AuthorityScope: "records", Rights: rights, Window: window}
		taskDigest, err = task.Digest()
		if err != nil {
			t.Fatal(err)
		}
		write(admin, "", "RegisterTask", task)
		write(a0, "", "RegisterGrant", makeGrant("read-record", 0, a0, a1, protocol.GrantInput{}))
		var archive protocol.VerifiedChainSnapshot
		if err := protocol.Decode(invoke(a1, "", "VerifyChainState", "read-record", "20"), &archive); err != nil || archive.Domains[principalDomain].Authorities["records"] != a0.identity.DID {
			t.Fatal("missing archive owner", err)
		}
	}
	var current protocol.VerifiedChainSnapshot
	if err := protocol.Decode(invoke(b1, "", "VerifyChainState", "wide-root", "20"), &current); err != nil || current.Domains[principalDomain].Authorities["records"] != "" {
		t.Fatal("unrelated scope expanded the snapshot", err)
	}
	task, rights, taskDigest = oldTask, oldRights, oldDigest

	boundary := makeGrant("boundary", protocol.MaxDepth-1, rootIssuer, a1, protocol.GrantInput{})
	write(rootIssuer, "", "RegisterGrant", boundary)
	boundary.Claims.Depth++
	write(rootIssuer, protocol.InvalidSchema, "RegisterGrant", boundary)
	boundary.Claims.Depth, boundary.Claims.Subject = 0, boundary.Claims.Issuer
	write(rootIssuer, protocol.InvalidSchema, "RegisterGrant", boundary)
	wrongIssuer := makeGrant("wrong", 2, b2, a1, protocol.GrantInput{})
	write(b2, protocol.PathInvalid, "RegisterGrant", wrongIssuer)
	g0 := makeGrant("G0", 2, rootIssuer, a1, protocol.GrantInput{})
	g1 := makeGrant("G1", 1, a1, b1, g0)
	write(rootIssuer, "", "RegisterGrant", g0)
	spliced := g1.Claims
	spliced.ID, spliced.ParentDigest = "spliced", protocol.DigestBytes([]byte("other-parent"))
	splicedToken, err := protocol.SignGrant(a1.key, a1.identity.KeyID, spliced)
	if err != nil {
		t.Fatal(err)
	}
	write(a1, protocol.PathInvalid, "RegisterGrant", protocol.GrantInput{Claims: spliced, Token: splicedToken})
	expanded := g1.Claims
	expanded.ID, expanded.Window.Expires = "expanded", window.Expires+1
	expandedToken, err := protocol.SignGrant(a1.key, a1.identity.KeyID, expanded)
	if err != nil {
		t.Fatal(err)
	}
	write(a1, protocol.DelegationExpansion, "RegisterGrant", protocol.GrantInput{Claims: expanded, Token: expandedToken})
	write(a1, "", "RegisterGrant", g1)
	gLeaf := makeGrant("GLeaf", 0, b1, b2, g1)
	write(b1, "", "RegisterGrant", gLeaf)
	write(root, protocol.Unauthorized, "RevokeGrant", protocol.Mutation{ID: "GLeaf", ExpectedRevision: 1})
	write(a1, protocol.Unauthorized, "RevokeGrant", protocol.Mutation{ID: "GLeaf", ExpectedRevision: 1})
	for _, key := range []string{"task/task", "domain/" + resourceDomain, "grant/G1", "identity/" + b2.identity.DID} {
		s.failRead = key
		write(rootIssuer, protocol.StateUnavailable, "RevokeGrant", protocol.Mutation{ID: "GLeaf", ExpectedRevision: 1})
	}
	s.failRead = ""
	write(rootIssuer, "", "RevokeGrant", protocol.Mutation{ID: "GLeaf", ExpectedRevision: 1})
	s.rootReads = 0
	invoke(b1, "", "VerifyChainState", "G1", "20")
	if s.rootReads != 1 {
		t.Fatalf("snapshot read the root %d times", s.rootReads)
	}
	write(root, protocol.Unauthorized, "RevokeGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 1})
	write(b1, protocol.Unauthorized, "SuspendGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 1})
	write(rootIssuer, protocol.StateConflict, "SuspendGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 2})
	write(rootIssuer, "", "SuspendGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 1})
	invoke(b1, protocol.AncestorInactive, "VerifyChainState", "G1", "20")
	issuerAdmin := admins[rootIssuer.identity.Domain]
	write(issuerAdmin, "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: rootIssuer.identity.DID, ExpectedRevision: 1}, Status: protocol.Suspended})
	write(rootIssuer, protocol.Unauthorized, "ResumeGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 2})
	write(issuerAdmin, "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: rootIssuer.identity.DID, ExpectedRevision: 2}, Status: protocol.Active})
	write(rootIssuer, "", "ResumeGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 2})
	invoke(b1, "", "VerifyChainState", "G1", "20")

	link := protocol.IdentityLink{ID: "A-B", Source: a1.identity.DID, SourceVersion: 1, SourceCommitment: a1.identity.AccountCommitment,
		Target: b1.identity.DID, TargetVersion: 1, TargetCommitment: b1.identity.AccountCommitment, Window: protocol.Window{NotBefore: window.NotBefore, Expires: window.Expires + 10}}
	emptyLink := link
	emptyLink.ID = ""
	emptyLink.ProposalDigest, _ = emptyLink.Digest()
	write(admins[principalDomain], protocol.InvalidSchema, "ProposeIdentityLink", emptyLink)
	for _, key := range []string{"task", "credential", "link"} {
		if _, found := s.state[key]; found {
			t.Fatalf("wrote bare key %q", key)
		}
	}
	link.ProposalDigest, _ = link.Digest()
	write(admins[principalDomain], "", "ProposeIdentityLink", link)
	approval := protocol.LinkApproval{Mutation: protocol.Mutation{ID: link.ID, ExpectedRevision: 1}, Digest: link.ProposalDigest}
	s.at = window.Expires
	var pending protocol.IdentityLink
	if err := protocol.Decode(invoke(b1, "", "Read", "link/A-B"), &pending); err != nil || pending.Status != protocol.Revoked {
		t.Fatalf("expired pending proposal: %+v %v", pending, err)
	}
	write(admins[buyerDomain], protocol.DomainInactive, "ApproveIdentityLink", approval)
	s.at = 20
	write(admins[principalDomain], protocol.Unauthorized, "ApproveIdentityLink", approval)
	write(admins[buyerDomain], "", "ApproveIdentityLink", approval)
	s.at = window.Expires
	expired := invoke(b1, "", "Read", "link/A-B")
	var expiredLink protocol.IdentityLink
	if err := protocol.Decode(expired, &expiredLink); err != nil || expiredLink.Status != protocol.Revoked {
		t.Fatalf("expired link %s", expired)
	}
	s.at = 20
	duplicate := link
	duplicate.ID = "revocable"
	duplicate.ProposalDigest, _ = duplicate.Digest()
	write(admins[principalDomain], "", "ProposeIdentityLink", duplicate)
	write(root, protocol.Unauthorized, "RevokeIdentityLink", protocol.Mutation{ID: duplicate.ID, ExpectedRevision: 1})
	write(admins[buyerDomain], "", "RevokeIdentityLink", protocol.Mutation{ID: duplicate.ID, ExpectedRevision: 1})
	write(admins[buyerDomain], protocol.StateConflict, "ApproveIdentityLink", protocol.LinkApproval{Mutation: protocol.Mutation{ID: duplicate.ID, ExpectedRevision: 2}, Digest: duplicate.ProposalDigest})
	rotate := newActor(t, buyerDomain, "b1-next", "buyer").identity.ApplicationKey
	rotate.DID, rotate.KeyID, rotate.KeyVersion = b1.identity.DID, b1.identity.DID+"#key-2", 2
	write(b1, "", "RotateKey", protocol.RotateInput{Mutation: protocol.Mutation{ID: b1.identity.DID, ExpectedRevision: 1}, Key: rotate})
	invoke(b1, protocol.KeyVersionStale, "VerifyChainState", "G1", "20")
	raw := invoke(b1, "", "Read", "link/A-B")
	if err := protocol.Decode(raw, &link); err != nil || link.Status != protocol.Revoked {
		t.Fatalf("rotated link: %s, %v", raw, err)
	}
	g2 := makeGrant("G2", 1, a1, b2, g0)
	replacement := protocol.ReplaceGrantInput{Mutation: protocol.Mutation{ID: "G1", ExpectedRevision: 1}, Replacement: g2}
	before, historyLen, lastEvent := string(s.state["grant/G1"]), len(s.history["grant/G1"]), string(s.event)
	s.failEvent = true
	write(a1, protocol.StateUnavailable, "ReplaceGrant", replacement)
	if string(s.state["grant/G1"]) != before || s.state["grant/G2"] != nil || len(s.history["grant/G1"]) != historyLen || len(s.history["grant/G2"]) != 0 || string(s.event) != lastEvent {
		t.Fatal("failed replacement changed grants, history or event")
	}
	s.failEvent = false
	write(a1, "", "ReplaceGrant", replacement)
	if !strings.Contains(string(s.event), `"id":"G1","status":"REVOKED"`) || !strings.Contains(string(s.event), `"id":"G2","status":"ACTIVE"`) {
		t.Fatalf("replacement event: %s", s.event)
	}
	invoke(b2, "", "VerifyChainState", "G2", "20")
	invoke(b2, protocol.GrantExpired, "VerifyChainState", "G2", "100")
	write(root, "", "SetDomainStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: buyerDomain, ExpectedRevision: 2}, Status: protocol.Suspended})
	write(b1, protocol.DomainInactive, "RotateKey", protocol.RotateInput{Mutation: protocol.Mutation{ID: b1.identity.DID, ExpectedRevision: 2}})
	write(admins[buyerDomain], protocol.DomainInactive, "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: buyerDomain, ExpectedRevision: 3}, Scope: "catalog"})
	invoke(b2, protocol.DomainInactive, "VerifyChainState", "G2", "20")
	var page protocol.HistoryPage
	raw = invoke(root, "", "GetHistoryForKey", "grant/G0")
	if err := protocol.Decode(raw, &page); err != nil || len(page.Entries) != 3 || page.Before != "" ||
		page.Entries[0].TxID != "RegisterGrant" || page.Entries[1].TxID != "SuspendGrant" || page.Entries[2].TxID != "ResumeGrant" {
		t.Fatalf("history = %s, %v", raw, err)
	}
	write(root, "", "SetDomainStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: buyerDomain, ExpectedRevision: 3}, Status: protocol.Active})

	// Cover identity status transitions, credential revocation, certification revocation and task cancellation.
	write(root, protocol.Unauthorized, "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: protocol.Suspended})
	write(admins[buyerDomain], protocol.InvalidSchema, "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: "UNKNOWN"})
	write(admins[buyerDomain], protocol.StateConflict, "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: protocol.Active})
	write(admins[buyerDomain], "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: protocol.Suspended})
	var event protocol.RegistryEvent
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "identity", ID: b2.identity.DID, Status: protocol.Suspended}) {
		t.Fatalf("identity suspend event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.Unauthorized, "VerifyChainState", "G2", "20")
	write(admins[buyerDomain], "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 2}, Status: protocol.Active})
	invoke(b2, "", "VerifyChainState", "G2", "20")

	write(admins[buyerDomain], protocol.Unauthorized, "RevokeCertification", protocol.Mutation{ID: "cert-" + buyerDomain, ExpectedRevision: 1})
	write(root, "", "RevokeCertification", protocol.Mutation{ID: "cert-" + buyerDomain, ExpectedRevision: 1})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "certification", ID: "cert-" + buyerDomain, Status: protocol.Revoked}) {
		t.Fatalf("certification revoke event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.DomainInactive, "VerifyChainState", "G2", "20")
	replacementCert, err := protocol.SignCertification(root.key, root.identity.KeyID, protocol.CertificationClaims{
		ID: "cert-B-2", Issuer: root.identity.DID, Domain: buyerDomain, Window: window,
		Scopes: []protocol.IssuerScope{{Issuer: admins[buyerDomain].identity.DID, KeyVersion: 1, Claims: []string{"domain", "role"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	write(root, "", "CertifyDomain", protocol.CertifyDomainInput{Domain: buyerDomain, Token: replacementCert, ExpectedRevision: 4})
	invoke(b2, "", "VerifyChainState", "G2", "20")

	write(root, protocol.Unauthorized, "RevokeCredential", protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1})
	write(admins[buyerDomain], "", "RevokeCredential", protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "credential", ID: b2.identity.DID, Status: protocol.Revoked}) {
		t.Fatalf("credential revoke event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.Unauthorized, "VerifyChainState", "G2", "20")

	write(admins[buyerDomain], protocol.Unauthorized, "CancelTask", protocol.Mutation{ID: task.ID, ExpectedRevision: 1})
	write(admins[principalDomain], "", "CancelTask", protocol.Mutation{ID: task.ID, ExpectedRevision: 1})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "task", ID: task.ID, Status: protocol.Cancelled}) {
		t.Fatalf("task cancel event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.TaskCancelled, "VerifyChainState", "G2", "20")
	invoke(b2, protocol.TaskCancelled, "VerifyChainState", "G2", "100")

	newOwner := newActor(t, resourceDomain, "owner2", "owner")
	write(admins[resourceDomain], "", "RegisterIdentity", newOwner.identity)
	write(admins[resourceDomain], "", "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: resourceDomain, ExpectedRevision: 3}, Scope: "catalog", Subject: newOwner.identity.DID})
	write(newOwner, "", "RevokeGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 3})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "grant", ID: "G0", Status: protocol.Revoked}) {
		t.Fatalf("revoke event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.AncestorInactive, "VerifyChainState", "G2", "20")
	write(b2, "", "RevokeGrant", protocol.Mutation{ID: "G2", ExpectedRevision: 1})
	write(admins[principalDomain], "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: a1.identity.DID, ExpectedRevision: 1}, Status: protocol.Revoked})
	write(a1, protocol.Unauthorized, "ResumeGrant", protocol.Mutation{ID: "G1", ExpectedRevision: 2})
	registrar := admins[principalDomain]
	write(registrar, protocol.StateConflict, "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: registrar.identity.DID, ExpectedRevision: 1}, Status: protocol.Suspended})
	write(registrar, "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: registrar.identity.DID, ExpectedRevision: 1}, Status: protocol.Revoked})
	write(registrar, protocol.Unauthorized, "RegisterIdentity", newActor(t, principalDomain, "late", "buyer").identity)
}

func TestHistoryPagesPreserveSameSecondCommits(t *testing.T) {
	s := &ledgerStub{at: 20, state: make(map[string][]byte), history: make(map[string][]*queryresult.KeyModification)}
	const key = "grant/sample"
	for i := range 350 {
		s.method = strconv.Itoa(i)
		s.writes = map[string][]byte{key: []byte(`{"id":"` + strings.Repeat("x", 1024) + `"}`)}
		s.commit()
	}
	tx := transaction{stub: s}
	count, cursor := 350, ""
	for pages := 0; ; pages++ {
		raw, err := tx.history(key, cursor)
		if err != nil {
			t.Fatal(err)
		}
		var page protocol.HistoryPage
		if err := protocol.Decode(raw, &page); err != nil || len(page.Entries) == 0 {
			t.Fatal(len(raw), err)
		}
		count -= len(page.Entries)
		for i, entry := range page.Entries {
			if entry.TxID != strconv.Itoa(count+i) || entry.Unix != 20 {
				t.Fatal(i, entry.TxID)
			}
		}
		if page.Before == "" {
			if pages == 0 || count != 0 {
				t.Fatal(pages, count)
			}
			break
		}
		cursor = page.Before
		s.method = "new"
		s.commit()
	}
	if _, err := tx.history(key, "missing"); protocol.CodeOf(err) != protocol.InvalidSchema {
		t.Fatal(err)
	}
}

func TestHistoryAtRecordLimit(t *testing.T) {
	const key = "task/large"
	s := &ledgerStub{at: 1700000000, state: make(map[string][]byte), history: make(map[string][]*queryresult.KeyModification)}
	for _, digit := range []string{"a", "b"} {
		s.method = strings.Repeat(digit, 64)
		s.writes = map[string][]byte{key: []byte(`{"id":"` + strings.Repeat("x", maxRecordBytes-len(`{"id":""}`)) + `"}`)}
		s.commit()
	}
	tx := transaction{stub: s}
	before := ""
	for _, digit := range []string{"b", "a"} {
		raw, err := tx.history(key, before)
		if err != nil {
			t.Fatal(err)
		}
		var page protocol.HistoryPage
		if err := protocol.Decode(raw, &page); err != nil || len(page.Entries) != 1 || page.Entries[0].TxID != strings.Repeat(digit, 64) || len(page.Entries[0].Value) != maxRecordBytes {
			t.Fatal("invalid history page", len(raw), err)
		}
		before = page.Before
	}
	if before != "" {
		t.Fatal("cursor after oldest transaction")
	}
}
