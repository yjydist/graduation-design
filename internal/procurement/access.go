package procurement

import (
	"context"
	"maps"

	"grad/internal/protocol"
)

// BuyerAssignment returns the limit on a delivered, currently active B wallet
// path. C independently verifies each subsequent quote or order.
func (c *Domain) BuyerAssignment(ctx context.Context, actor, task string) (string, int64, error) {
	profile, ok := c.actorProfileOf(actor)
	if !ok || profile.role != "buyer" || c.Local.Domain != "B" {
		return "", 0, protocol.Reject(protocol.Unauthorized, actor)
	}
	wallet, err := c.wallet(ctx, actor)
	if err != nil {
		return "", 0, err
	}
	did := wallet.Identity.DID
	if did != c.actorDID(profile) || wallet.Identity.Role != profile.role {
		return "", 0, protocol.Reject(protocol.Unauthorized, actor)
	}
	path, err := c.assigned(ctx, actor, task)
	if err != nil {
		return "", 0, err
	}
	view, err := c.Ledger.Snapshot(ctx, path.Leaf, c.now().Unix())
	if err != nil {
		return "", 0, err
	}
	if view.Task.ID != task || len(view.Grants) == 0 || len(view.Grants) != len(path.Grants) {
		return "", 0, protocol.Reject(protocol.PathInvalid, task)
	}
	for i, grant := range view.Grants {
		if protocol.DigestBytes([]byte(path.Grants[i])) != grant.Digest {
			return "", 0, protocol.Reject(protocol.PathInvalid, grant.ID)
		}
	}
	leaf := view.Grants[len(view.Grants)-1]
	limit := leaf.Rights.Constraints["business.amount"].Max
	if leaf.ID != path.Leaf || leaf.Subject != did || limit == nil || *limit <= 0 {
		return "", 0, protocol.Reject(protocol.PathInvalid, path.Leaf)
	}
	if view.Identities[did].ApplicationKey != wallet.Identity.ApplicationKey {
		return "", 0, protocol.Reject(protocol.KeyVersionStale, did)
	}
	return did, *limit, nil
}

func quoteRequest(task, product string, quantity int64) protocol.AccessRequest {
	return protocol.AccessRequest{Audience: "C", Resource: Catalog, TaskID: task, Action: QuoteRead, Attributes: map[string]any{"productId": product, "quantity": quantity}}
}

func (c *Client) Quote(ctx context.Context, actor, task, product string, quantity int64) (Execution, error) {
	return c.execute(ctx, actor, quoteRequest(task, product, quantity))
}

func (c *Domain) Quote(ctx context.Context, actor, task, product string, quantity int64) (Execution, error) {
	return c.execute(ctx, c.Access, actor, quoteRequest(task, product, quantity))
}

func (c *Client) Order(ctx context.Context, actor, task, quote string) (Execution, error) {
	req, err := c.order(ctx, actor, task, quote)
	if err != nil {
		return Execution{}, err
	}
	return c.execute(ctx, actor, req)
}

func (c *Domain) Order(ctx context.Context, actor, task, quote string) (Execution, error) {
	req, err := c.order(ctx, actor, task, quote)
	if err != nil {
		return Execution{}, err
	}
	return c.execute(ctx, c.Access, actor, req)
}

func (c Topology) order(ctx context.Context, actor, task, quote string) (protocol.AccessRequest, error) {
	wallet, err := c.WalletView(ctx, actor)
	if err != nil {
		return protocol.AccessRequest{}, err
	}
	return orderRequest(wallet.DID, task, quote)
}

// Reconciliation uses the same request and idempotency key as the wallet.
func orderRequest(did, task, quote string) (protocol.AccessRequest, error) {
	id, err := protocol.Digest([]string{did, task, OrderCreate, quote})
	return protocol.AccessRequest{Audience: "C", Resource: Catalog, TaskID: task, Action: OrderCreate, Attributes: protocol.Attributes{"quoteId": quote}, IdempotencyKey: id}, err
}

func (c *Client) execute(ctx context.Context, actor string, req protocol.AccessRequest) (Execution, error) {
	profile, ok := c.actorProfileOf(actor)
	if !ok {
		return Execution{}, protocol.Reject(protocol.Unauthorized, actor)
	}
	return c.nodes[profile.domain].execute(ctx, c.Access, actor, req)
}

func (c *Domain) execute(ctx context.Context, access Access, actor string, request protocol.AccessRequest) (Execution, error) {
	proof, err := c.present(ctx, access, actor, request, nil)
	if err != nil {
		return Execution{}, err
	}
	hash, err := protocol.Digest(proof.Request)
	if err != nil {
		return Execution{}, err
	}
	result, err := access.Execute(ctx, proof)
	result.SubmittedHash = hash
	return result, err
}

// Evidence builds a signed request without exposing any wallet private keys.
// Empty disclosure selections use the wallet default.
func (c *Client) Evidence(ctx context.Context, name string, req protocol.AccessRequest, disclose []string) (protocol.AccessEvidence, error) {
	// The caller can reuse its purchase inputs while testing a modified proof.
	req.Attributes = maps.Clone(req.Attributes)
	req.Audience, req.Resource = "C", Catalog
	profile, ok := c.actorProfileOf(name)
	if !ok {
		return protocol.AccessEvidence{}, protocol.Reject(protocol.Unauthorized, name)
	}
	return c.nodes[profile.domain].present(ctx, c.Access, name, req, disclose)
}

// Sign only inside the holder's domain and only after loading the delivered
// path. An experiment can supply its own challenge and execution gateway.
func (c *Domain) present(ctx context.Context, access Access, name string, req protocol.AccessRequest, disclose []string) (protocol.AccessEvidence, error) {
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return protocol.AccessEvidence{}, err
	}
	actor := wallet.Identity
	if !req.Valid() || req.Resource != Catalog || req.Audience != "C" {
		return protocol.AccessEvidence{}, protocol.Reject(protocol.Unauthorized, name)
	}
	local := c.Local.Wallet
	path, err := loadMaterial[assignedPath](ctx, local, "path/"+name+"/"+req.TaskID)
	if err != nil {
		return protocol.AccessEvidence{}, err
	}
	task, err := getLedger[protocol.Task](ctx, c, "task/"+req.TaskID)
	if err != nil {
		return protocol.AccessEvidence{}, err
	}
	leaf, err := loadMaterial[protocol.GrantInput](ctx, local, "grant/"+path.Leaf)
	if err != nil {
		return protocol.AccessEvidence{}, err
	}
	proof := protocol.AccessEvidence{Request: req, Task: task, LeafID: path.Leaf, Grants: path.Grants,
		Ancestors: make(map[string]string), Certifications: make(map[string]string)}
	// The grant path is locally delivered. Anchors and the current domain
	// certification index are public records.
	domains := map[string]bool{task.PrincipalDomain: true, task.ResourceDomain: true, actor.Domain: true}
	current := leaf
	for range protocol.MaxDepth {
		issuer, err := c.profileForDID(current.Claims.Issuer)
		if err != nil {
			return proof, err
		}
		domains[issuer.domain] = true
		for _, id := range []string{current.Claims.IssuerCredential, current.Claims.SubjectCredential} {
			if id == leaf.Claims.SubjectCredential || proof.Ancestors[id] != "" {
				continue
			}
			presentation, err := loadMaterial[string](ctx, local, "presentation/"+id)
			if err != nil {
				return proof, err
			}
			proof.Ancestors[id] = presentation
		}
		if current.Claims.ParentID == "" {
			break
		}
		current, err = loadMaterial[protocol.GrantInput](ctx, local, "grant/"+current.Claims.ParentID)
		if err != nil {
			return proof, err
		}
	}
	for domain := range domains {
		record, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
		if err != nil {
			return proof, err
		}
		token, err := loadMaterial[string](ctx, local, "certification/"+record.Certification)
		if err != nil {
			return proof, err
		}
		proof.Certifications[record.Certification] = token
	}
	material, err := loadMaterial[protocol.IdentityMaterial](ctx, local, "credential/"+leaf.Claims.SubjectCredential)
	if err != nil {
		return proof, err
	}
	if len(disclose) == 0 {
		disclose = []string{"domain", "role"}
	}
	presentation, err := material.Present(disclose...)
	if err != nil {
		return proof, err
	}
	key, err := wallet.privateKey()
	if err != nil {
		return proof, err
	}
	if access == nil {
		return proof, protocol.Reject(protocol.StateUnavailable, req.Audience)
	}
	hash, err := protocol.Digest(req)
	if err != nil {
		return proof, err
	}
	challenge, err := access.Challenge(ctx, protocol.ChallengeRequest{Actor: actor.DID, TaskID: req.TaskID, Audience: req.Audience, RequestHash: hash})
	if err != nil {
		return proof, err
	}
	if challenge.Actor != actor.DID {
		return proof, protocol.Reject(protocol.Unauthorized, name)
	}
	proof.ChallengeID = challenge.ID
	binding, err := proof.BindingFor(challenge)
	if err != nil {
		return proof, err
	}
	binding.IssuedAt = c.now().Unix()
	proof.LeafPresentation, err = protocol.BindPresentation(presentation, key, actor.KeyID, binding)
	return proof, err
}
