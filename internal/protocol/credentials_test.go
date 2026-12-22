package protocol

import (
	"crypto/ecdsa"
	"strings"
	"testing"
)

func TestManagementBinding(t *testing.T) {
	manager := Management{Organization: "library", SubjectDigest: DigestBytes([]byte("registrar"))}
	raw, err := MarshalCanonical(manager)
	if err != nil || !manager.Valid() || string(raw) != `{"organization":"library","subjectDigest":"`+manager.SubjectDigest+`"}` {
		t.Fatalf("unexpected binding: %s %v", raw, err)
	}
	for _, invalid := range []Management{{SubjectDigest: manager.SubjectDigest}, {Organization: "library", SubjectDigest: "registrar"}} {
		if invalid.Valid() {
			t.Fatal("accepted incomplete management binding")
		}
	}
}

func fixtureKey(t *testing.T, name string) (*ecdsa.PrivateKey, ApplicationKey, []byte) {
	t.Helper()
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	did := "did:web:127.0.0.1%3A18100:subjects:" + name
	kid := did + "#key-1"
	doc, err := NewDIDDocument(did, kid, &key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := MarshalCanonical(doc)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := EncodePublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return key, ApplicationKey{did, kid, 1, DigestBytes(raw), pub}, raw
}

func TestIdentityRequiresTrustedIssuerSignature(t *testing.T) {
	issuer, record, _ := fixtureKey(t, "IA")
	other, _, _ := fixtureKey(t, "IB")
	holder, subject, _ := fixtureKey(t, "A1")
	jwk, err := JWK(&holder.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	claims := IdentityClaims{
		ID: "credential", Issuer: record.DID, Subject: subject.DID, IssuerVersion: 1, SubjectVersion: 1,
		Window: Window{NotBefore: 1, Expires: 100}, Confirmation: Confirmation{JWK: jwk},
	}
	scope := IssuerScope{Issuer: record.DID, KeyVersion: 1, Claims: []string{"domain", "role"}}
	cache := NewSignatureCache(8)
	for _, test := range []struct {
		key  *ecdsa.PrivateKey
		want string
	}{{issuer, "ALLOW"}, {other, Unauthorized}} {
		material, err := SignIdentity(test.key, record.KeyID, claims, map[string]string{"domain": "A", "role": "delegate"})
		if err != nil {
			t.Fatal(err)
		}
		presentation, err := material.Present("domain", "role")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyIdentity(presentation, record, &issuer.PublicKey, scope, cache); CodeOf(err) != test.want {
			t.Fatalf("expected %s, got %v", test.want, err)
		}
	}
}

func TestDIDPurposeAndDigest(t *testing.T) {
	key, record, doc := fixtureKey(t, "root")
	if pub, err := VerifyDIDDocument(doc, record, AssertionMethod); err != nil || !key.PublicKey.Equal(pub) {
		t.Fatalf("assertion method: %v", err)
	}
	if _, err := VerifyDIDDocument([]byte("{}"), record, AssertionMethod); CodeOf(err) != DIDDocumentMismatch {
		t.Fatalf("tampered document: %v", err)
	}
	if _, err := VerifyDIDDocument(doc, record, "keyAgreement"); CodeOf(err) != DIDKeyPurposeInvalid {
		t.Fatalf("wrong purpose: %v", err)
	}
	endpoint, err := DIDWebURL(record.DID)
	if err != nil || endpoint.String() != "https://127.0.0.1:18100/subjects/root/did.json" {
		t.Fatalf("DID endpoint = %v, %v", endpoint, err)
	}
}

func TestIdentityDisclosureAfterCertificationNarrowing(t *testing.T) {
	issuer, anchor, _ := fixtureKey(t, "issuer")
	holder, subject, _ := fixtureKey(t, "agent")
	jwk, err := JWK(&holder.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	claims := IdentityClaims{ID: "cred", Issuer: anchor.DID, Subject: subject.DID, SubjectVersion: 1,
		IssuerVersion: 1, Window: Window{1, 100}, Confirmation: Confirmation{JWK: jwk}}
	material, err := SignIdentity(issuer, anchor.KeyID, claims, map[string]string{"domain": "B", "role": "agent", "department": "purchasing"})
	if err != nil {
		t.Fatal(err)
	}
	full, err := material.Present("department", "role", "domain")
	if err != nil {
		t.Fatal(err)
	}
	minimal, err := material.Present("role", "domain")
	if err != nil {
		t.Fatal(err)
	}
	if IssuerJWT(full) != IssuerJWT(minimal) {
		t.Fatal("disclosure changed anchor")
	}
	cache := NewSignatureCache(1)
	all := IssuerScope{anchor.DID, 1, []string{"domain", "role", "department"}}
	if _, err := VerifyIdentity(full, anchor, &issuer.PublicKey, all, cache); err != nil {
		t.Fatal(err)
	}
	all.Claims = []string{"domain", "role"}
	if _, err := VerifyIdentity(full, anchor, &issuer.PublicKey, all, cache); CodeOf(err) != IssuerScopeInvalid {
		t.Fatalf("cached verification bypassed scope: %v", err)
	}
	binding := BindingClaims{Nonce: GenerateNonce(), Audience: "C", ChallengeID: "challenge", RequestHash: "request", ChainHash: "chain", IssuedAt: 5}
	bound, err := BindPresentation(minimal, holder, subject.KeyID, binding)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := VerifyIdentity(bound, anchor, &issuer.PublicKey, all, cache)
	if err != nil {
		t.Fatal(err)
	}
	if err := verified.VerifyBinding(subject, &holder.PublicKey, binding, Window{4, 9}, 5); err != nil {
		t.Fatal(err)
	}
	binding.ChainHash = "another"
	if err := verified.VerifyBinding(subject, &holder.PublicKey, binding, Window{4, 9}, 5); CodeOf(err) != Unauthorized {
		t.Fatalf("tampered binding: %v", err)
	}
	tampered := strings.Replace(minimal, material.Disclosures["role"], material.Disclosures["domain"], 1)
	if _, err := VerifyIdentity(tampered, anchor, &issuer.PublicKey, all, cache); err == nil {
		t.Fatal("accepted tampered disclosure")
	}
	other, _, _ := fixtureKey(t, "other")
	anchor.PublicKey, _ = EncodePublicKey(&other.PublicKey)
	if _, err := VerifyIdentity(minimal, anchor, &other.PublicKey, all, cache); CodeOf(err) != Unauthorized {
		t.Fatalf("cache reused across public keys: %v", err)
	}
	if cache.recency.Len() != 1 {
		t.Fatal("signature cache exceeded capacity")
	}
}

func TestGrantAttenuation(t *testing.T) {
	cap := int64(100000)
	expanded := int64(120000)
	role := "buyer"
	parent := Grant{GrantClaims: GrantClaims{ID: "p", Subject: "A", SubjectCredential: "cred", TaskID: "task",
		TaskDigest: DigestBytes([]byte("task")), Depth: 2, Window: Window{1, 99},
		Rights: Rights{[]string{"one", "two"}, []string{"read", "write"}, []string{"C"},
			map[string]Constraint{"business.amount": {Max: &cap}, "disclosed.role": {In: []string{role, "delegate"}}}}},
		Digest: DigestBytes([]byte("p"))}
	child := parent.GrantClaims
	child.ID, child.ParentID, child.ParentDigest = "child", parent.ID, parent.Digest
	child.Issuer, child.IssuerCredential, child.Depth = parent.Subject, parent.SubjectCredential, 1
	child.Rights = Rights{[]string{"one"}, []string{"write"}, []string{"C"},
		map[string]Constraint{"business.amount": {Max: &cap}, "disclosed.role": {Equal: &role}}}
	if err := child.CheckParent(parent); err != nil {
		t.Fatal(err)
	}
	child.Rights.Constraints["business.amount"] = Constraint{Max: &expanded}
	if err := child.CheckParent(parent); CodeOf(err) != DelegationExpansion {
		t.Fatalf("expanded cap: %v", err)
	}
	child.Rights.Constraints["business.amount"] = Constraint{Max: &cap}
	child.Window.Expires = parent.Window.Expires + 1
	if err := child.CheckParent(parent); CodeOf(err) != DelegationExpansion {
		t.Fatalf("expanded window: %v", err)
	}
	child.Window = parent.Window
	child.Rights.Actions = []string{"read", "write", "risk.set"}
	if err := child.CheckParent(parent); CodeOf(err) != DelegationExpansion {
		t.Fatalf("expanded actions: %v", err)
	}
	child.Rights.Actions = []string{"write"}
	child.ParentDigest = DigestBytes([]byte("another"))
	if err := child.CheckParent(parent); CodeOf(err) != PathInvalid {
		t.Fatalf("spliced path: %v", err)
	}
}

func TestCompactBudgets(t *testing.T) {
	key, record, _ := fixtureKey(t, "signer")
	if token, err := Sign(key, record.KeyID, TypeGrant, strings.Repeat("x", 200<<10)); CodeOf(err) != InvalidSchema || token != "" {
		t.Fatalf("oversize encoded JWS: %d, %v", len(token), err)
	}
	binding := BindingClaims{Nonce: GenerateNonce()}
	sample, err := BindPresentation("~", key, record.KeyID, binding)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{MaxJSONBytes, MaxJSONBytes + 1} {
		material := IdentityMaterial{IssuerJWT: "x", Disclosures: map[string]string{"role": strings.Repeat("x", n-3)}}
		presentation, err := material.Present("role")
		if (err == nil) != (n == MaxJSONBytes) || err == nil && len(presentation) != n {
			t.Fatalf("presentation length %d: %d %v", n, len(presentation), err)
		}
		bound, err := BindPresentation(strings.Repeat("x", n-len(sample))+"~", key, record.KeyID, binding)
		if (err == nil) != (n == MaxJSONBytes) || err == nil && len(bound) != n {
			t.Fatalf("bound length %d: %d %v", n, len(bound), err)
		}
	}
}

func TestCompactGrantRoundTrip(t *testing.T) {
	key, record, _ := fixtureKey(t, "signer")
	grant := GrantClaims{
		ID: "grant", Issuer: record.DID, Subject: "holder", IssuerCredential: "owner", SubjectCredential: "holder",
		TaskID: "task", TaskDigest: DigestBytes([]byte("task")), Window: Window{1, 99},
		Rights: Rights{Resources: []string{"record"}, Actions: []string{"read"}, Audiences: []string{"host"},
			Constraints: map[string]Constraint{"request.note": {In: []string{"x"}}}},
	}
	sample, err := SignGrant(key, record.KeyID, grant)
	if err != nil {
		t.Fatal(err)
	}
	// JOSE header and ES256 signature lengths are fixed for this signer.
	// Fill the largest payload representable by the remaining base64url budget.
	payload := strings.Split(sample, ".")[1]
	remaining := MaxJSONBytes - len(sample) + len(payload)
	padding := base64URL.DecodedLen(remaining) - base64URL.DecodedLen(len(payload))
	note := grant.Rights.Constraints["request.note"].In
	note[0] += strings.Repeat("x", padding)
	token, err := SignGrant(key, record.KeyID, grant)
	if err != nil || len(token) < MaxJSONBytes-1 {
		t.Fatal(len(token), err)
	}
	var decoded GrantClaims
	if err := VerifySignature(token, TypeGrant, record, &key.PublicKey, nil, &decoded); err != nil || !sameDigest(decoded, grant) {
		t.Fatal("valid compact grant did not round-trip", err)
	}
	note[0] += "x"
	if token, err := SignGrant(key, record.KeyID, grant); CodeOf(err) != InvalidSchema || token != "" {
		t.Fatalf("oversized grant: %d, %v", len(token), err)
	}
}
