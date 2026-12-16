package protocol

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
)

// This fixture runs the verifier against the same serialized records used by the chaincode.
func TestSnapshotAndEvidence(t *testing.T) {
	rootKey, root, rootDoc := fixtureKey(t, "root")
	issuerKey, issuer, issuerDoc := fixtureKey(t, "authority")
	ownerKey, owner, ownerDoc := fixtureKey(t, "owner")
	holderKey, holder, holderDoc := fixtureKey(t, "holder")
	active := State{Active, 1}
	window := Window{1, 99}
	rights := Rights{Resources: []string{"record"}, Actions: []string{"read"}, Audiences: []string{"host"}}
	task := Task{ID: "task", Mode: ResourcePreauth, PrincipalDomain: "team", ResourceDomain: "team", ResourceOwner: owner.DID, AuthorityScope: "records", Delegate: holder.DID, Rights: rights, Window: window, State: active}
	taskDigest, err := task.Digest()
	if err != nil {
		t.Fatal(err)
	}
	scope := IssuerScope{issuer.DID, 1, []string{"role", "domain", "department"}}
	cert := CertificationClaims{"cert", root.DID, "team", window, []IssuerScope{scope}}
	certification, err := SignCertification(rootKey, root.KeyID, cert)
	if err != nil {
		t.Fatal(err)
	}
	records := map[string]any{RootKey: Root{root, Management{}, []string{ResourcePreauth}}, "task/task": task, "domain/team": Domain{ID: "team", Authorities: map[string]string{"records": owner.DID}, Certification: "cert", State: active}, "certification/cert": Certification{cert, DigestBytes([]byte(certification)), active}}
	records["identity/"+issuer.DID] = Identity{ApplicationKey: issuer, Domain: "team", Role: "issuer", State: active}
	materials := map[string]IdentityMaterial{}
	for id, record := range map[string]ApplicationKey{"owner": owner, "holder": holder} {
		role := id
		records["identity/"+record.DID] = Identity{ApplicationKey: record, Domain: "team", Role: role, State: active}
		pub, err := ParsePublicKey(record.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		jwk, err := JWK(pub)
		if err != nil {
			t.Fatal(err)
		}
		claims := IdentityClaims{id, issuer.DID, record.DID, 1, 1, window, Confirmation{jwk}}
		material, err := SignIdentity(issuerKey, issuer.KeyID, claims, map[string]string{"domain": "team", "role": role, "department": "lab"})
		if err != nil {
			t.Fatal(err)
		}
		materials[id] = material
		records["credential/"+id] = Credential{ID: id, Issuer: issuer.DID, Subject: record.DID, IssuerVersion: 1, SubjectVersion: 1, Window: window, Digest: DigestBytes([]byte(material.IssuerJWT)), State: active}
	}
	grant := GrantClaims{ID: "grant", Issuer: owner.DID, Subject: holder.DID, IssuerCredential: "owner", SubjectCredential: "holder", TaskID: "task", TaskDigest: taskDigest, Window: window, Rights: rights}
	token, err := SignGrant(ownerKey, owner.KeyID, grant)
	if err != nil {
		t.Fatal(err)
	}
	anchored := Grant{grant, DigestBytes([]byte(token)), active}
	records["grant/grant"] = anchored
	get := func(key string) ([]byte, error) {
		if records[key] == nil {
			return nil, nil
		}
		return MarshalCanonical(records[key])
	}
	snapshot, err := ReadChainSnapshot(get, "grant", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, unavailable := range []string{"domain/team", "certification/cert", "identity/" + holder.DID, "credential/holder"} {
		_, err := ReadChainSnapshot(func(key string) ([]byte, error) {
			if key == unavailable {
				return nil, errors.New("temporary read failure")
			}
			return get(key)
		}, "grant", 10)
		if CodeOf(err) != StateUnavailable {
			t.Fatalf("reading %s returned %v", unavailable, err)
		}
	}
	ancestor, err := materials["owner"].Present("domain", "role")
	if err != nil {
		t.Fatal(err)
	}
	req := AccessRequest{TaskID: "task", Audience: "host", Resource: "record", Action: "read"}
	digest, err := Digest(req)
	if err != nil {
		t.Fatal(err)
	}
	challenge := Challenge{ID: GenerateNonce(), Nonce: GenerateNonce(), Window: window, ChallengeRequest: ChallengeRequest{holder.DID, req.TaskID, req.Audience, digest}}
	evidence := AccessEvidence{Request: req, Task: task, ChallengeID: challenge.ID, LeafID: "grant", Grants: []string{token}, Ancestors: map[string]string{"owner": ancestor}, Certifications: map[string]string{"cert": certification}}
	binding, err := evidence.BindingFor(challenge)
	if err != nil {
		t.Fatal(err)
	}
	binding.IssuedAt = 10
	verifier := EvidenceVerifier{RootDocument: rootDoc, Documents: NewDIDCache(4), DIDs: documentResolver(func(_ context.Context, did string) ([]byte, error) {
		if did == holder.DID {
			return holderDoc, nil
		}
		if did == owner.DID {
			return ownerDoc, nil
		}
		return issuerDoc, nil
	})}
	for _, present := range [][]string{{"domain", "role", "department"}, {"domain", "role"}} {
		leaf, err := materials["holder"].Present(present...)
		if err != nil {
			t.Fatal(err)
		}
		evidence.LeafPresentation, err = BindPresentation(leaf, holderKey, holder.KeyID, binding)
		if err != nil {
			t.Fatal(err)
		}
		access, err := verifier.Verify(t.Context(), evidence, challenge, snapshot, 10)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := access.Disclosed["department"]; ok != (len(present) == 3) {
			t.Fatalf("unexpected disclosures %v", access.Disclosed)
		}
	}
	task.Status = Cancelled
	records["task/task"] = task
	for _, now := range []int64{98, 99, 100} {
		if _, err := ReadChainSnapshot(get, "grant", now); CodeOf(err) != TaskCancelled {
			t.Fatalf("at %d: %v", now, err)
		}
	}
	_, err = ReadChainSnapshot(func(key string) ([]byte, error) {
		if key == "task/task" {
			return nil, errors.New("task read failed")
		}
		return get(key)
	}, "grant", 99)
	if CodeOf(err) != StateUnavailable {
		t.Fatal("expiry hid ledger failure", err)
	}
	anchored.Status = Suspended
	records["grant/grant"] = anchored
	if _, err := ReadChainSnapshot(get, "grant", 99); CodeOf(err) != AncestorInactive {
		t.Fatal("expiry or cancellation hid suspension", err)
	}
	anchored.Status = Active
	anchored.Issuer = anchored.Subject
	records["grant/grant"] = anchored
	if _, err := ReadChainSnapshot(get, "grant", 10); CodeOf(err) != PathInvalid {
		t.Fatal(err)
	}
}

func TestConstraintOperatorPairs(t *testing.T) {
	n := int64(2)
	value := "x"
	limits := []Constraint{{Min: &n}, {Max: &n}, {In: []string{value}}, {Equal: &value}, {Min: &n, Max: &n}, {Equal: &value, In: []string{value, "y"}}}
	// Rows represent children. Columns represent their candidate parents.
	expected := []string{"100000", "010000", "001101", "001101", "110010", "001101"}
	for i, child := range limits {
		for j, parent := range limits {
			if child.within(parent) != (expected[i][j] == '1') {
				t.Errorf("child %d, parent %d", i, j)
			}
		}
	}
}

func TestRootRulesRequireBothCodeAndChannelApproval(t *testing.T) {
	task := Task{ResourceOwner: "owner", AuthorityScope: "scope"}
	principal := Domain{Authorities: map[string]string{"scope": "admin"}}
	resource := Domain{Authorities: map[string]string{"scope": "owner"}}
	root := Root{Modes: RootModes()}
	for mode, want := range map[string]string{ResourcePreauth: "owner", DomainAuthority: "admin"} {
		task.Mode = mode
		if got := root.AuthorizedIssuer(task, principal, resource); got != want {
			t.Fatalf("%s: got %q", mode, got)
		}
	}
	root.Modes = []string{"unknown"}
	if root.AuthorizedIssuer(task, principal, resource) != "" {
		t.Fatal("accepted disabled mode")
	}
	task.Mode = "unknown"
	if root.AuthorizedIssuer(task, principal, resource) != "" {
		t.Fatal("accepted unknown mode")
	}
}

func TestAccessRequestWireAudience(t *testing.T) {
	raw := []byte(`{"action":"read","attributes":{"quantity":1},"aud":"C","idempotencyKey":"k","resource":"record","taskId":"t"}`)
	var request AccessRequest
	if err := Decode(raw, &request); err != nil || request.Audience != "C" {
		t.Fatal(request, err)
	}
	encoded, err := MarshalCanonical(request)
	if err != nil || string(encoded) != string(raw) {
		t.Fatal(string(encoded), err)
	}
	if err := Decode([]byte(`{"audience":"C"}`), &request); CodeOf(err) != InvalidSchema {
		t.Fatal(err)
	}
}

func TestLargeEnumerationSubset(t *testing.T) {
	members := make([]string, 8192)
	for i := range members {
		members[i] = strconv.Itoa(i)
	}
	parent := Rights{Resources: []string{"r"}, Actions: []string{"a"}, Audiences: []string{"C"}, Constraints: map[string]Constraint{"request.id": {In: members}}}
	child := parent
	values := slices.Clone(members)
	slices.Reverse(values)
	child.Constraints = map[string]Constraint{"request.id": {In: values}}
	if !child.Within(parent) {
		t.Fatal("permutation rejected")
	}
	values[len(values)-1] = "extra"
	if child.Within(parent) {
		t.Fatal("expansion accepted")
	}
}

func BenchmarkEnumerationSubset(b *testing.B) {
	for _, size := range []int{1, 256, 1024, 4096, 8192} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			values := make([]string, size)
			for i := range values {
				values[i] = strconv.Itoa(i)
			}
			parent := Rights{Resources: []string{"r"}, Actions: []string{"a"}, Audiences: []string{"C"}, Constraints: map[string]Constraint{"request.id": {In: values}}}
			wire, err := MarshalCanonical(parent)
			if err != nil {
				b.Fatal(err)
			}
			var child Rights
			if err := Decode(wire, &child); err != nil {
				b.Fatal(err)
			}
			slices.Reverse(child.Constraints["request.id"].In)
			b.ReportAllocs()
			for b.Loop() {
				if !child.Within(parent) {
					b.Fatal("permutation rejected")
				}
			}
		})
	}
}
