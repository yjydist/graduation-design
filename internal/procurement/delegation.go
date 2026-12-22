package procurement

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"grad/internal/protocol"
)

const (
	// Limit elevated-risk handovers to a short, signed window in the prototype.
	RestrictedGrantLifetime = 10 * time.Second
	operationDigestLength   = 16
	MaxTaskIDBytes          = protocol.MaxRecordIDBytes - len("-B1-") - operationDigestLength
)

// CreatePath registers a new task and delivers its grants. A one-hop resource
// grant goes directly from C0 to the buyer. A failed task cannot be resumed.
func (c *Client) CreatePath(ctx context.Context, id, mode string, limit int64, depth int, target string) (string, error) {
	return c.CreateConstrainedPath(ctx, id, mode, limit, depth, target, nil)
}

func (c *Client) CreateConstrainedPath(ctx context.Context, id, mode string, limit int64, depth int, target string, constraints map[string]protocol.Constraint) (string, error) {
	_, overridesLimit := constraints["business.amount"]
	if !protocol.ValidRecordID(id) || id == "." || id == ".." || len(id) > MaxTaskIDBytes || limit <= 0 || depth < 1 || depth > protocol.MaxDepth ||
		!slices.Contains(protocol.RootModes(), mode) || depth == 1 && mode != protocol.ResourcePreauth || overridesLimit {
		return "", protocol.Reject(protocol.InvalidSchema, id)
	}
	buyer, ok := c.actorProfileOf(target)
	if !ok || buyer.role != "buyer" {
		return "", protocol.Reject(protocol.Unauthorized, target)
	}
	rights := withAmountLimit(protocol.Rights{Resources: []string{Catalog}, Actions: []string{QuoteRead, OrderCreate},
		Audiences: []string{"C"}, Constraints: constraints}, limit)
	if !rights.Valid() || !fitsEvidence(id, depth, rights) {
		return "", protocol.Reject(protocol.InvalidSchema, id)
	}
	delegate, _ := c.actorProfileOf("A1")
	if depth == 1 {
		delegate = buyer
	}
	owner, _ := c.actorProfileOf("C0")
	principal := c.nodes[delegate.domain]
	now := principal.now()
	task := protocol.Task{ID: id, Mode: mode, PrincipalDomain: delegate.domain, Delegate: c.actorDID(delegate), ResourceDomain: owner.domain,
		ResourceOwner: c.actorDID(owner), AuthorityScope: PurchaseScope, Rights: rights,
		Window: protocol.Window{NotBefore: now.Unix() - 5, Expires: now.Add(6 * time.Hour).Unix()}}
	// RegisterTask checks uniqueness atomically across both principal domains.
	if err := principal.submit(ctx, "I"+delegate.domain, "RegisterTask", task); err != nil {
		return "", err
	}
	record, err := getLedger[protocol.Domain](ctx, principal, "domain/"+delegate.domain)
	if err != nil {
		return "", err
	}
	first, err := c.profileForDID(task.RootIssuer(record))
	if err != nil {
		return "", err
	}
	if first.domain != delegate.domain {
		key := "task/" + id
		if err := waitForAnchor(ctx, key, func() error {
			_, err := getLedger[protocol.Task](ctx, c.nodes[first.domain], key)
			return err
		}); err != nil {
			return "", err
		}
	}
	from, parent := first.name, ""
	for i := range depth {
		to := "B0"
		if i == depth-1 {
			to = target
		} else if i%2 == 0 {
			to = "A1"
		}
		parent, err = c.issue(ctx, grantStep{task: id, id: pathGrantID(id, i), from: from, to: to, parent: parent, depth: depth - i - 1})
		if err != nil {
			return parent, err
		}
		from = to
	}
	return parent, nil
}

func pathGrantID(task string, hop int) string { return fmt.Sprintf("%s-G%d", task, hop) }

// IssueRootGrant lets the security experiment exercise the registry's current
// authority check with the named issuer's actual signing identity.
func (c *Client) IssueRootGrant(ctx context.Context, task, id, issuer, delegate string, remainingDepth int) error {
	_, err := c.issue(ctx, grantStep{task: task, id: id, from: issuer, to: delegate, depth: remainingDepth})
	return err
}

type grantStep struct {
	task, id, from, to, parent string
	depth                      int
	limit                      int64
	replace                    *protocol.Grant
	restricted                 bool
}

// issue returns an ID only after the ledger acknowledges the grant. If
// distribution fails the caller sees both the committed ID and the error.
func (c *Client) issue(ctx context.Context, step grantStep) (string, error) {
	issuer, ok := c.actorProfileOf(step.from)
	if !ok {
		return "", protocol.Reject(protocol.Unauthorized, step.from)
	}
	subject, ok := c.actorProfileOf(step.to)
	if !ok {
		return "", protocol.Reject(protocol.Unauthorized, step.to)
	}
	recipient := c.nodes[subject.domain]
	credential, err := recipient.credentialFor(ctx, step.to)
	if err != nil {
		return "", err
	}
	input, err := c.nodes[issuer.domain].issueGrant(ctx, step, issuer, subject, credential)
	if err != nil {
		return "", err
	}
	err = distribute(ctx, "grant/"+step.id, func(domain string) error {
		return c.nodes[domain].Local.ReceiveGrant(ctx, input)
	})
	if err == nil && subject.role == "buyer" {
		err = recipient.installPath(ctx, subject, step.task, step.id)
	}
	return step.id, err
}

// The issuer reads its own ledger and delivered parent. The signing key never
// leaves this domain. An uncertain submission is never replayed.
func (d *Domain) issueGrant(ctx context.Context, step grantStep, issuer, subject actorProfile, credential string) (protocol.GrantInput, error) {
	var input protocol.GrantInput
	signer, signerID, err := d.localCredential(ctx, issuer)
	if err != nil {
		return input, err
	}
	claims := protocol.GrantClaims{ID: step.id, Issuer: signer.Identity.DID, Subject: d.actorDID(subject), IssuerCredential: signerID, SubjectCredential: credential,
		TaskID: step.task, Depth: step.depth}
	if step.parent == "" {
		task, err := getLedger[protocol.Task](ctx, d, "task/"+step.task)
		if err != nil {
			return input, err
		}
		claims.TaskDigest, err = task.Digest()
		if err != nil {
			return input, err
		}
		claims.Window, claims.Rights = task.Window, task.Rights
	} else {
		parent, err := loadMaterial[protocol.GrantInput](ctx, d.Local.Wallet, "grant/"+step.parent)
		if err != nil {
			return input, err
		}
		if parent.Claims.TaskID != step.task || parent.Claims.SubjectCredential != signerID {
			return input, protocol.Reject(protocol.StateConflict, step.parent)
		}
		claims.TaskDigest = parent.Claims.TaskDigest
		claims.ParentID, claims.ParentDigest = step.parent, protocol.DigestBytes([]byte(parent.Token))
		claims.Window, claims.Rights = parent.Claims.Window, parent.Claims.Rights
	}
	if old := step.replace; old != nil {
		// The old signed window is already contained in its parent's window.
		claims.Window, claims.Rights = old.Window, old.Rights
		if step.restricted {
			now := d.now()
			claims.NotBefore = max(claims.NotBefore, now.Unix())
			claims.Expires = min(claims.Expires, now.Add(RestrictedGrantLifetime).Unix())
		}
	}
	if step.limit > 0 {
		claims.Rights = withAmountLimit(claims.Rights, step.limit)
	}
	private, err := signer.privateKey()
	if err != nil {
		return input, err
	}
	input.Claims = claims
	input.Token, err = protocol.SignGrant(private, signer.Identity.KeyID, claims)
	if err != nil {
		return input, err
	}
	if old := step.replace; old != nil {
		return input, d.submit(ctx, issuer.name, "ReplaceGrant", protocol.ReplaceGrantInput{
			Mutation: protocol.Mutation{ID: old.ID, ExpectedRevision: old.Revision}, Replacement: input})
	}
	return input, d.submit(ctx, issuer.name, "RegisterGrant", input)
}

func withAmountLimit(rights protocol.Rights, limit int64) protocol.Rights {
	cloned := maps.Clone(rights.Constraints)
	if cloned == nil {
		cloned = make(map[string]protocol.Constraint, 1)
	}
	cloned["business.amount"] = protocol.Constraint{Max: &limit}
	rights.Constraints = cloned
	return rights
}

// Delegate issues a narrower grant under A1's original task grant.
func (c *Client) Delegate(ctx context.Context, actor, taskID, target string, limit int64, operationID string) (string, error) {
	return c.assign(ctx, actor, taskID, "", target, limit, operationID)
}

// Replace atomically revokes the issuer's hop on the old buyer's path and
// registers a direct grant to the new buyer. Wallet delivery follows commit.
func (c *Client) Replace(ctx context.Context, actor, taskID, oldActor, target string, limit int64, operationID string) (string, error) {
	if oldActor == "" || oldActor == target {
		return "", protocol.Reject(protocol.InvalidSchema, oldActor)
	}
	return c.assign(ctx, actor, taskID, oldActor, target, limit, operationID)
}

// A authorizes the caller against its own wallet before inspecting either path.
func (a *Domain) delegatorDID(ctx context.Context, actor string) (string, error) {
	if a == nil || a.Local.Domain != "A" {
		return "", protocol.Reject(protocol.StateConflict, "A")
	}
	signer, err := a.wallet(ctx, actor)
	if err != nil {
		return "", err
	}
	if signer.Identity.Role != "delegate" {
		return "", protocol.Reject(protocol.Unauthorized, actor)
	}
	return signer.Identity.DID, nil
}

func (c *Client) assign(ctx context.Context, actor, task, oldActor, target string, limit int64, operation string) (string, error) {
	a := c.nodes["A"]
	issuer, err := a.delegatorDID(ctx, actor)
	if err != nil {
		return "", err
	}
	buyer, ok := c.actorProfileOf(target)
	if !ok || buyer.role != "buyer" || limit <= 0 || !protocol.ValidRecordID(operation) || !protocol.ValidRecordID(task) || len(task) > MaxTaskIDBytes {
		return "", protocol.Reject(protocol.InvalidSchema, target)
	}
	step := grantStep{from: actor, to: target, task: task, limit: limit}
	name := actor
	if oldActor == "" {
		parent, err := getLedger[protocol.Grant](ctx, a, "grant/"+pathGrantID(task, 0))
		if err != nil {
			return "", err
		}
		if parent.Subject != issuer || parent.Status != protocol.Active {
			return "", protocol.Reject(protocol.PathInvalid, parent.ID)
		}
		if parent.Depth < 1 {
			return "", protocol.Reject(protocol.DelegationExpansion, parent.ID)
		}
		step.parent, step.depth = parent.ID, parent.Depth-1
	} else {
		old, ok := c.actorProfileOf(oldActor)
		if !ok || old.role != "buyer" {
			return "", protocol.Reject(protocol.InvalidSchema, oldActor)
		}
		path, err := c.nodes[old.domain].assigned(ctx, oldActor, task)
		if err != nil {
			return "", err
		}
		view, err := a.Ledger.Snapshot(ctx, path.Leaf, a.now().Unix())
		if err != nil {
			return "", err
		}
		if view.Task.ID != task || len(view.Grants) == 0 || view.Grants[len(view.Grants)-1].Subject != c.actorDID(old) {
			return "", protocol.Reject(protocol.PathInvalid, path.Leaf)
		}
		for _, grant := range slices.Backward(view.Grants) {
			if grant.Issuer == issuer && grant.ParentID != "" {
				step.replace = &grant
				step.parent, step.depth = grant.ParentID, grant.Depth
				break
			}
		}
		if step.replace == nil {
			return "", protocol.Reject(protocol.Unauthorized, actor)
		}
		risk, err := c.nodes["C"].GatewayStore.Risk(ctx, task)
		if err != nil {
			return "", err
		}
		step.restricted = risk != "" && risk != Normal
		name = target
	}
	step.id = task + "-" + name + "-" + protocol.DigestBytes([]byte(operation))[:operationDigestLength]
	return c.issue(ctx, step)
}

func (c *Client) GrantStatus(ctx context.Context, id, status string) error {
	method := map[string]string{protocol.Suspended: "SuspendGrant", protocol.Active: "ResumeGrant", protocol.Revoked: "RevokeGrant"}[status]
	if method == "" || !protocol.ValidRecordID(id) {
		return protocol.Reject(protocol.InvalidSchema, id)
	}
	key := "grant/" + id
	grant, err := getLedger[protocol.Grant](ctx, c.nodes["C"], key)
	if err != nil {
		return err
	}
	issuer, err := c.profileForDID(grant.Issuer)
	if err != nil {
		return err
	}
	node := c.nodes[issuer.domain]
	if issuer.domain != "C" {
		grant, err = getLedger[protocol.Grant](ctx, node, key)
		if err != nil {
			return err
		}
		if grant.Issuer != c.actorDID(issuer) {
			return protocol.Reject(protocol.Unauthorized, id)
		}
	}
	return node.submit(ctx, issuer.name, method, protocol.Mutation{ID: id, ExpectedRevision: grant.Revision})
}

func (c Topology) profileForDID(did string) (actorProfile, error) {
	for _, profile := range c.profiles() {
		if c.actorDID(profile) == did {
			return profile, nil
		}
	}
	return actorProfile{}, protocol.Reject(protocol.PathInvalid, did)
}

func (c *Client) GrantTree(ctx context.Context, task string) ([]protocol.Grant, error) {
	return c.nodes["A"].Local.Grants(ctx, task)
}

// ActiveGrant checks the entire path on C's peer at the decision timestamp.
func (c *Client) ActiveGrant(ctx context.Context, id string, at int64) (protocol.Grant, error) {
	view, err := c.nodes["C"].Ledger.Snapshot(ctx, id, at)
	if err != nil {
		return protocol.Grant{}, err
	}
	if len(view.Grants) == 0 || view.Grants[len(view.Grants)-1].ID != id {
		return protocol.Grant{}, protocol.Reject(protocol.PathInvalid, id)
	}
	return view.Grants[len(view.Grants)-1], nil
}
