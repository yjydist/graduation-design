package procurement

import (
	"context"
	"fmt"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

// Bootstrap registers a fresh network once. A failed step aborts the session.
func (c *Client) Bootstrap(ctx context.Context) error {
	for _, id := range []string{"T", "A", "B", "C"} {
		if node := c.nodes[id]; node == nil || node.Local.Domain != id || node.Roster != c.Roster {
			return protocol.Reject(protocol.InvalidSchema, id)
		}
	}
	root := c.nodes["T"]
	if err := root.submit(ctx, "T", "Initialize", nil); err != nil {
		return err
	}
	now := root.now()
	window := protocol.Window{NotBefore: now.Unix() - 5, Expires: now.Add(24 * time.Hour).Unix()}
	for _, id := range []string{"A", "B", "C"} {
		node := c.nodes[id]
		issuer, err := node.publicIdentity(ctx, "I"+id)
		if err != nil {
			return err
		}
		// RegisterDomain also registers the issuer.
		domain := protocol.Domain{ID: id, DID: issuer.DID, Admin: issuer.Manager, Registrar: issuer.Manager}
		if err := root.submit(ctx, "T", "RegisterDomain", protocol.RegisterDomainInput{Domain: domain, RegistrarIdentity: issuer}); err != nil {
			return err
		}
		if err := c.Certify(ctx, id, "domain-"+id, window, []string{"domain", "role", "department"}); err != nil {
			return err
		}
		for _, p := range c.profiles() {
			if p.domain != id || p.role == "issuer" {
				continue
			}
			holder, err := node.publicIdentity(ctx, p.name)
			if err != nil {
				return err
			}
			if err := node.submit(ctx, "I"+id, "RegisterIdentity", holder); err != nil {
				return err
			}
			if err := c.IssueIdentity(ctx, p.name, window); err != nil {
				return err
			}
			if p.role == "owner" {
				if err := c.SetDomainAuthority(ctx, id, p.name); err != nil {
					return err
				}
			}
		}
	}
	return c.associate(ctx, window)
}

// Both registrars approve the same account commitments independently of any grant.
func (c *Client) associate(ctx context.Context, window protocol.Window) error {
	a, b := c.nodes["A"], c.nodes["B"]
	left, err := a.publicIdentity(ctx, "A1")
	if err != nil {
		return err
	}
	right, err := b.publicIdentity(ctx, "B1")
	if err != nil {
		return err
	}
	link := protocol.IdentityLink{ID: fmt.Sprintf("link-A1-%d-B1-%d", left.KeyVersion, right.KeyVersion),
		Source: left.DID, SourceVersion: left.KeyVersion, SourceCommitment: left.AccountCommitment,
		Target: right.DID, TargetVersion: right.KeyVersion, TargetCommitment: right.AccountCommitment, Window: window}
	link.ProposalDigest, err = link.Digest()
	if err != nil {
		return err
	}
	if err := a.submit(ctx, "IA", "ProposeIdentityLink", link); err != nil {
		return err
	}
	key := "link/" + link.ID
	var proposal protocol.IdentityLink
	if err := waitForAnchor(ctx, key, func() error {
		proposal, err = getLedger[protocol.IdentityLink](ctx, b, key)
		return err
	}); err != nil {
		return err
	}
	if proposal.Status != protocol.Pending || proposal.ProposalDigest != link.ProposalDigest {
		return protocol.Reject(protocol.StateConflict, key)
	}
	return b.submit(ctx, "IB", "ApproveIdentityLink", protocol.LinkApproval{
		Mutation: protocol.Mutation{ID: link.ID, ExpectedRevision: proposal.Revision}, Digest: link.ProposalDigest})
}

func (c *Client) SetDomainStatus(ctx context.Context, domain, status string) error {
	root := c.nodes["T"]
	current, err := getLedger[protocol.Domain](ctx, root, "domain/"+domain)
	if err != nil {
		return err
	}
	return root.submit(ctx, "T", "SetDomainStatus", protocol.StatusInput{
		Mutation: protocol.Mutation{ID: domain, ExpectedRevision: current.Revision}, Status: status,
	})
}

// An empty actor withdraws the authority without suspending the domain.
func (c *Client) SetDomainAuthority(ctx context.Context, domain, actor string) error {
	node := c.nodes[domain]
	if node == nil || node.Local.Domain != domain || !node.Managers["I"+domain].Valid() {
		return protocol.Reject(protocol.Unauthorized, domain)
	}
	var subject string
	if actor != "" {
		p, ok := c.actorProfileOf(actor)
		if !ok || p.domain != domain {
			return protocol.Reject(protocol.Unauthorized, actor)
		}
		subject = c.actorDID(p)
	}
	record, err := getLedger[protocol.Domain](ctx, node, "domain/"+domain)
	if err != nil {
		return err
	}
	return node.submit(ctx, "I"+domain, "SetDomainAuthority", protocol.AuthorityInput{
		Mutation: protocol.Mutation{ID: domain, ExpectedRevision: record.Revision}, Scope: PurchaseScope, Subject: subject,
	})
}

func (c *Client) publish(ctx context.Context, material framework.PublicMaterial) error {
	key := "certification/" + material.ID
	if material.Kind == "presentation" {
		key = "credential/" + material.ID
	}
	return distribute(ctx, key, func(id string) error {
		return c.nodes[id].Local.ReceiveIdentityMaterial(ctx, material)
	})
}

func (c *Client) Certify(ctx context.Context, domain, id string, window protocol.Window, claims []string) error {
	token, err := c.nodes["T"].certify(ctx, domain, id, window, claims)
	if err != nil {
		return err
	}
	return c.publish(ctx, framework.PublicMaterial{Kind: "certification", ID: id, Token: token})
}

func (c *Domain) certify(ctx context.Context, domain, id string, window protocol.Window, claims []string) (string, error) {
	root, err := c.wallet(ctx, "T")
	if err != nil {
		return "", err
	}
	record, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return "", err
	}
	issuer, err := getLedger[protocol.Identity](ctx, c, "identity/"+record.DID)
	if err != nil {
		return "", err
	}
	key, err := root.privateKey()
	if err != nil {
		return "", err
	}
	token, err := protocol.SignCertification(key, root.Identity.KeyID, protocol.CertificationClaims{
		ID: id, Issuer: root.Identity.DID, Domain: domain, Window: window,
		Scopes: []protocol.IssuerScope{{Issuer: issuer.DID, KeyVersion: issuer.KeyVersion, Claims: claims}},
	})
	if err != nil {
		return "", err
	}
	return token, c.submit(ctx, "T", "CertifyDomain", protocol.CertifyDomainInput{
		Domain: domain, Token: token, ExpectedRevision: record.Revision,
	})
}

func credentialID(identity protocol.Identity) string {
	return fmt.Sprintf("%s-%d", identity.DID, identity.KeyVersion)
}

// IssueIdentity is called once per holder key. Only the issuer's domain sees
// the full credential. The other domains receive the minimal presentation.
func (c *Client) IssueIdentity(ctx context.Context, name string, window protocol.Window) error {
	p, ok := c.actorProfileOf(name)
	if !ok || p.role == "root" || p.role == "issuer" {
		return protocol.Reject(protocol.InvalidSchema, name)
	}
	return c.nodes[p.domain].issueLocal(ctx, name, window, c.publish)
}

func (c *Domain) issueLocal(ctx context.Context, name string, window protocol.Window, publish func(context.Context, framework.PublicMaterial) error) error {
	holder, err := c.registeredActor(ctx, name)
	if err != nil {
		return err
	}
	identity := holder.Identity
	issuer, err := c.registeredActor(ctx, "I"+identity.Domain)
	if err != nil {
		return err
	}
	public, err := protocol.ParsePublicKey(identity.PublicKey)
	if err != nil {
		return err
	}
	jwk, err := protocol.JWK(public)
	if err != nil {
		return err
	}
	key, err := issuer.privateKey()
	if err != nil {
		return err
	}
	id := credentialID(identity)
	material, err := protocol.SignIdentity(key, issuer.Identity.KeyID, protocol.IdentityClaims{
		ID: id, Issuer: issuer.Identity.DID, Subject: identity.DID, SubjectVersion: identity.KeyVersion,
		IssuerVersion: issuer.Identity.KeyVersion, Window: window, Confirmation: protocol.Confirmation{JWK: jwk},
	}, map[string]string{"domain": identity.Domain, "role": identity.Role, "department": "procurement"})
	if err != nil {
		return err
	}
	presentation, err := material.Present("domain", "role")
	if err != nil {
		return err
	}
	if err := c.submit(ctx, "I"+identity.Domain, "RegisterCredential", protocol.Credential{
		ID: id, Subject: identity.DID, Issuer: issuer.Identity.DID, SubjectVersion: identity.KeyVersion,
		IssuerVersion: issuer.Identity.KeyVersion, Digest: protocol.DigestBytes([]byte(material.IssuerJWT)), Window: window,
	}); err != nil {
		return err
	}
	if err := publish(ctx, framework.PublicMaterial{Kind: "presentation", ID: id, Token: presentation}); err != nil {
		return err
	}
	return saveMaterial(ctx, c.Local.Wallet, "credential/"+id, material)
}

func (c *Domain) credentialFor(ctx context.Context, name string) (string, error) {
	p, ok := c.actorProfileOf(name)
	if !ok {
		return "", protocol.Reject(protocol.InvalidSchema, name)
	}
	_, id, err := c.localCredential(ctx, p)
	return id, err
}

// Select the exact wallet key and credential that will be bound into the grant.
func (c *Domain) localCredential(ctx context.Context, p actorProfile) (walletActor, string, error) {
	holder, err := c.registeredActor(ctx, p.name)
	if err != nil {
		return walletActor{}, "", err
	}
	id := credentialID(holder.Identity)
	anchor, err := getLedger[protocol.Credential](ctx, c, "credential/"+id)
	if err != nil {
		return walletActor{}, "", err
	}
	material, err := loadMaterial[protocol.IdentityMaterial](ctx, c.Local.Wallet, "credential/"+id)
	if err != nil {
		return walletActor{}, "", err
	}
	if anchor.ID != id || anchor.Subject != holder.Identity.DID || anchor.Issuer != c.did(p.domain) ||
		anchor.SubjectVersion != holder.Identity.KeyVersion || anchor.Digest != protocol.DigestBytes([]byte(material.IssuerJWT)) {
		return walletActor{}, "", protocol.Reject(protocol.PathInvalid, id)
	}
	if anchor.Status != protocol.Active {
		return walletActor{}, "", protocol.Reject(protocol.Unauthorized, id)
	}
	if !anchor.Window.Current(c.now().Unix()) {
		return walletActor{}, "", protocol.Reject(protocol.GrantExpired, id)
	}
	return holder, id, nil
}
