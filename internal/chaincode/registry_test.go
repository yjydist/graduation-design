package chaincode

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
	"github.com/hyperledger/fabric-protos-go-apiv2/ledger/queryresult"
	"github.com/hyperledger/fabric-protos-go-apiv2/msp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type ledgerStub struct {
	shim.ChaincodeStubInterface
	t       *testing.T
	state   map[string][]byte
	history map[string][]*queryresult.KeyModification
	at      int64
	method  string
	args    []string
	creator []byte
	event   []byte
}

func (s *ledgerStub) GetChannelID() string                         { return protocol.Channel }
func (s *ledgerStub) GetCreator() ([]byte, error)                  { return s.creator, nil }
func (s *ledgerStub) GetFunctionAndParameters() (string, []string) { return s.method, s.args }
func (s *ledgerStub) GetTxTimestamp() (*timestamppb.Timestamp, error) {
	return timestamppb.New(time.Unix(s.at, 0)), nil
}
func (s *ledgerStub) GetState(key string) ([]byte, error) { return s.state[key], nil }
func (s *ledgerStub) PutState(key string, value []byte) error {
	s.state[key] = value
	s.history[key] = append(s.history[key], &queryresult.KeyModification{TxId: s.method, Value: value, Timestamp: &timestamppb.Timestamp{Seconds: s.at}})
	return nil
}
func (s *ledgerStub) SetEvent(name string, payload []byte) error {
	if name != protocol.RegistryChanged {
		s.t.Fatalf("event name %s", name)
	}
	s.event = payload
	return nil
}
func (s *ledgerStub) GetHistoryForKey(key string) (shim.HistoryQueryIteratorInterface, error) {
	return &historyIterator{changes: s.history[key]}, nil
}

type historyIterator struct {
	changes []*queryresult.KeyModification
}

func (h *historyIterator) HasNext() bool { return len(h.changes) > 0 }
func (h *historyIterator) Close() error  { return nil }
func (h *historyIterator) Next() (*queryresult.KeyModification, error) {
	next := h.changes[0]
	h.changes = h.changes[1:]
	return next, nil
}

type actor struct {
	identity protocol.Identity
	key      *ecdsa.PrivateKey
	creator  []byte
}

func newActor(t *testing.T, domain, id, role string) actor {
	t.Helper()
	key, err := protocol.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: id}}
	pub := &key.PublicKey
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	manager := protocol.Management{MSP: domain + "Msp", Fingerprint: protocol.DigestBytes(der)}
	raw, err := proto.Marshal(&msp.SerializedIdentity{Mspid: manager.MSP, IdBytes: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})})
	if err != nil {
		t.Fatal(err)
	}
	did := "did:web:" + strings.ToLower(domain) + ".local:subjects:" + id
	encoded, err := protocol.EncodePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return actor{key: key, creator: raw, identity: protocol.Identity{
		ApplicationKey: protocol.ApplicationKey{DID: did, KeyID: did + "#key-1", KeyVersion: 1, DocumentDigest: protocol.DigestBytes([]byte(id)), PublicKey: encoded},
		Domain:         domain, Role: role, Manager: manager, AccountCommitment: protocol.DigestBytes([]byte("commit/" + id)),
	}}
}

func TestRegistryTransitionsAndSnapshot(t *testing.T) {
	for _, mode := range []string{protocol.ResourcePreauth, protocol.DomainAuthority} {
		t.Run(mode, func(t *testing.T) { testRegistry(t, mode) })
	}
}

func testRegistry(t *testing.T, mode string) {
	root := newActor(t, "T", "root", "root")
	s := &ledgerStub{t: t, state: make(map[string][]byte), history: make(map[string][]*queryresult.KeyModification), at: 20}
	registry := Registry{Root: protocol.Root{ApplicationKey: root.identity.ApplicationKey, Manager: root.identity.Manager}}
	invoke := func(as actor, code, method string, args ...string) []byte {
		t.Helper()
		s.method, s.args, s.creator = method, args, as.creator
		reply := registry.Invoke(s)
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
	a1 := newActor(t, "A", "a1", "delegate")
	b1 := newActor(t, "B", "b1", "buyer")
	b2 := newActor(t, "B", "b2", "buyer")
	c1 := newActor(t, "C", "c1", "owner")
	a0 := newActor(t, "A", "a0", "owner")
	invoke(a1, protocol.Unauthorized, "Initialize")
	invoke(root, "", "Initialize")
	invoke(root, protocol.StateConflict, "Initialize")
	invoke(root, protocol.InvalidSchema, "Read", "_internal")
	window := protocol.Window{NotBefore: 1, Expires: 100}
	admins := make(map[string]actor)
	for _, group := range []struct {
		id      string
		members []actor
	}{{"A", []actor{a0, a1}}, {"B", []actor{b1, b2}}, {"C", []actor{c1}}} {
		issuer := newActor(t, group.id, "issuer", "issuer")
		admins[group.id] = issuer
		admin := issuer.identity.Manager
		domain := protocol.Domain{ID: group.id, DID: "did:web:" + strings.ToLower(group.id) + ".local", Admin: admin, Registrar: admin}
		write(a1, protocol.Unauthorized, "RegisterDomain", domain)
		write(root, "", "RegisterDomain", domain)
		write(issuer, "", "RegisterIdentity", issuer.identity)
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
			write(issuer, "", "RegisterCredential", protocol.Credential{
				ID: member.identity.DID, Issuer: issuer.identity.DID, Subject: member.identity.DID,
				SubjectVersion: 1, IssuerVersion: 1, Window: window, Digest: protocol.DigestBytes([]byte(member.identity.DID)),
			})
		}
	}
	write(admins["C"], "", "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: "C", ExpectedRevision: 2}, Scope: "catalog", Subject: c1.identity.DID})
	limit := int64(100000)
	rights := protocol.Rights{Resources: []string{"catalog"}, Actions: []string{protocol.QuoteRead, protocol.OrderCreate},
		Audiences: []string{"C"}, Constraints: map[string]protocol.Constraint{"amount": {Max: &limit}}}
	rootIssuer := c1
	if mode == protocol.DomainAuthority {
		write(admins["A"], "", "SetDomainAuthority", protocol.AuthorityInput{Mutation: protocol.Mutation{ID: "A", ExpectedRevision: 2}, Scope: "catalog", Subject: a0.identity.DID})
		rootIssuer = a0
	}
	task := protocol.Task{ID: "task", Mode: mode, PrincipalDomain: "A", Delegate: a1.identity.DID,
		ResourceDomain: "C", ResourceOwner: c1.identity.DID, AuthorityScope: "catalog", Rights: rights, Window: window}
	write(admins["A"], "", "RegisterTask", task)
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
	write(a1, "", "RevokeGrant", protocol.Mutation{ID: "GLeaf", ExpectedRevision: 1})
	invoke(b1, "", "VerifyChainState", "G1", "20")
	write(root, protocol.Unauthorized, "RevokeGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 1})
	write(b1, protocol.Unauthorized, "SuspendGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 1})
	write(rootIssuer, protocol.StateConflict, "SuspendGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 2})
	write(rootIssuer, "", "SuspendGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 1})
	invoke(b1, protocol.AncestorInactive, "VerifyChainState", "G1", "20")
	write(rootIssuer, "", "ResumeGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 2})
	invoke(b1, "", "VerifyChainState", "G1", "20")

	link := protocol.IdentityLink{ID: "A-B", Source: a1.identity.DID, SourceVersion: 1, SourceCommitment: a1.identity.AccountCommitment,
		Target: b1.identity.DID, TargetVersion: 1, TargetCommitment: b1.identity.AccountCommitment, Window: window}
	link.ProposalDigest, _ = link.Digest()
	write(admins["A"], "", "ProposeIdentityLink", link)
	approval := protocol.LinkApproval{Mutation: protocol.Mutation{ID: link.ID, ExpectedRevision: 1}, Digest: link.ProposalDigest}
	write(admins["A"], protocol.Unauthorized, "ApproveIdentityLink", approval)
	write(admins["B"], "", "ApproveIdentityLink", approval)
	rotate := newActor(t, "B", "b1-next", "buyer").identity.ApplicationKey
	rotate.DID, rotate.KeyID, rotate.KeyVersion = b1.identity.DID, b1.identity.DID+"#key-2", 2
	write(b1, "", "RotateKey", protocol.RotateInput{Mutation: protocol.Mutation{ID: b1.identity.DID, ExpectedRevision: 1}, Key: rotate})
	invoke(b1, protocol.KeyVersionStale, "VerifyChainState", "G1", "20")
	raw := invoke(b1, "", "Read", "link/A-B")
	if err := protocol.Decode(raw, &link); err != nil || link.Status != protocol.Suspended {
		t.Fatalf("rotated link: %s, %v", raw, err)
	}
	g2 := makeGrant("G2", 1, a1, b2, g0)
	write(a1, "", "ReplaceGrant", protocol.ReplaceGrantInput{Mutation: protocol.Mutation{ID: "G1", ExpectedRevision: 1}, Replacement: g2})
	if !strings.Contains(string(s.event), `"id":"G1","status":"REVOKED"`) || !strings.Contains(string(s.event), `"id":"G2","status":"ACTIVE"`) {
		t.Fatalf("replacement event: %s", s.event)
	}
	invoke(b2, "", "VerifyChainState", "G2", "20")
	invoke(b2, protocol.GrantExpired, "VerifyChainState", "G2", "100")
	write(root, "", "SetDomainStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: "B", ExpectedRevision: 2}, Status: protocol.Suspended})
	invoke(b2, protocol.DomainInactive, "VerifyChainState", "G2", "20")
	var history []protocol.HistoryEntry
	raw = invoke(root, "", "GetHistoryForKey", "grant/G0")
	if err := protocol.Decode(raw, &history); err != nil || len(history) != 3 || history[2].TxID != "ResumeGrant" {
		t.Fatalf("history = %s, %v", raw, err)
	}
	write(root, "", "SetDomainStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: "B", ExpectedRevision: 3}, Status: protocol.Active})

	// Cover identity status transitions, credential revocation, certification revocation and task cancellation.
	write(root, protocol.Unauthorized, "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: protocol.Suspended})
	write(admins["B"], protocol.InvalidSchema, "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: "UNKNOWN"})
	write(admins["B"], protocol.StateConflict, "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: protocol.Active})
	write(admins["B"], "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1}, Status: protocol.Suspended})
	var event protocol.RegistryEvent
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "identity", ID: b2.identity.DID, Status: protocol.Suspended}) {
		t.Fatalf("identity suspend event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.Unauthorized, "VerifyChainState", "G2", "20")
	write(admins["B"], "", "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 2}, Status: protocol.Active})
	invoke(b2, "", "VerifyChainState", "G2", "20")

	write(admins["B"], protocol.Unauthorized, "RevokeCertification", protocol.Mutation{ID: "cert-B", ExpectedRevision: 1})
	write(root, "", "RevokeCertification", protocol.Mutation{ID: "cert-B", ExpectedRevision: 1})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "certification", ID: "cert-B", Status: protocol.Revoked}) {
		t.Fatalf("certification revoke event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.DomainInactive, "VerifyChainState", "G2", "20")
	replacementCert, err := protocol.SignCertification(root.key, root.identity.KeyID, protocol.CertificationClaims{
		ID: "cert-B-2", Issuer: root.identity.DID, Domain: "B", Window: window,
		Scopes: []protocol.IssuerScope{{Issuer: admins["B"].identity.DID, KeyVersion: 1, Claims: []string{"domain", "role"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	write(root, "", "CertifyDomain", protocol.CertifyDomainInput{Domain: "B", Token: replacementCert, ExpectedRevision: 4})
	invoke(b2, "", "VerifyChainState", "G2", "20")

	write(root, protocol.Unauthorized, "RevokeCredential", protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1})
	write(admins["B"], "", "RevokeCredential", protocol.Mutation{ID: b2.identity.DID, ExpectedRevision: 1})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "credential", ID: b2.identity.DID, Status: protocol.Revoked}) {
		t.Fatalf("credential revoke event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.Unauthorized, "VerifyChainState", "G2", "20")

	write(admins["B"], protocol.Unauthorized, "CancelTask", protocol.Mutation{ID: task.ID, ExpectedRevision: 1})
	write(admins["A"], "", "CancelTask", protocol.Mutation{ID: task.ID, ExpectedRevision: 1})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "task", ID: task.ID, Status: protocol.Cancelled}) {
		t.Fatalf("task cancel event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.GrantExpired, "VerifyChainState", "G2", "20")

	write(c1, "", "RevokeGrant", protocol.Mutation{ID: "G0", ExpectedRevision: 3})
	if err := protocol.Decode(s.event, &event); err != nil || len(event.Changes) != 1 ||
		event.Changes[0] != (protocol.RegistryChange{Kind: "grant", ID: "G0", Status: protocol.Revoked}) {
		t.Fatalf("revoke event = %s, %v", s.event, err)
	}
	invoke(b2, protocol.AncestorInactive, "VerifyChainState", "G2", "20")
	write(b2, "", "RevokeGrant", protocol.Mutation{ID: "G2", ExpectedRevision: 1})
}
