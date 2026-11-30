package main

import (
	"slices"

	api "grad/protocol/registry"
)

// Task and grant delegation state machines:
//   - Task: ACTIVE (task creator only) -> CANCELLED (task creator or resource owner, terminal; repeat -> TASK_STATE_CONFLICT).
//   - Grant: ACTIVE <-> SUSPENDED (issuer only; resume requires active issuer, active domain, and valid interval),
//     ACTIVE/SUSPENDED -> REVOKED (issuer, grantee, path root issuer, or RP resource owner; terminal; repeat -> ALREADY_REVOKED).
//     T's identity root never holds grant revocation authority.
//   - ReplaceGrant: issuer-only atomic revocation of an ACTIVE/SUSPENDED grant paired with registration of a new ACTIVE grant
//     sharing the same task, mode, parent, and root invariants.

func (tx transaction) registerTask(t api.Task) error {
	authority := tx.boot.TaskCreator
	if t.Creator != authority.Subject || t.Domain != authority.Domain || tx.caller != authority.Management {
		return api.Reject(api.ErrCodeUnauthorized)
	}
	if !tx.bound(t.Bound) || !api.IsDigest(t.ID) || !api.IsDigest(t.Digest) || t.Resource != tx.boot.ResourceID ||
		(t.Mode != api.RP && t.Mode != api.BM) {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	key := api.Key(api.KeyKindTask, t.ID)
	if err := tx.vacant(key); err != nil {
		return err
	}
	i, err := get[api.Identity](tx.stub, api.Key(api.KeyKindIdentity, t.Creator))
	if err != nil {
		return err
	}
	if i.Domain != t.Domain || i.Kind != api.EntityUser {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	if err := tx.requireBinding(i.Management, binding{Domain: i.Domain, Subject: i.ID, Role: i.Kind}, api.ErrCodeUnauthorized); err != nil {
		return err
	}
	c, err := tx.validCredential(t.CreatorCredential, t.Creator, t.CreatorKeyVersion)
	if err != nil {
		return err
	}
	if !tx.current(t.Interval) || !t.Interval.Within(c.Interval) {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	t.Version = api.Version{Status: api.Active, Revision: 1}
	return tx.put(key, t)
}

func (tx transaction) cancelTask(m api.Mutation) error {
	if !tx.bound(m.Bound) || !api.IsDigest(m.ID) || m.ExpectedRevision == 0 {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	key := api.Key(api.KeyKindTask, m.ID)
	t, err := get[api.Task](tx.stub, key)
	if err != nil {
		return err
	}
	creator, err := get[api.Identity](tx.stub, api.Key(api.KeyKindIdentity, t.Creator))
	if err != nil {
		return err
	}
	isCreator, err := tx.matchesBinding(creator.Management, binding{Domain: creator.Domain, Subject: creator.ID, Role: creator.Kind})
	if err != nil {
		return err
	}
	isResource := tx.caller == tx.boot.ResourceManagement
	if !isCreator && !isResource {
		return api.Reject(api.ErrCodeUnauthorized)
	}
	if t.Status != api.Active {
		return api.Reject(api.ErrCodeTaskStateConflict)
	}
	if t.Revision != m.ExpectedRevision || (m.ExpectedDigest != "" && t.Digest != m.ExpectedDigest) {
		return api.Reject(api.ErrCodeStateChanged)
	}
	t.Status = api.Cancelled
	t.Revision++
	return tx.put(key, t)
}

func (tx transaction) registerGrant(g api.Grant) error {
	if err := tx.checkGrant(g); err != nil {
		return err
	}
	g.Version = api.Version{Status: api.Active, Revision: 1}
	return tx.put(api.Key(api.KeyKindGrant, g.ID), g)
}

func (tx transaction) checkGrant(g api.Grant) error {
	if !tx.bound(g.Bound) || !api.IsDigest(g.ID) || !api.IsDigest(g.Digest) ||
		g.Schema != api.Schema || g.Issuer == g.Grantee || g.Depth > api.MaxGrantDepth {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	if err := tx.vacant(api.Key(api.KeyKindGrant, g.ID)); err != nil {
		return err
	}
	t, err := get[api.Task](tx.stub, api.Key(api.KeyKindTask, g.Task))
	if err != nil {
		return err
	}
	if t.Status != api.Active || !tx.current(t.Interval) {
		return api.Reject(api.ErrCodeInvalidState)
	}
	if _, err := tx.validCredential(t.CreatorCredential, t.Creator, t.CreatorKeyVersion); err != nil {
		return err
	}
	issuer, err := get[api.Identity](tx.stub, api.Key(api.KeyKindIdentity, g.Issuer))
	if err != nil {
		return err
	}
	if err := tx.requireBinding(issuer.Management, binding{Domain: issuer.Domain, Subject: issuer.ID, Role: issuer.Kind}, api.ErrCodeUnauthorized); err != nil {
		return err
	}
	if g.Mode != t.Mode || (g.Mode != api.RP && g.Mode != api.BM) || g.Resource != t.Resource || g.Domain != t.Domain || !tx.current(g.Interval) || !g.Interval.Within(t.Interval) {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	if err := tx.grantCredentials(g); err != nil {
		return err
	}
	if g.Parent == "" {
		if g.ParentDigest != "" || g.Root != g.ID || g.Grantee != t.Creator {
			return api.Reject(api.ErrCodeInvalidStructure)
		}
		if g.Mode == api.RP {
			if g.Issuer != tx.boot.ResourceOwner ||
				issuer.Management != tx.boot.ResourceManagement || issuer.Domain != "C" || issuer.Kind != api.EntityService {
				return api.Reject(api.ErrCodeInvalidStructure)
			}
			return nil
		}
		dom, _, err := tx.activeDomain(t.Domain)
		if err != nil {
			return err
		}
		if dom.PurchasingAuthority == "" || g.Issuer != dom.PurchasingAuthority || issuer.Domain != t.Domain || issuer.Kind != api.EntityService {
			return api.Reject(api.ErrCodePurchasingAuthorityInvalid)
		}
		return nil
	}
	for child, depth := g, 0; depth <= api.MaxGrantDepth; depth++ {
		p, err := get[api.Grant](tx.stub, api.Key(api.KeyKindGrant, child.Parent))
		if err != nil {
			return err
		}
		if p.Status != api.Active || !tx.current(p.Interval) {
			return api.Reject(api.ErrCodeInvalidState)
		}
		if p.Grantee != child.Issuer || p.GranteeKeyVersion != child.IssuerKeyVersion || p.GranteeCredential != child.IssuerCredential {
			return api.Reject(api.ErrCodeUnauthorized)
		}
		if p.Digest != child.ParentDigest || p.Root != child.Root || p.Task != child.Task ||
			p.Mode != child.Mode || p.Resource != child.Resource || p.Domain != child.Domain ||
			!child.Interval.Within(p.Interval) || child.Depth >= p.Depth {
			return api.Reject(api.ErrCodeInvalidStructure)
		}
		if err := tx.grantCredentials(p); err != nil {
			return err
		}
		if p.Parent == "" {
			if p.ID != g.Root {
				return api.Reject(api.ErrCodeInvalidStructure)
			}
			return nil
		}
		child = p
	}
	return api.Reject(api.ErrCodeInvalidStructure)
}

func (tx transaction) grantCredentials(g api.Grant) error {
	issuer, err := tx.validCredential(g.IssuerCredential, g.Issuer, g.IssuerKeyVersion)
	if err != nil {
		return err
	}
	grantee, err := tx.validCredential(g.GranteeCredential, g.Grantee, g.GranteeKeyVersion)
	if err != nil {
		return err
	}
	if !g.Interval.Within(issuer.Interval) || !g.Interval.Within(grantee.Interval) {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	return nil
}

// loadRevocableGrant performs side-effect-free validation and returns the target grant record
// if the caller is authorized to revoke (or replace when issuerOnly is true) it.
// Both ACTIVE and SUSPENDED grants may transition to terminal REVOKED; already-REVOKED grants
// return ALREADY_REVOKED. ExpectedDigest is optional and verified when non-empty.
func (tx transaction) loadRevocableGrant(m api.Mutation, issuerOnly bool) (api.Grant, error) {
	if !tx.bound(m.Bound) || !api.IsDigest(m.ID) || m.ExpectedRevision == 0 {
		return api.Grant{}, api.Reject(api.ErrCodeInvalidStructure)
	}
	g, err := get[api.Grant](tx.stub, api.Key(api.KeyKindGrant, m.ID))
	if err != nil {
		return g, err
	}
	if tx.caller == tx.boot.Root.Management {
		return g, api.Reject(api.ErrCodeUnauthorized)
	}
	caller, err := get[binding](tx.stub, api.Key(api.KeyKindBinding, tx.caller.String()))
	if err != nil {
		if api.HasCode(err, api.ErrCodeMissingDependency) {
			return g, api.Reject(api.ErrCodeUnauthorized)
		}
		return g, err
	}
	i, err := get[api.Identity](tx.stub, api.Key(api.KeyKindIdentity, caller.Subject))
	if err != nil {
		if api.HasCode(err, api.ErrCodeMissingDependency) {
			return g, api.Reject(api.ErrCodeUnauthorized)
		}
		return g, err
	}
	if i.Management != tx.caller || i.Domain != caller.Domain || i.Kind != caller.Role {
		return g, api.Reject(api.ErrCodeUnauthorized)
	}
	allowed := i.ID == g.Issuer
	if !issuerOnly && !allowed {
		root, err := get[api.Grant](tx.stub, api.Key(api.KeyKindGrant, g.Root))
		if err != nil {
			return g, err
		}
		candidates := []string{g.Grantee, root.Issuer}
		if root.Mode == api.RP {
			candidates = append(candidates, tx.boot.ResourceOwner)
		}
		allowed = slices.Contains(candidates, i.ID)
	}
	if !allowed {
		return g, api.Reject(api.ErrCodeUnauthorized)
	}
	if g.Status == api.Revoked {
		return g, api.Reject(api.ErrCodeAlreadyRevoked)
	}
	if g.Status != api.Active && g.Status != api.Suspended {
		return g, api.Reject(api.ErrCodeGrantStateConflict)
	}
	if g.Revision != m.ExpectedRevision || (m.ExpectedDigest != "" && g.Digest != m.ExpectedDigest) {
		return g, api.Reject(api.ErrCodeStateChanged)
	}
	return g, nil
}

func (tx transaction) revokeGrant(m api.Mutation) error {
	g, err := tx.loadRevocableGrant(m, false)
	if err != nil {
		return err
	}
	g.Status = api.Revoked
	g.Revision++
	return tx.put(api.Key(api.KeyKindGrant, g.ID), g)
}

func (tx transaction) grantByIssuer(m api.Mutation) (api.Grant, api.Identity, error) {
	if !tx.bound(m.Bound) || !api.IsDigest(m.ID) || m.ExpectedRevision == 0 {
		return api.Grant{}, api.Identity{}, api.Reject(api.ErrCodeInvalidStructure)
	}
	g, err := get[api.Grant](tx.stub, api.Key(api.KeyKindGrant, m.ID))
	if err != nil {
		return g, api.Identity{}, err
	}
	iss, err := get[api.Identity](tx.stub, api.Key(api.KeyKindIdentity, g.Issuer))
	if err != nil {
		return g, api.Identity{}, err
	}
	if err := tx.requireBinding(iss.Management, binding{Domain: iss.Domain, Subject: iss.ID, Role: iss.Kind}, api.ErrCodeUnauthorized); err != nil {
		return g, iss, err
	}
	if g.Revision != m.ExpectedRevision || (m.ExpectedDigest != "" && g.Digest != m.ExpectedDigest) {
		return g, iss, api.Reject(api.ErrCodeStateChanged)
	}
	return g, iss, nil
}

func (tx transaction) suspendGrant(m api.Mutation) error {
	g, _, err := tx.grantByIssuer(m)
	if err != nil {
		return err
	}
	if g.Status == api.Revoked {
		return api.Reject(api.ErrCodeAlreadyRevoked)
	}
	if g.Status != api.Active {
		return api.Reject(api.ErrCodeGrantStateConflict)
	}
	g.Status = api.Suspended
	g.Revision++
	return tx.put(api.Key(api.KeyKindGrant, g.ID), g)
}

func (tx transaction) resumeGrant(m api.Mutation) error {
	g, iss, err := tx.grantByIssuer(m)
	if err != nil {
		return err
	}
	if g.Status == api.Revoked {
		return api.Reject(api.ErrCodeAlreadyRevoked)
	}
	if g.Status != api.Suspended {
		return api.Reject(api.ErrCodeGrantStateConflict)
	}
	if _, _, err := tx.activeDomain(iss.Domain); err != nil {
		return err
	}
	if iss.Status != api.Active || !tx.current(g.Interval) {
		return api.Reject(api.ErrCodeInvalidState)
	}
	g.Status = api.Active
	g.Revision++
	return tx.put(api.Key(api.KeyKindGrant, g.ID), g)
}

func (tx transaction) replaceGrant(r api.Replacement) error {
	old, err := tx.loadRevocableGrant(r.Old, true)
	if err != nil {
		return err
	}
	next := r.New
	if next.ID == old.ID || next.Issuer != old.Issuer || next.Parent != old.Parent ||
		next.Task != old.Task || next.Mode != old.Mode || (old.Parent != "" && next.Root != old.Root) {
		return api.Reject(api.ErrCodeInvalidStructure)
	}
	if err := tx.checkGrant(next); err != nil {
		return err
	}
	old.Status = api.Revoked
	old.Revision++
	if err := tx.put(api.Key(api.KeyKindGrant, old.ID), old); err != nil {
		return err
	}
	next.Version = api.Version{Status: api.Active, Revision: 1}
	return tx.put(api.Key(api.KeyKindGrant, next.ID), next)
}
