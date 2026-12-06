package chaincode

import (
	"grad/internal/protocol"
)

func (tx *transaction) registerDomain(domain protocol.Domain) error {
	if tx.caller != tx.root.Manager {
		return protocol.Reject(protocol.Unauthorized, domain.ID)
	}
	msp := map[string]string{"A": "AMsp", "B": "BMsp", "C": "CMsp"}[domain.ID]
	if msp == "" || domain.Admin.MSP != msp || domain.Registrar.MSP != msp ||
		!domain.Admin.Valid() || !domain.Registrar.Valid() || domain.Certification != "" || len(domain.Authorities) != 0 {
		return protocol.Reject(protocol.InvalidSchema, domain.ID)
	}
	if _, err := protocol.DIDWebURL(domain.DID); err != nil {
		return err
	}
	if err := tx.vacant("domain/" + domain.ID); err != nil {
		return err
	}
	domain.State = initialState()
	return tx.write("domain", domain.ID, domain.Status, domain)
}

func (tx *transaction) certifyDomain(input protocol.CertifyDomainInput) error {
	if tx.caller != tx.root.Manager {
		return protocol.Reject(protocol.Unauthorized, input.Domain)
	}
	domain, err := read[protocol.Domain](tx.stub, "domain/"+input.Domain)
	if err != nil {
		return err
	}
	if err := changeState(&domain.State, input.ExpectedRevision, domain.Status, input.Domain); err != nil {
		return err
	}
	pub, err := protocol.ParsePublicKey(tx.root.PublicKey)
	if err != nil {
		return err
	}
	signed, err := protocol.VerifyCertification(input.Token, tx.root.ApplicationKey, pub, nil)
	if err != nil {
		return err
	}
	if signed.Domain != domain.ID || !signed.Window.Current(tx.at) || !protocol.ValidRecordID(signed.ID) {
		return protocol.Reject(protocol.InvalidSchema, input.Domain)
	}
	for _, scope := range signed.Scopes {
		issuer, err := read[protocol.Identity](tx.stub, "identity/"+scope.Issuer)
		if err != nil || issuer.Role != "issuer" || issuer.Domain != domain.ID ||
			issuer.Status != protocol.Active || issuer.KeyVersion != scope.KeyVersion {
			return protocol.Reject(protocol.IssuerScopeInvalid, scope.Issuer)
		}
	}
	if err := tx.vacant("certification/" + signed.ID); err != nil {
		return err
	}
	state := initialState()
	cert := protocol.Certification{CertificationClaims: signed, Digest: protocol.DigestBytes([]byte(input.Token)), State: state}
	if err := tx.write("certification", cert.ID, cert.Status, cert); err != nil {
		return err
	}
	domain.Certification = cert.ID
	return tx.write("domain", domain.ID, domain.Status, domain)
}

func (tx *transaction) revokeCertification(input protocol.Mutation) error {
	if tx.caller != tx.root.Manager {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	cert, err := read[protocol.Certification](tx.stub, "certification/"+input.ID)
	if err != nil {
		return err
	}
	if err := changeState(&cert.State, input.ExpectedRevision, protocol.Revoked, input.ID); err != nil {
		return err
	}
	return tx.write("certification", cert.ID, cert.Status, cert)
}

func (tx *transaction) domainStatus(input protocol.StatusInput) error {
	if tx.caller != tx.root.Manager {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	domain, err := read[protocol.Domain](tx.stub, "domain/"+input.ID)
	if err != nil {
		return err
	}
	if err := statusTransition(&domain.State, input); err != nil {
		return err
	}
	return tx.write("domain", domain.ID, domain.Status, domain)
}

func (tx *transaction) domainAuthority(input protocol.AuthorityInput) error {
	domain, err := read[protocol.Domain](tx.stub, "domain/"+input.ID)
	if err != nil {
		return err
	}
	if tx.caller != domain.Admin {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	if !protocol.ValidRecordID(input.Scope) {
		return protocol.Reject(protocol.InvalidSchema, input.ID)
	}
	if input.Subject != "" {
		subject, err := read[protocol.Identity](tx.stub, "identity/"+input.Subject)
		if err != nil || subject.Domain != domain.ID || subject.Status != protocol.Active || subject.Role == "issuer" {
			return protocol.Reject(protocol.Unauthorized, input.Subject)
		}
	}
	if err := changeState(&domain.State, input.ExpectedRevision, domain.Status, input.ID); err != nil {
		return err
	}
	if domain.Authorities == nil {
		domain.Authorities = make(map[string]string)
	}
	if input.Subject == "" {
		delete(domain.Authorities, input.Scope)
	} else {
		domain.Authorities[input.Scope] = input.Subject
	}
	return tx.write("domain", domain.ID, domain.Status, domain)
}

func (tx *transaction) registerIdentity(identity protocol.Identity) error {
	domain, err := read[protocol.Domain](tx.stub, "domain/"+identity.Domain)
	if err != nil {
		return err
	}
	if tx.caller != domain.Registrar || domain.Status != protocol.Active {
		return protocol.Reject(protocol.Unauthorized, identity.DID)
	}
	if !identity.ApplicationKey.Valid() || identity.KeyVersion != 1 || !identity.Manager.Valid() ||
		identity.Manager.MSP != domain.Registrar.MSP || !protocol.ValidDigest(identity.AccountCommitment) || identity.Role == "" {
		return protocol.Reject(protocol.InvalidSchema, identity.DID)
	}
	if err := tx.vacant("identity/" + identity.DID); err != nil {
		return err
	}
	identity.State = initialState()
	return tx.write("identity", identity.DID, identity.Status, identity)
}

func (tx *transaction) identityStatus(input protocol.StatusInput) error {
	identity, err := read[protocol.Identity](tx.stub, "identity/"+input.ID)
	if err != nil {
		return err
	}
	domain, err := read[protocol.Domain](tx.stub, "domain/"+identity.Domain)
	if err != nil {
		return err
	}
	if tx.caller != domain.Registrar {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	if err := statusTransition(&identity.State, input); err != nil {
		return err
	}
	return tx.write("identity", identity.DID, identity.Status, identity)
}

func (tx *transaction) rotateKey(input protocol.RotateInput) error {
	identity, err := read[protocol.Identity](tx.stub, "identity/"+input.ID)
	if err != nil {
		return err
	}
	if tx.caller != identity.Manager {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	if !input.Key.Valid() || input.Key.DID != input.ID || input.Key.KeyVersion != identity.KeyVersion+1 ||
		input.Key.PublicKey == identity.PublicKey || input.Key.KeyID == identity.KeyID || input.Key.DocumentDigest == identity.DocumentDigest {
		return protocol.Reject(protocol.InvalidSchema, input.ID)
	}
	if err := changeState(&identity.State, input.ExpectedRevision, identity.Status, input.ID); err != nil {
		return err
	}
	identity.ApplicationKey = input.Key
	return tx.write("identity", identity.DID, identity.Status, identity)
}

func (tx *transaction) registerCredential(credential protocol.Credential) error {
	issuer, err := read[protocol.Identity](tx.stub, "identity/"+credential.Issuer)
	if err != nil {
		return err
	}
	if tx.caller != issuer.Manager || issuer.Role != "issuer" || issuer.Status != protocol.Active {
		return protocol.Reject(protocol.Unauthorized, credential.Issuer)
	}
	subject, err := read[protocol.Identity](tx.stub, "identity/"+credential.Subject)
	if err != nil {
		return err
	}
	domain, err := read[protocol.Domain](tx.stub, "domain/"+issuer.Domain)
	if err != nil {
		return err
	}
	if domain.Status != protocol.Active || subject.Domain != issuer.Domain || subject.Status != protocol.Active ||
		credential.IssuerVersion != issuer.KeyVersion || credential.SubjectVersion != subject.KeyVersion ||
		!credential.Window.Valid() || !credential.Window.Current(tx.at) || !protocol.ValidDigest(credential.Digest) {
		return protocol.Reject(protocol.InvalidSchema, credential.ID)
	}
	cert, err := read[protocol.Certification](tx.stub, "certification/"+domain.Certification)
	if err != nil || cert.Status != protocol.Active || !cert.Window.Current(tx.at) {
		return protocol.Reject(protocol.DomainInactive, domain.ID)
	}
	if _, ok := cert.Scope(issuer.DID, issuer.KeyVersion); !ok {
		return protocol.Reject(protocol.IssuerScopeInvalid, issuer.DID)
	}
	if err := tx.vacant("credential/" + credential.ID); err != nil {
		return err
	}
	credential.State = initialState()
	return tx.write("credential", credential.ID, credential.Status, credential)
}

func (tx *transaction) revokeCredential(input protocol.Mutation) error {
	credential, err := read[protocol.Credential](tx.stub, "credential/"+input.ID)
	if err != nil {
		return err
	}
	issuer, err := read[protocol.Identity](tx.stub, "identity/"+credential.Issuer)
	if err != nil {
		return err
	}
	if tx.caller != issuer.Manager {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	if err := changeState(&credential.State, input.ExpectedRevision, protocol.Revoked, input.ID); err != nil {
		return err
	}
	return tx.write("credential", credential.ID, credential.Status, credential)
}

func (tx *transaction) linkParticipants(link protocol.IdentityLink) (source, target protocol.Domain, err error) {
	left, err := read[protocol.Identity](tx.stub, "identity/"+link.Source)
	if err != nil {
		return source, target, err
	}
	right, err := read[protocol.Identity](tx.stub, "identity/"+link.Target)
	if err != nil {
		return source, target, err
	}
	if left.Domain == right.Domain || left.Status != protocol.Active || right.Status != protocol.Active ||
		!link.Window.Current(tx.at) || left.KeyVersion != link.SourceVersion || right.KeyVersion != link.TargetVersion ||
		left.AccountCommitment != link.SourceCommitment || right.AccountCommitment != link.TargetCommitment {
		return source, target, protocol.Reject(protocol.PathInvalid, link.ID)
	}
	source, err = read[protocol.Domain](tx.stub, "domain/"+left.Domain)
	if err == nil {
		target, err = read[protocol.Domain](tx.stub, "domain/"+right.Domain)
	}
	if err == nil && (source.Status != protocol.Active || target.Status != protocol.Active) {
		err = protocol.Reject(protocol.DomainInactive, link.ID)
	}
	return source, target, err
}

func (tx *transaction) proposeLink(link protocol.IdentityLink) error {
	source, _, err := tx.linkParticipants(link)
	if err != nil {
		return err
	}
	if source.Registrar != tx.caller {
		return protocol.Reject(protocol.Unauthorized, link.ID)
	}
	digest, err := link.Digest()
	if err != nil || link.ProposalDigest != digest || !link.Window.Valid() {
		return protocol.Reject(protocol.InvalidSchema, link.ID)
	}
	if err := tx.vacant("link/" + link.ID); err != nil {
		return err
	}
	link.State = protocol.State{Status: protocol.Pending, Revision: 1}
	return tx.write("link", link.ID, link.Status, link)
}

func (tx *transaction) approveLink(input protocol.LinkApproval) error {
	link, err := read[protocol.IdentityLink](tx.stub, "link/"+input.ID)
	if err != nil {
		return err
	}
	_, target, err := tx.linkParticipants(link)
	if err != nil {
		return err
	}
	if target.Registrar != tx.caller {
		return protocol.Reject(protocol.Unauthorized, input.ID)
	}
	if link.Status != protocol.Pending || link.ProposalDigest != input.Digest {
		return protocol.Reject(protocol.StateConflict, input.ID)
	}
	if err := changeState(&link.State, input.ExpectedRevision, protocol.Active, input.ID); err != nil {
		return err
	}
	return tx.write("link", link.ID, link.Status, link)
}

func initialState() protocol.State { return protocol.State{Status: protocol.Active, Revision: 1} }

func changeState(state *protocol.State, expected uint64, status, id string) error {
	if state.Revision != expected || state.Status == protocol.Revoked || state.Status == protocol.Cancelled {
		return protocol.Reject(protocol.StateConflict, id)
	}
	state.Status, state.Revision = status, state.Revision+1
	return nil
}

func statusTransition(state *protocol.State, input protocol.StatusInput) error {
	switch input.Status {
	case protocol.Active, protocol.Suspended, protocol.Revoked:
		if state.Status == input.Status {
			return protocol.Reject(protocol.StateConflict, input.ID)
		}
		return changeState(state, input.ExpectedRevision, input.Status, input.ID)
	default:
		return protocol.Reject(protocol.InvalidSchema, input.ID)
	}
}
