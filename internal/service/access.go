package service

import (
	"context"
	"slices"

	"grad/internal/protocol"
)

func (c *Cluster) Quote(ctx context.Context, actor, task, product string, quantity int64) (Execution, error) {
	return c.execute(ctx, actor, protocol.AccessRequest{TaskID: task, Action: protocol.QuoteRead, Product: product, Quantity: quantity})
}

func (c *Cluster) Order(ctx context.Context, actor, task, quote string) (Execution, error) {
	wallet, err := c.wallet(ctx, actor)
	if err != nil {
		return Execution{}, err
	}
	id, err := protocol.Digest([]string{wallet.Identity.DID, task, protocol.OrderCreate, quote})
	if err != nil {
		return Execution{}, err
	}
	return c.execute(ctx, actor, protocol.AccessRequest{TaskID: task, Action: protocol.OrderCreate, QuoteID: quote, IdempotencyKey: id})
}

func (c *Cluster) execute(ctx context.Context, actor string, request protocol.AccessRequest) (Execution, error) {
	proof, err := c.Evidence(ctx, actor, request, nil)
	if err != nil {
		return Execution{}, err
	}
	return c.Access.Execute(ctx, proof)
}

// Evidence builds a signed request without exposing any wallet private keys.
// Empty disclosure selections use just domain and role.
func (c *Cluster) Evidence(ctx context.Context, name string, req protocol.AccessRequest, disclose []string) (protocol.AccessEvidence, error) {
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return protocol.AccessEvidence{}, err
	}
	actor := wallet.Identity
	req.Actor, req.Audience, req.Resource = actor.DID, "C", Catalog
	if !req.Valid() {
		return protocol.AccessEvidence{}, protocol.Reject(protocol.InvalidSchema, "")
	}
	local := c.Stores[actor.Domain]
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
	current := leaf
	for range protocol.MaxDepth {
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
	for _, domain := range []string{"A", "B", "C"} {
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
	hash, err := protocol.Digest(req)
	if err != nil {
		return proof, err
	}
	challenge, err := c.Access.Challenge(ctx, protocol.ChallengeRequest{Actor: actor.DID, TaskID: req.TaskID, Audience: req.Audience, RequestHash: hash})
	if err != nil {
		return proof, err
	}
	proof.ChallengeID = challenge.ID
	binding, err := proof.BindingFor(challenge)
	if err != nil {
		return proof, err
	}
	binding.IssuedAt = c.now().Unix()
	key, err := wallet.privateKey()
	if err != nil {
		return proof, err
	}
	proof.LeafPresentation, err = protocol.BindPresentation(presentation, key, actor.KeyID, binding)
	return proof, err
}

func (c *Cluster) IssueToken(ctx context.Context, name, token string, expires int64) error {
	profile, ok := actorProfileOf(name)
	if !ok {
		return protocol.Reject(protocol.Unauthorized, name)
	}
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	return c.Stores[profile.domain].PutToken(ctx, token, TokenScope{Domain: profile.domain, Actor: name, DID: wallet.Identity.DID, Role: wallet.Identity.Role}, expires)
}

func (c *Cluster) Authenticate(ctx context.Context, domain, token string, roles ...string) (TokenScope, error) {
	if c.Stores[domain] == nil || protocol.ValidateNonce(token) != nil {
		return TokenScope{}, protocol.Reject(protocol.Unauthorized, "")
	}
	scope, err := c.Stores[domain].Token(ctx, token, c.now().Unix())
	if err != nil {
		return TokenScope{}, err
	}
	if scope.Domain != domain || len(roles) > 0 && !slices.Contains(roles, scope.Role) {
		return TokenScope{}, protocol.Reject(protocol.Unauthorized, "")
	}
	wallet, err := c.wallet(ctx, scope.Actor)
	if err != nil || wallet.Identity.DID != scope.DID || wallet.Identity.Role != scope.Role {
		return TokenScope{}, protocol.Reject(protocol.Unauthorized, "")
	}
	return scope, nil
}

func (c *Cluster) Decisions(ctx context.Context, name string) ([]Decision, error) {
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return nil, err
	}
	return c.GatewayStore.Decisions(ctx, wallet.Identity.DID)
}
