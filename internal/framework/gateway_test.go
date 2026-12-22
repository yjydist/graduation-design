package framework

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"testing"
	"time"

	"grad/internal/protocol"
)

// Exercise the real challenge, snapshot and signature path with an in-memory
// document registry and a completely different transaction (archive a file).
type documentRegistry struct {
	records   map[string]any
	documents map[string][]byte
}

func (r documentRegistry) ResolveDID(_ context.Context, did string) ([]byte, error) {
	return r.documents[did], nil
}

func (r documentRegistry) Read(_ context.Context, key string) ([]byte, error) {
	return protocol.MarshalCanonical(r.records[key])
}

func (r documentRegistry) Verify(ctx context.Context, id string, now int64) (VerificationResult, error) {
	view, err := protocol.ReadChainSnapshot(func(key string) ([]byte, error) {
		return r.Read(ctx, key)
	}, id, now)
	return VerificationResult{Snapshot: view}, err
}

type editorWallet struct {
	WalletStore
	materials map[string]json.RawMessage
}

func (w editorWallet) PutMaterial(_ context.Context, key string, data json.RawMessage) error {
	w.materials[key] = data
	return nil
}

type archiveStore struct {
	challenge protocol.Challenge
	audit     []Decision
	writes    int
}

func (s *archiveStore) PutChallenge(_ context.Context, c protocol.Challenge) error {
	s.challenge = c
	return nil
}

func (s *archiveStore) Challenge(_ context.Context, id string) (protocol.Challenge, error) {
	if id != s.challenge.ID {
		return protocol.Challenge{}, protocol.Reject(protocol.Unauthorized, id)
	}
	return s.challenge, nil
}

func (s *archiveStore) RecordDecision(_ context.Context, d Decision) error {
	s.audit = append(s.audit, d)
	return nil
}

func (s *archiveStore) CommitAccess(ctx context.Context, c protocol.Challenge, _ int64, d Decision, _ func() time.Time, _ string, authorize AuthorizedWrite) (Outcome, error) {
	s.challenge = protocol.Challenge{}
	d.Risk = "DRAFT"
	receipt, err := authorize(func(_ context.Context, req protocol.AccessRequest, _ Decision) (Operation, error) {
		return Operation{
			Facts: protocol.Attributes{"file": req.Resource},
			Apply: func() (json.RawMessage, error) {
				s.writes++
				return json.RawMessage(`"archived"`), nil
			},
		}, nil
	}, &d)
	d.Allow, d.Code = err == nil, protocol.CodeOf(err)
	s.RecordDecision(ctx, d)
	return Outcome{Decision: d, Receipt: receipt}, err
}

type archivePolicy bool

func (open archivePolicy) Authorize(_ context.Context, input map[string]any) error {
	if !open || input["action"] != "archive" || input["role"] != "editor" || input["risk"] != "DRAFT" || input["business"].(protocol.Attributes)["file"] != "report" {
		return protocol.Reject(protocol.PolicyDenied, "report")
	}
	return nil
}

func TestIndependentGateway(t *testing.T) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	r := documentRegistry{records: map[string]any{}, documents: map[string][]byte{}}
	generate := func(id string) (*ecdsa.PrivateKey, protocol.ApplicationKey) {
		key, err := protocol.GenerateKey()
		check(err)
		did := "did:web:example.org:" + id
		kid := did + "#key-1"
		doc, err := protocol.NewDIDDocument(did, kid, &key.PublicKey)
		check(err)
		raw, err := protocol.MarshalCanonical(doc)
		check(err)
		r.documents[did] = raw
		pub, err := protocol.EncodePublicKey(&key.PublicKey)
		check(err)
		return key, protocol.ApplicationKey{DID: did, KeyID: kid, KeyVersion: 1, DocumentDigest: protocol.DigestBytes(raw), PublicKey: pub}
	}
	rootKey, root := generate("root")
	issuerKey, issuer := generate("authority")
	ownerKey, owner := generate("owner")
	editorKey, editor := generate("editor")
	active := protocol.State{Status: protocol.Active, Revision: 1}
	window := protocol.Window{NotBefore: 1, Expires: 100}
	r.records[protocol.RootKey] = protocol.Root{ApplicationKey: root, Modes: []string{protocol.ResourcePreauth}}
	r.records["domain/team"] = protocol.Domain{ID: "team", Certification: "cert", Authorities: map[string]string{"files": owner.DID}, State: active}
	cert := protocol.CertificationClaims{ID: "cert", Issuer: root.DID, Domain: "team", Window: window, Scopes: []protocol.IssuerScope{{Issuer: issuer.DID, KeyVersion: 1, Claims: []string{"role", "domain"}}}}
	signed, err := protocol.SignCertification(rootKey, root.KeyID, cert)
	check(err)
	r.records["certification/cert"] = protocol.Certification{CertificationClaims: cert, Digest: protocol.DigestBytes([]byte(signed)), State: active}
	present := func(role string, key protocol.ApplicationKey, private *ecdsa.PrivateKey) string {
		r.records["identity/"+key.DID] = protocol.Identity{ApplicationKey: key, Domain: "team", Role: role, State: active}
		jwk, err := protocol.JWK(&private.PublicKey)
		check(err)
		claims := protocol.IdentityClaims{ID: role, Issuer: issuer.DID, Subject: key.DID, IssuerVersion: 1, SubjectVersion: 1, Window: window, Confirmation: protocol.Confirmation{JWK: jwk}}
		material, err := protocol.SignIdentity(issuerKey, issuer.KeyID, claims, map[string]string{"domain": "team", "role": role})
		check(err)
		r.records["credential/"+role] = protocol.Credential{ID: role, Issuer: issuer.DID, Subject: key.DID, IssuerVersion: 1, SubjectVersion: 1, Window: window, Digest: protocol.DigestBytes([]byte(material.IssuerJWT)), State: active}
		raw, err := material.Present("domain", "role")
		check(err)
		return raw
	}
	r.records["identity/"+issuer.DID] = protocol.Identity{ApplicationKey: issuer, Domain: "team", Role: "issuer", State: active}
	ancestor, leaf := present("owner", owner, ownerKey), present("editor", editor, editorKey)
	rights := protocol.Rights{Resources: []string{"report"}, Actions: []string{"archive"}, Audiences: []string{"vault"}}
	task := protocol.Task{ID: "task", Mode: protocol.ResourcePreauth, PrincipalDomain: "team", ResourceDomain: "team", ResourceOwner: owner.DID, AuthorityScope: "files", Delegate: editor.DID, Rights: rights, Window: window, State: active}
	r.records["task/task"] = task
	digest, err := task.Digest()
	check(err)
	grant := protocol.GrantClaims{ID: "grant", Issuer: owner.DID, Subject: editor.DID, IssuerCredential: "owner", SubjectCredential: "editor", TaskID: task.ID, TaskDigest: digest, Window: window, Rights: rights}
	token, err := protocol.SignGrant(ownerKey, owner.KeyID, grant)
	check(err)
	r.records["grant/grant"] = protocol.Grant{GrantClaims: grant, Digest: protocol.DigestBytes([]byte(token)), State: active}

	// Present only the grant the editor's node checked against the registry.
	wallet := editorWallet{materials: map[string]json.RawMessage{}}
	node := Node{Domain: "team", Wallet: wallet, Registry: r}
	check(node.ReceiveGrant(ctx, protocol.GrantInput{Claims: grant, Token: token}))
	var received protocol.GrantInput
	check(protocol.Decode(wallet.materials["grant/"+grant.ID], &received))

	store := &archiveStore{}
	gw := Gateway{Store: store, State: r, Verifier: protocol.EvidenceVerifier{RootDocument: r.documents[root.DID], DIDs: r}, Audience: "vault", Clock: func() time.Time { return time.Unix(10, 0) }}
	req := protocol.AccessRequest{TaskID: task.ID, Audience: gw.Audience, Resource: "report", Action: "archive"}
	hash, err := protocol.Digest(req)
	check(err)
	for i, want := range []string{"ALLOW", protocol.PolicyDenied} {
		gw.Policy = archivePolicy(i == 0)
		c, err := gw.Challenge(ctx, protocol.ChallengeRequest{Actor: editor.DID, TaskID: task.ID, Audience: gw.Audience, RequestHash: hash})
		check(err)
		proof := protocol.AccessEvidence{Request: req, Task: task, ChallengeID: c.ID, LeafID: received.Claims.ID, Grants: []string{received.Token}, Ancestors: map[string]string{"owner": ancestor}, Certifications: map[string]string{"cert": signed}}
		binding, err := proof.BindingFor(c)
		check(err)
		binding.IssuedAt = 10
		proof.LeafPresentation, err = protocol.BindPresentation(leaf, editorKey, editor.KeyID, binding)
		check(err)
		out, err := gw.Execute(ctx, proof)
		if protocol.CodeOf(err) != want || out.Allow != (i == 0) || (len(out.Receipt) > 0) != (i == 0) || store.writes != 1 || len(store.audit) != i+1 || store.audit[i].Code != want || store.audit[i].Actor != editor.DID || store.audit[i].GrantID != grant.ID {
			t.Fatalf("want %s, writes=%d audit=%+v result=%+v err=%v", want, store.writes, store.audit, out, err)
		}
	}

	task.Status = protocol.Cancelled
	r.records["task/task"] = task
	gw.Clock = func() time.Time { return time.Unix(window.Expires, 0) }
	c, err := gw.Challenge(ctx, protocol.ChallengeRequest{Actor: editor.DID, TaskID: task.ID, Audience: gw.Audience, RequestHash: hash})
	check(err)
	out, err := gw.Execute(ctx, protocol.AccessEvidence{Request: req, ChallengeID: c.ID, LeafID: grant.ID})
	if protocol.CodeOf(err) != protocol.TaskCancelled || out.Code != protocol.TaskCancelled || store.writes != 1 ||
		len(store.audit) != 3 || store.audit[2].Code != protocol.TaskCancelled {
		t.Fatalf("cancelled at expiry: %+v %v", out, err)
	}
}
