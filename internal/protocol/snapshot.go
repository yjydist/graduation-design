package protocol

import (
	"strings"
)

// ValidRecordID allows DID and opaque object IDs as single world-state key segments.
func ValidRecordID(id string) bool {
	return id != "" && len(id) <= MaxRecordIDBytes && !strings.ContainsAny(id, "/\\\x00\r\n \t")
}

const MaxRecordIDBytes = 256

func ReadRecord[T any](get func(string) ([]byte, error), key string) (T, error) {
	var record T
	raw, err := get(key)
	if err != nil {
		return record, err
	}
	if len(raw) == 0 {
		return record, Reject(PathInvalid, key)
	}
	err = Decode(raw, &record)
	return record, err
}

// ReadChainSnapshot checks a path against the caller's registry view.
func ReadChainSnapshot(get func(string) ([]byte, error), leafID string, now int64) (VerifiedChainSnapshot, error) {
	view := snapshotReader{
		get: get, at: now,
		VerifiedChainSnapshot: VerifiedChainSnapshot{
			Identities: make(map[string]Identity), Domains: make(map[string]Domain),
			Certifications: make(map[string]Certification), Credentials: make(map[string]Credential),
			ValidUntil: 1<<63 - 1,
		},
	}
	if err := view.load(leafID); err != nil {
		return VerifiedChainSnapshot{}, err
	}
	// Keep only the authorities used by this task. A new, unrelated scope
	// must not increase the size of an already registered chain.
	for id, domain := range view.Domains {
		owner := domain.Authorities[view.Task.AuthorityScope]
		domain.Authorities = nil
		if owner != "" && (id == view.Task.ResourceDomain || id == view.Task.PrincipalDomain && view.Task.Mode == DomainAuthority) {
			domain.Authorities = map[string]string{view.Task.AuthorityScope: owner}
		}
		view.Domains[id] = domain
	}
	return view.VerifiedChainSnapshot, nil
}

type snapshotReader struct {
	get func(string) ([]byte, error)
	at  int64
	VerifiedChainSnapshot
}

func (s *snapshotReader) window(w Window) bool {
	s.ValidFrom = max(s.ValidFrom, w.NotBefore)
	s.ValidUntil = min(s.ValidUntil, w.Expires)
	return w.Current(s.at)
}

func (s *snapshotReader) load(leafID string) error {
	root, err := ReadRecord[Root](s.get, RootKey)
	if err != nil {
		return err
	}
	s.Root = root
	// Resolve the path and cancellation first. An expired active grant must
	// not hide a cancelled task, inactive ancestor or failed ledger read.
	var expired string
	for id := leafID; id != ""; {
		if !ValidRecordID(id) || len(s.Grants) >= MaxDepth {
			return Reject(PathInvalid, id)
		}
		grant, err := ReadRecord[Grant](s.get, "grant/"+id)
		if err != nil {
			return err
		}
		if grant.ID != id || grant.Validate() != nil || !ValidDigest(grant.Digest) {
			return Reject(PathInvalid, id)
		}
		if grant.Status != Active {
			return &Error{Code: AncestorInactive, Object: id, Reason: grant.Status}
		}
		if !s.window(grant.Window) && expired == "" {
			expired = id
		}
		if len(s.Grants) > 0 {
			if err := s.Grants[0].CheckParent(grant); err != nil {
				return err
			}
		}
		s.Grants = append([]Grant{grant}, s.Grants...)
		id = grant.ParentID
	}
	if len(s.Grants) == 0 {
		return Reject(PathInvalid, leafID)
	}

	rootGrant := s.Grants[0]
	task, err := ReadRecord[Task](s.get, "task/"+rootGrant.TaskID)
	if err != nil {
		return err
	}
	s.Task = task
	if task.Status == Cancelled {
		return Reject(TaskCancelled, task.ID)
	}
	if expired != "" {
		return Reject(GrantExpired, expired)
	}
	if task.Status != Active || !s.window(task.Window) {
		return Reject(GrantExpired, task.ID)
	}
	taskDigest, err := task.Digest()
	if err != nil || task.ID != rootGrant.TaskID || taskDigest != rootGrant.TaskDigest {
		return Reject(PathInvalid, task.ID)
	}
	if !rootGrant.Rights.Within(task.Rights) || !rootGrant.Window.Within(task.Window) {
		return Reject(DelegationExpansion, rootGrant.ID)
	}
	principal, err := s.domain(task.PrincipalDomain)
	if err != nil {
		return err
	}
	resource, err := s.domain(task.ResourceDomain)
	if err != nil {
		return err
	}
	issuer := s.Root.AuthorizedIssuer(task, principal, resource)
	if issuer == "" || rootGrant.Issuer != issuer || rootGrant.Subject != task.Delegate {
		return Reject(PathInvalid, rootGrant.ID)
	}
	for _, grant := range s.Grants {
		if err := s.credential(grant.IssuerCredential, grant.Issuer); err != nil {
			return err
		}
		if err := s.credential(grant.SubjectCredential, grant.Subject); err != nil {
			return err
		}
	}
	return nil
}

func (s *snapshotReader) domain(id string) (Domain, error) {
	if domain, ok := s.Domains[id]; ok {
		return domain, nil
	}
	domain, err := ReadRecord[Domain](s.get, "domain/"+id)
	if CodeOf(err) == StateUnavailable {
		return domain, err
	}
	if err == nil && domain.Status == Revoked {
		return domain, &Error{Code: DomainInactive, Object: id, Reason: Revoked}
	}
	if err != nil || domain.Status != Active || domain.Certification == "" {
		return domain, Reject(DomainInactive, id)
	}
	cert, err := ReadRecord[Certification](s.get, "certification/"+domain.Certification)
	if CodeOf(err) == StateUnavailable {
		return domain, err
	}
	if err != nil || cert.Status != Active || cert.Domain != id || cert.Issuer != s.Root.DID || !s.window(cert.Window) {
		return domain, Reject(DomainInactive, id)
	}
	s.Domains[id], s.Certifications[id] = domain, cert
	return domain, nil
}

func (s *snapshotReader) identity(id string) (Identity, error) {
	if identity, ok := s.Identities[id]; ok {
		return identity, nil
	}
	identity, err := ReadRecord[Identity](s.get, "identity/"+id)
	if CodeOf(err) == StateUnavailable {
		return identity, err
	}
	if err == nil && identity.Status == Revoked {
		return identity, &Error{Code: Unauthorized, Object: id, Reason: Revoked}
	}
	if err != nil || identity.DID != id || identity.Status != Active {
		return identity, Reject(Unauthorized, id)
	}
	if _, err := s.domain(identity.Domain); err != nil {
		return identity, err
	}
	s.Identities[id] = identity
	return identity, nil
}

func (s *snapshotReader) credential(id, did string) error {
	if credential, ok := s.Credentials[id]; ok {
		if credential.Subject != did {
			return Reject(PathInvalid, id)
		}
		return nil
	}
	anchor, err := ReadRecord[Credential](s.get, "credential/"+id)
	if CodeOf(err) == StateUnavailable {
		return err
	}
	if err == nil && anchor.Status == Revoked {
		return &Error{Code: Unauthorized, Object: id, Reason: Revoked}
	}
	if err != nil || anchor.ID != id || anchor.Subject != did || anchor.Status != Active || !ValidDigest(anchor.Digest) {
		return Reject(Unauthorized, id)
	}
	if !s.window(anchor.Window) {
		return Reject(GrantExpired, id)
	}
	holder, err := s.identity(did)
	if err != nil {
		return err
	}
	issuer, err := s.identity(anchor.Issuer)
	if err != nil {
		return err
	}
	if anchor.SubjectVersion != holder.KeyVersion || anchor.IssuerVersion != issuer.KeyVersion {
		return Reject(KeyVersionStale, id)
	}
	if holder.Domain != issuer.Domain || issuer.Role != "issuer" {
		return Reject(IssuerScopeInvalid, id)
	}
	if _, ok := s.Certifications[holder.Domain].Scope(anchor.Issuer, issuer.KeyVersion); !ok {
		return Reject(IssuerScopeInvalid, id)
	}
	s.Credentials[id] = anchor
	return nil
}
