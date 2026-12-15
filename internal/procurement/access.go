package procurement

import (
	"context"

	"grad/internal/framework"
	"grad/internal/protocol"
)

// BuyerAssignment returns the limit on a delivered, currently active B wallet
// path. C independently verifies each subsequent quote or order.
func (c *Scene) BuyerAssignment(ctx context.Context, actor, task string) (string, int64, error) {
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

func (c *Scene) Quote(ctx context.Context, actor, task, product string, quantity int64) (Execution, error) {
	return c.execute(ctx, actor, protocol.AccessRequest{TaskID: task, Action: QuoteRead, Attributes: map[string]any{"productId": product, "quantity": quantity}})
}

func (c *Scene) Order(ctx context.Context, actor, task, quote string) (Execution, error) {
	wallet, err := c.WalletView(ctx, actor)
	if err != nil {
		return Execution{}, err
	}
	id, err := protocol.Digest([]string{wallet.DID, task, OrderCreate, quote})
	if err != nil {
		return Execution{}, err
	}
	return c.execute(ctx, actor, protocol.AccessRequest{TaskID: task, Action: OrderCreate, Attributes: map[string]any{"quoteId": quote}, IdempotencyKey: id})
}

func (c *Scene) execute(ctx context.Context, actor string, request protocol.AccessRequest) (Execution, error) {
	proof, err := c.Evidence(ctx, actor, request, nil)
	if err != nil {
		return Execution{}, err
	}
	hash, err := protocol.Digest(proof.Request)
	if err != nil {
		return Execution{}, err
	}
	result, err := c.Access.Execute(ctx, proof)
	result.SubmittedHash = hash
	return result, err
}

// Evidence builds a signed request without exposing any wallet private keys.
// Empty disclosure selections use the wallet default.
func (c *Scene) Evidence(ctx context.Context, name string, req protocol.AccessRequest, disclose []string) (protocol.AccessEvidence, error) {
	profile, ok := c.actorProfileOf(name)
	if !ok {
		return protocol.AccessEvidence{}, protocol.Reject(protocol.Unauthorized, name)
	}
	req.Audience, req.Resource = "C", Catalog
	if !req.Valid() {
		return protocol.AccessEvidence{}, protocol.Reject(protocol.InvalidSchema, "")
	}
	in := proofRequest{Actor: name, Request: req, Disclose: disclose}
	if c.Local.Domain == profile.domain {
		return c.present(ctx, in)
	}
	// The caller's gateway may use an isolated experiment store. Confirm the remote
	// assignment before reserving a slot there. The signing wallet reloads its own path.
	if _, err := c.assigned(ctx, name, req.TaskID); err != nil {
		return protocol.AccessEvidence{}, err
	}
	challenge, err := c.requestChallenge(ctx, c.actorDID(profile), req)
	if err != nil {
		return protocol.AccessEvidence{}, err
	}
	in.Challenge = challenge
	var evidence protocol.AccessEvidence
	err = c.Peers.post(ctx, profile.domain, "/scene/presentation", in, &evidence)
	return evidence, err
}

func (c *Scene) requestChallenge(ctx context.Context, did string, req protocol.AccessRequest) (protocol.Challenge, error) {
	hash, err := protocol.Digest(req)
	if err != nil {
		return protocol.Challenge{}, err
	}
	return c.Access.Challenge(ctx, protocol.ChallengeRequest{Actor: did, TaskID: req.TaskID, Audience: req.Audience, RequestHash: hash})
}

func (c *Scene) present(ctx context.Context, in proofRequest) (protocol.AccessEvidence, error) {
	name, req, disclose, challenge := in.Actor, in.Request, in.Disclose, in.Challenge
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
	if challenge.ID == "" {
		challenge, err = c.requestChallenge(ctx, actor.DID, req)
		if err != nil {
			return proof, err
		}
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

func (c *Scene) Decisions(ctx context.Context, name string) ([]framework.Decision, error) {
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return nil, err
	}
	return c.Audit.Decisions(ctx, wallet.Identity.DID, c.AuditReadToken)
}
