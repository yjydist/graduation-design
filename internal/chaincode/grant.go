package chaincode

import "grad/internal/protocol"

func (tx *transaction) registerTask(task protocol.Task) error {
	principal, err := read[protocol.Domain](tx.stub, "domain/"+task.PrincipalDomain)
	if err != nil {
		return err
	}
	if tx.caller != principal.Admin || principal.Status != protocol.Active {
		return protocol.Reject(protocol.Unauthorized, task.ID)
	}
	resource, err := read[protocol.Domain](tx.stub, "domain/"+task.ResourceDomain)
	if err != nil {
		return err
	}
	delegate, err := read[protocol.Identity](tx.stub, "identity/"+task.Delegate)
	if err != nil {
		return err
	}
	issuer := tx.root.AuthorizedIssuer(task, principal, resource)
	if issuer != "" && issuer == task.Delegate {
		return protocol.Reject(protocol.PathInvalid, task.ID)
	}
	if resource.Status != protocol.Active || delegate.Status != protocol.Active || delegate.Domain != principal.ID ||
		issuer == "" || !task.Window.Valid() || !task.Window.Current(tx.at) || !task.Rights.Valid() {
		return protocol.Reject(protocol.InvalidSchema, task.ID)
	}
	if err := tx.vacant("task/" + task.ID); err != nil {
		return err
	}
	task.State = initialState()
	return tx.write("task", task.ID, task.Status, task)
}

func (tx *transaction) cancelTask(input protocol.Mutation) error {
	task, err := read[protocol.Task](tx.stub, "task/"+input.ID)
	if err != nil {
		return err
	}
	domain, err := read[protocol.Domain](tx.stub, "domain/"+task.PrincipalDomain)
	if err != nil {
		return err
	}
	if tx.caller != domain.Admin {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	if err := changeState(&task.State, input.ExpectedRevision, protocol.Cancelled, input.ID); err != nil {
		return err
	}
	return tx.write("task", task.ID, task.Status, task)
}

func (tx *transaction) checkNewGrant(input protocol.GrantInput) (protocol.Grant, error) {
	candidate := input.Claims
	grant := protocol.Grant{GrantClaims: candidate, Digest: protocol.DigestBytes([]byte(input.Token)), State: initialState()}
	if err := candidate.Validate(); err != nil || !protocol.ValidRecordID(candidate.ID) {
		return grant, protocol.Reject(protocol.InvalidSchema, candidate.ID)
	}
	issuer, err := read[protocol.Identity](tx.stub, "identity/"+candidate.Issuer)
	if err != nil {
		return grant, err
	}
	if tx.caller != issuer.Manager || tx.caller.Organization == tx.root.Manager.Organization {
		return grant, protocol.Reject(protocol.Unauthorized, candidate.ID)
	}
	pub, err := protocol.ParsePublicKey(issuer.PublicKey)
	if err != nil {
		return grant, err
	}
	var signed protocol.GrantClaims
	if err := protocol.VerifySignature(input.Token, protocol.TypeGrant, issuer.ApplicationKey, pub, nil, &signed); err != nil {
		return grant, err
	}
	want, wantErr := protocol.Digest(candidate)
	got, gotErr := protocol.Digest(signed)
	if wantErr != nil || gotErr != nil || want != got {
		return grant, protocol.Reject(protocol.PathInvalid, candidate.ID)
	}
	grantKey := "grant/" + candidate.ID
	if err := tx.vacant(grantKey); err != nil {
		return grant, err
	}
	wire, err := protocol.MarshalCanonical(grant)
	if err != nil {
		return grant, err
	}
	// Simulate the candidate write while checking the complete ancestry in the
	// current transaction. The actual write occurs only after validation.
	get := func(key string) ([]byte, error) {
		if key == grantKey {
			return wire, nil
		}
		return tx.stub.GetState(key)
	}
	snapshot, err := protocol.ReadChainSnapshot(get, candidate.ID, tx.at)
	if err != nil {
		return grant, err
	}
	// Active grants, domains and identities may be suspended and resumed.
	// Reserve future revision digits in the projected snapshot.
	for id, domain := range snapshot.Domains {
		domain.Revision = ^uint64(0)
		snapshot.Domains[id] = domain
	}
	for id, identity := range snapshot.Identities {
		identity.Revision = ^uint64(0)
		snapshot.Identities[id] = identity
	}
	for i := range snapshot.Grants {
		snapshot.Grants[i].Revision = ^uint64(0)
	}
	_, err = protocol.MarshalCanonical(snapshot)
	return grant, err
}

func (tx *transaction) registerGrant(input protocol.GrantInput) error {
	grant, err := tx.checkNewGrant(input)
	if err != nil {
		return err
	}
	return tx.write("grant", grant.ID, grant.Status, grant)
}

func (tx *transaction) grantStatus(method string, input protocol.Mutation) error {
	grant, err := read[protocol.Grant](tx.stub, "grant/"+input.ID)
	if err != nil {
		return err
	}
	if tx.caller.Organization == tx.root.Manager.Organization {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	issuer, err := read[protocol.Identity](tx.stub, "identity/"+grant.Issuer)
	if err != nil {
		return err
	}
	if method != "RevokeGrant" {
		domain, err := read[protocol.Domain](tx.stub, "domain/"+issuer.Domain)
		if err != nil {
			return err
		}
		if err := tx.activeManager(domain, issuer.Manager); err != nil {
			return err
		}
	}
	status := protocol.Revoked
	switch method {
	case "SuspendGrant":
		status = protocol.Suspended
		if grant.Status != protocol.Active {
			return protocol.Reject(protocol.StateConflict, input.ID)
		}
	case "ResumeGrant":
		status = protocol.Active
		if grant.Status != protocol.Suspended || !grant.Window.Current(tx.at) {
			return protocol.Reject(protocol.StateConflict, input.ID)
		}
	case "RevokeGrant":
		if err := tx.authorizeRevocation(grant); err != nil {
			return err
		}
	}
	if err := changeState(&grant.State, input.ExpectedRevision, status, input.ID); err != nil {
		return err
	}
	return tx.write("grant", grant.ID, grant.Status, grant)
}

// authorizeRevocation distinguishes missing authority from unavailable ledger state.
func (tx *transaction) authorizeRevocation(grant protocol.Grant) error {
	task, err := read[protocol.Task](tx.stub, "task/"+grant.TaskID)
	if err != nil {
		return err
	}
	resource, err := read[protocol.Domain](tx.stub, "domain/"+task.ResourceDomain)
	if err != nil {
		return err
	}
	root := grant
	for i := 0; root.ParentID != "" && i < protocol.MaxDepth; i++ {
		root, err = read[protocol.Grant](tx.stub, "grant/"+root.ParentID)
		if err != nil {
			return err
		}
	}
	for _, id := range []string{grant.Subject, grant.Issuer, root.Issuer, resource.Authorities[task.AuthorityScope]} {
		if id == "" {
			continue
		}
		subject, err := read[protocol.Identity](tx.stub, "identity/"+id)
		if err != nil {
			return err
		}
		if subject.Manager == tx.caller && subject.Status == protocol.Active {
			domain, err := read[protocol.Domain](tx.stub, "domain/"+subject.Domain)
			if err != nil {
				return err
			}
			if domain.Status == protocol.Active {
				return nil
			}
		}
	}
	return protocol.Reject(protocol.Unauthorized, grant.ID)
}

func (tx *transaction) replaceGrant(input protocol.ReplaceGrantInput) error {
	old, err := read[protocol.Grant](tx.stub, "grant/"+input.ID)
	if err != nil {
		return err
	}
	next := input.Replacement.Claims
	if next.Issuer != old.Issuer || next.ParentID != old.ParentID || next.TaskID != old.TaskID ||
		next.Subject == old.Subject || next.IssuerCredential != old.IssuerCredential {
		return protocol.Reject(protocol.PathInvalid, input.ID)
	}
	if next.Depth > old.Depth || !next.Window.Within(old.Window) || !next.Rights.Within(old.Rights) {
		return protocol.Reject(protocol.DelegationExpansion, next.ID)
	}
	grant, err := tx.checkNewGrant(input.Replacement)
	if err != nil {
		return err
	}
	if err := changeState(&old.State, input.ExpectedRevision, protocol.Revoked, input.ID); err != nil {
		return err
	}
	if err := tx.write("grant", old.ID, old.Status, old); err != nil {
		return err
	}
	return tx.write("grant", grant.ID, grant.Status, grant)
}
