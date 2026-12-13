package protocol

import (
	"context"
	"errors"
	"testing"
)

// This fixture runs the verifier against the same serialized records used by the chaincode.
func TestSnapshotAndEvidence(t *testing.T) {
	rootKey, root, rootDoc := fixtureKey(t, "root")
	issuerKey, issuer, issuerDoc := fixtureKey(t, "authority")
	holderKey, holder, holderDoc := fixtureKey(t, "holder")
	active := State{Active, 1}
	window := Window{1, 99}
	rights := Rights{Resources: []string{"record"}, Actions: []string{"read"}, Audiences: []string{"host"}}
	task := Task{ID: "task", Mode: ResourcePreauth, PrincipalDomain: "team", ResourceDomain: "team", ResourceOwner: issuer.DID, AuthorityScope: "records", Delegate: holder.DID, Rights: rights, Window: window, State: active}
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
	records := map[string]any{RootKey: Root{root, Management{}, []string{ResourcePreauth}}, "task/task": task, "domain/team": Domain{ID: "team", Authorities: map[string]string{"records": issuer.DID}, Certification: "cert", State: active}, "certification/cert": Certification{cert, DigestBytes([]byte(certification)), active}}
	materials := map[string]IdentityMaterial{}
	for id, record := range map[string]ApplicationKey{"authority": issuer, "holder": holder} {
		role := id
		if id == "authority" {
			role = "issuer"
		}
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
	grant := GrantClaims{ID: "grant", Issuer: issuer.DID, Subject: holder.DID, IssuerCredential: "authority", SubjectCredential: "holder", TaskID: "task", TaskDigest: taskDigest, Window: window, Rights: rights}
	token, err := SignGrant(issuerKey, issuer.KeyID, grant)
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
	ancestor, err := materials["authority"].Present("domain", "role")
	if err != nil {
		t.Fatal(err)
	}
	req := AccessRequest{TaskID: "task", Audience: "host", Resource: "record", Action: "read"}
	digest, err := Digest(req)
	if err != nil {
		t.Fatal(err)
	}
	challenge := Challenge{ID: GenerateNonce(), Nonce: GenerateNonce(), Window: window, ChallengeRequest: ChallengeRequest{holder.DID, req.TaskID, req.Audience, digest}}
	evidence := AccessEvidence{Request: req, Task: task, ChallengeID: challenge.ID, LeafID: "grant", Grants: []string{token}, Ancestors: map[string]string{"authority": ancestor}, Certifications: map[string]string{"cert": certification}}
	binding, err := evidence.BindingFor(challenge)
	if err != nil {
		t.Fatal(err)
	}
	binding.IssuedAt = 10
	verifier := EvidenceVerifier{RootDocument: rootDoc, Documents: NewDIDCache(4), DIDs: documentResolver(func(_ context.Context, did string) ([]byte, error) {
		if did == holder.DID {
			return holderDoc, nil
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
	if _, err := ReadChainSnapshot(get, "grant", 10); CodeOf(err) != TaskCancelled {
		t.Fatal(err)
	}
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
