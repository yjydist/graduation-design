package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"grad/internal/protocol"
)

func (c *Cluster) CreatePath(ctx context.Context, id, mode string, limit int64, depth int, target string) (string, error) {
	if !protocol.ValidRecordID(id) || limit <= 0 || depth < 1 || depth > protocol.MaxDepth {
		return "", protocol.Reject(protocol.InvalidSchema, id)
	}
	profile, ok := actorProfileOf(target)
	if !ok || profile.role != "buyer" {
		return "", protocol.Reject(protocol.Unauthorized, target)
	}
	a, err := c.wallet(ctx, "A1")
	if err != nil {
		return "", err
	}
	owner, err := c.wallet(ctx, "C0")
	if err != nil {
		return "", err
	}
	task, err := getLedger[protocol.Task](ctx, c, "task/"+id)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		window := protocol.Window{NotBefore: c.now().Unix() - 5, Expires: c.now().Add(6 * time.Hour).Unix()}
		task = protocol.Task{ID: id, Mode: mode, PrincipalDomain: "A", Delegate: a.Identity.DID, ResourceDomain: "C",
			ResourceOwner: owner.Identity.DID, AuthorityScope: PurchaseScope, Window: window,
			Rights: protocol.Rights{Resources: []string{Catalog}, Actions: []string{protocol.QuoteRead, protocol.OrderCreate},
				Audiences: []string{"C"}, Constraints: map[string]protocol.Constraint{"amount": {Max: &limit}}}}
		if err := c.submit(ctx, "IA", "RegisterTask", task); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if mode != task.Mode {
		return "", protocol.Reject(protocol.StateConflict, id)
	}
	for _, domain := range []string{"A", "B", "C"} {
		if err := c.Stores[domain].PutTask(ctx, task); err != nil {
			return "", err
		}
	}
	first := "C0"
	if mode == protocol.DomainAuthority {
		first = "A0"
	}
	from := first
	path := assignedPath{Grants: make([]string, 0, depth)}
	var parent protocol.GrantInput
	for i := range depth {
		to := "B0"
		switch {
		case i == 0:
			to = "A1"
		case i == depth-1:
			to = target
		}
		tokenID := fmt.Sprintf("%s-G%d", id, i)
		grant, err := c.createGrant(ctx, task, tokenID, from, to, depth-i-1, task.Rights, parent)
		if err != nil {
			return "", err
		}
		path.Grants = append(path.Grants, grant.Token)
		path.Leaf = grant.Claims.ID
		parent, from = grant, to
	}
	profile, _ = actorProfileOf(from)
	existing, err := loadMaterial[assignedPath](ctx, c.Stores[profile.domain], "path/"+from+"/"+task.ID)
	if err == nil {
		return existing.Leaf, nil
	}
	if protocol.CodeOf(err) != protocol.PathInvalid {
		return "", err
	}
	return path.Leaf, c.assign(ctx, from, task.ID, path)
}

func (c *Cluster) assign(ctx context.Context, actor, task string, path assignedPath) error {
	profile, ok := actorProfileOf(actor)
	if !ok {
		return protocol.Reject(protocol.Unauthorized, actor)
	}
	return saveMaterial(ctx, c.Stores[profile.domain], "path/"+actor+"/"+task, path)
}

func (c *Cluster) createGrant(ctx context.Context, task protocol.Task, id, from, to string, depth int, rights protocol.Rights, parent protocol.GrantInput) (protocol.GrantInput, error) {
	input, err := c.signedGrant(ctx, task, id, from, to, depth, rights, parent)
	if err != nil {
		return input, err
	}
	if err := c.ensure(ctx, "grant/"+id, from, "RegisterGrant", input); err != nil {
		return input, err
	}
	return input, c.deliverGrant(ctx, input)
}

func (c *Cluster) signedGrant(ctx context.Context, task protocol.Task, id, from, to string, depth int, rights protocol.Rights, parent protocol.GrantInput) (protocol.GrantInput, error) {
	prior, err := loadMaterial[protocol.GrantInput](ctx, c.Stores["A"], "grant/"+id)
	if err == nil {
		return prior, nil
	}
	if protocol.CodeOf(err) != protocol.PathInvalid {
		return prior, err
	}
	issuer, err := c.wallet(ctx, from)
	if err != nil {
		return prior, err
	}
	subject, err := c.wallet(ctx, to)
	if err != nil {
		return prior, err
	}
	digest, err := task.Digest()
	if err != nil {
		return prior, err
	}
	claims := protocol.GrantClaims{ID: id, Issuer: issuer.Identity.DID, Subject: subject.Identity.DID,
		IssuerCredential: credentialID(issuer.Identity), SubjectCredential: credentialID(subject.Identity),
		TaskID: task.ID, TaskDigest: digest, Depth: depth, Rights: rights, Window: task.Window}
	if parent.Token != "" {
		claims.ParentID, claims.ParentDigest = parent.Claims.ID, protocol.DigestBytes([]byte(parent.Token))
		claims.Window = parent.Claims.Window
	}
	key, err := issuer.privateKey()
	if err != nil {
		return prior, err
	}
	signed, err := protocol.SignGrant(key, issuer.Identity.KeyID, claims)
	if err != nil {
		return prior, err
	}
	input := protocol.GrantInput{Claims: claims, Token: signed}
	if err := saveMaterial(ctx, c.Stores["A"], "grant/"+id, input); err != nil {
		return prior, err
	}

	return input, nil
}

func (c *Cluster) ListTasks(ctx context.Context) ([]protocol.Task, error) {
	return c.Stores["A"].Tasks(ctx)
}

func (c *Cluster) Delegate(ctx context.Context, actor, taskID, target string, limit int64) (string, error) {
	caller, err := c.delegateWallet(ctx, actor)
	if err != nil {
		return "", err
	}
	profile, ok := actorProfileOf(target)
	if !ok || profile.role != "buyer" || limit <= 0 {
		return "", protocol.Reject(protocol.InvalidSchema, target)
	}
	parent, prefix, err := c.actorGrant(ctx, taskID, caller.Identity.DID)
	if err != nil {
		return "", err
	}
	if parent.Claims.Depth <= 0 {
		return "", protocol.Reject(protocol.DelegationExpansion, parent.Claims.ID)
	}
	task, err := getLedger[protocol.Task](ctx, c, "task/"+taskID)
	if err != nil {
		return "", err
	}
	rights := withAmountLimit(parent.Claims.Rights, limit)
	id, err := operationGrantID(taskID, parent.Claims.ID, target, limit, false)
	if err != nil {
		return "", err
	}
	next, err := c.signedGrant(ctx, task, id, actor, target, parent.Claims.Depth-1, rights, parent)
	if err != nil {
		return "", err
	}
	if err := c.ensure(ctx, "grant/"+id, actor, "RegisterGrant", next); err != nil {
		return "", err
	}
	if err := c.deliverGrant(ctx, next); err != nil {
		return "", err
	}
	return id, c.assign(ctx, target, taskID, assignedPath{Grants: append(prefix, next.Token), Leaf: id})
}

func (c *Cluster) Replace(ctx context.Context, actor, taskID, oldActor, target string, limit int64) (string, error) {
	caller, err := c.delegateWallet(ctx, actor)
	if err != nil {
		return "", err
	}
	profile, ok := actorProfileOf(target)
	if !ok || profile.role != "buyer" || limit <= 0 || oldActor == target {
		return "", protocol.Reject(protocol.InvalidSchema, target)
	}
	path, err := loadMaterial[assignedPath](ctx, c.Stores["B"], "path/"+oldActor+"/"+taskID)
	if err != nil {
		return "", err
	}
	old, hopIndex, err := c.findIssuedHop(ctx, path, caller.Identity.DID)
	if err != nil {
		return "", err
	}
	if old.ParentID == "" {
		return "", protocol.Reject(protocol.Unauthorized, old.ID)
	}
	parent, err := loadMaterial[protocol.GrantInput](ctx, c.Stores["A"], "grant/"+old.ParentID)
	if err != nil {
		return "", err
	}
	task, err := getLedger[protocol.Task](ctx, c, "task/"+taskID)
	if err != nil {
		return "", err
	}
	rights := withAmountLimit(old.Rights, limit)
	id, err := operationGrantID(taskID, old.ID, target, limit, true)
	if err != nil {
		return "", err
	}
	next, err := c.signedGrant(ctx, task, id, actor, target, old.Depth, rights, parent)
	if err != nil {
		return "", err
	}
	if err := c.ensure(ctx, "grant/"+id, actor, "ReplaceGrant", protocol.ReplaceGrantInput{
		Mutation: protocol.Mutation{ID: old.ID, ExpectedRevision: old.Revision}, Replacement: next,
	}); err != nil {
		return "", err
	}
	if err := c.deliverGrant(ctx, next); err != nil {
		return "", err
	}
	grants := append(slices.Clone(path.Grants[:hopIndex]), next.Token)
	return id, c.assign(ctx, target, taskID, assignedPath{Grants: grants, Leaf: id})
}

func (c *Cluster) delegateWallet(ctx context.Context, actor string) (walletActor, error) {
	wallet, err := c.wallet(ctx, actor)
	if err != nil {
		return walletActor{}, err
	}
	if wallet.Identity.Domain != "A" || wallet.Identity.Role != "delegate" {
		return walletActor{}, protocol.Reject(protocol.Unauthorized, actor)
	}
	return wallet, nil
}

func (c *Cluster) actorGrant(ctx context.Context, taskID, did string) (protocol.GrantInput, []string, error) {
	keys, err := c.Stores["A"].MaterialKeys(ctx, "grant/")
	if err != nil {
		return protocol.GrantInput{}, nil, err
	}
	for _, key := range keys {
		material, err := loadMaterial[protocol.GrantInput](ctx, c.Stores["A"], key)
		if err != nil || material.Claims.TaskID != taskID || material.Claims.Subject != did {
			continue
		}
		record, err := getLedger[protocol.Grant](ctx, c, key)
		if err != nil || record.Status != protocol.Active {
			continue
		}
		chain := []string{material.Token}
		for cur := material; cur.Claims.ParentID != ""; {
			cur, err = loadMaterial[protocol.GrantInput](ctx, c.Stores["A"], "grant/"+cur.Claims.ParentID)
			if err != nil {
				return protocol.GrantInput{}, nil, err
			}
			chain = append([]string{cur.Token}, chain...)
		}
		return material, chain, nil
	}
	return protocol.GrantInput{}, nil, protocol.Reject(protocol.PathInvalid, taskID)
}

func (c *Cluster) findIssuedHop(ctx context.Context, path assignedPath, issuerDID string) (protocol.Grant, int, error) {
	id := path.Leaf
	for index := len(path.Grants) - 1; id != "" && index >= 0; index-- {
		grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
		if err != nil {
			return protocol.Grant{}, 0, err
		}
		if grant.Issuer == issuerDID {
			return grant, index, nil
		}
		id = grant.ParentID
	}
	return protocol.Grant{}, 0, protocol.Reject(protocol.Unauthorized, path.Leaf)
}

func withAmountLimit(rights protocol.Rights, limit int64) protocol.Rights {
	cloned := maps.Clone(rights.Constraints)
	if cloned == nil {
		cloned = make(map[string]protocol.Constraint, 1)
	}
	cloned["amount"] = protocol.Constraint{Max: &limit}
	rights.Constraints = cloned
	return rights
}

func operationGrantID(taskID, previous, target string, limit int64, replace bool) (string, error) {
	operation, err := protocol.Digest(struct {
		Previous  string
		Recipient string
		Limit     int64
		Replace   bool
	}{previous, target, limit, replace})
	if err != nil {
		return "", err
	}
	return taskID + "-" + target + "-" + operation[:16], nil
}

func (c *Cluster) GrantStatus(ctx context.Context, id, status string) error {
	grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
	if err != nil {
		return err
	}
	issuer, err := c.nameForDID(ctx, grant.Issuer)
	if err != nil {
		return err
	}
	method := map[string]string{protocol.Suspended: "SuspendGrant", protocol.Active: "ResumeGrant", protocol.Revoked: "RevokeGrant"}[status]
	if method == "" {
		return protocol.Reject(protocol.InvalidSchema, id)
	}
	return c.submit(ctx, issuer, method, protocol.Mutation{ID: id, ExpectedRevision: grant.Revision})
}

func (c *Cluster) nameForDID(ctx context.Context, did string) (string, error) {
	for _, profile := range profiles {
		wallet, err := c.wallet(ctx, profile.name)
		if err != nil {
			return "", err
		}
		if wallet.Identity.DID == did {
			return profile.name, nil
		}
	}
	return "", protocol.Reject(protocol.PathInvalid, did)
}

func (c *Cluster) Rotate(ctx context.Context, name string) error {
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	profile, _ := actorProfileOf(name)
	current, err := getLedger[protocol.Identity](ctx, c, "identity/"+wallet.Identity.DID)
	if err != nil {
		return err
	}
	next, err := newWalletActor(profile, current.Manager, current.DID, current.KeyVersion+1, current.AccountCommitment)
	if err != nil {
		return err
	}
	if err := c.submit(ctx, name, "RotateKey", protocol.RotateInput{
		Mutation: protocol.Mutation{ID: current.DID, ExpectedRevision: current.Revision}, Key: next.Identity.ApplicationKey,
	}); err != nil {
		return err
	}
	return saveMaterial(ctx, c.Stores[profile.domain], "actor/"+name, next)
}

// RevokeDelegation accepts only grants on the requesting A delegate's path.
func (c *Cluster) RevokeDelegation(ctx context.Context, name, id string) error {
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	if wallet.Identity.Domain != "A" || wallet.Identity.Role != "delegate" {
		return protocol.Reject(protocol.Unauthorized, "")
	}
	grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
	if err != nil {
		return err
	}
	if grant.Issuer == wallet.Identity.DID || grant.Subject == wallet.Identity.DID {
		return c.submit(ctx, name, "RevokeGrant", protocol.Mutation{ID: id, ExpectedRevision: grant.Revision})
	}
	for parent := grant.ParentID; parent != ""; {
		ancestor, err := getLedger[protocol.Grant](ctx, c, "grant/"+parent)
		if err != nil {
			return err
		}
		if ancestor.Issuer == wallet.Identity.DID {
			return c.submit(ctx, name, "RevokeGrant", protocol.Mutation{ID: id, ExpectedRevision: grant.Revision})
		}
		parent = ancestor.ParentID
	}
	return protocol.Reject(protocol.Unauthorized, id)
}

// GrantTree reads ledger status for each locally issued or delivered grant.
func (c *Cluster) GrantTree(ctx context.Context, task string) ([]protocol.Grant, error) {
	if task == "" {
		return []protocol.Grant{}, nil
	}
	trees, err := c.readGrantTrees(ctx, task)
	if err != nil {
		return nil, err
	}
	if grants := trees[task]; grants != nil {
		return grants, nil
	}
	return []protocol.Grant{}, nil
}

// readGrantTrees uses the local index to find committed grants, including grants
// that no longer have an assigned path. An empty task selects all trees.
func (c *Cluster) readGrantTrees(ctx context.Context, task string) (map[string][]protocol.Grant, error) {
	keys, err := c.Stores["A"].MaterialKeys(ctx, "grant/")
	if err != nil {
		return nil, err
	}
	grants := make(map[string][]protocol.Grant)
	for _, key := range keys {
		material, err := loadMaterial[protocol.GrantInput](ctx, c.Stores["A"], key)
		if err != nil {
			return grants, err
		}
		taskID := material.Claims.TaskID
		if task != "" && taskID != task {
			continue
		}
		grant, err := getLedger[protocol.Grant](ctx, c, key)
		if protocol.CodeOf(err) == protocol.PathInvalid {
			continue
		}
		if err != nil {
			return grants, err
		}
		grants[taskID] = append(grants[taskID], grant)
	}
	return grants, nil
}

// ReceiveGrant persists public delegation material after verifying its committed anchor.
func (c *Cluster) ReceiveGrant(ctx context.Context, domain string, input protocol.GrantInput) error {
	id := input.Claims.ID
	if !protocol.ValidRecordID(id) || c.Stores[domain] == nil || domain == "T" {
		return protocol.Reject(protocol.InvalidSchema, id)
	}
	grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
	if err != nil {
		return err
	}
	incoming, err := protocol.Digest(input.Claims)
	if err != nil {
		return err
	}
	anchored, err := protocol.Digest(grant.GrantClaims)
	if err != nil {
		return err
	}
	if incoming != anchored || protocol.DigestBytes([]byte(input.Token)) != grant.Digest {
		return protocol.Reject(protocol.PathInvalid, id)
	}
	return saveMaterial(ctx, c.Stores[domain], "grant/"+id, input)
}

func (c *Cluster) deliverGrant(ctx context.Context, input protocol.GrantInput) error {
	for _, domain := range []string{"B", "C"} {
		var err error
		if c.Delivery == nil {
			err = c.ReceiveGrant(ctx, domain, input)
		} else {
			err = c.Delivery.DeliverGrant(ctx, domain, input)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
