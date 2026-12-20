package procurement

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

const (
	operationDigestLength = 16
	MaxTaskIDBytes        = protocol.MaxRecordIDBytes - len("-B1-") - operationDigestLength
)

// CreatePath delivers a signed procurement path. A one-hop resource task grants directly to the buyer.
func (c *Scene) CreatePath(ctx context.Context, id, mode string, limit int64, depth int, target string) (string, error) {
	return c.createPath(ctx, pathRequest{ID: id, Mode: mode, Limit: limit, Depth: depth, Target: target})
}

// CreateConstrainedPath anchors additional constraints in a new procurement task before issuing its grants.
func (c *Scene) CreateConstrainedPath(ctx context.Context, id, mode string, limit int64, depth int, target string, constraints map[string]protocol.Constraint) (string, error) {
	return c.createPath(ctx, pathRequest{ID: id, Mode: mode, Limit: limit, Depth: depth, Target: target, Constraints: constraints})
}

// bindRequest reserves one immutable request before any remote signing or delivery.
func (c *Scene) bindRequest(ctx context.Context, key, id string, request any) error {
	wire, err := protocol.MarshalCanonical(request)
	if err != nil {
		return err
	}
	original, err := c.Local.Wallet.KeepMaterial(ctx, key+"/"+id, wire)
	if err != nil {
		return err
	}
	if !bytes.Equal(original, wire) {
		return protocol.Reject(protocol.StateConflict, id)
	}
	return nil
}

// A owns the task ID even when the one-hop task must be registered by B.
func (c *Scene) reserveTask(ctx context.Context, request pathRequest) error {
	if _, err := c.pathRights(request); err != nil {
		return err
	}
	return c.bindRequest(ctx, "task-request", request.ID, request)
}

func (c *Scene) pathRights(request pathRequest) (protocol.Rights, error) {
	id, mode, limit, depth, target := request.ID, request.Mode, request.Limit, request.Depth, request.Target
	_, overridesLimit := request.Constraints["business.amount"]
	if !protocol.ValidRecordID(id) || id == "." || id == ".." || len(id) > MaxTaskIDBytes || limit <= 0 || depth < 1 || depth > protocol.MaxDepth ||
		!slices.Contains(protocol.RootModes(), mode) || (depth == 1 && mode != protocol.ResourcePreauth) || overridesLimit {
		return protocol.Rights{}, protocol.Reject(protocol.InvalidSchema, id)
	}
	profile, ok := c.actorProfileOf(target)
	if !ok || profile.role != "buyer" {
		return protocol.Rights{}, protocol.Reject(protocol.Unauthorized, target)
	}
	rights := withAmountLimit(protocol.Rights{Resources: []string{Catalog}, Actions: []string{QuoteRead, OrderCreate},
		Audiences: []string{"C"}, Constraints: request.Constraints}, limit)
	if !rights.Valid() || !request.fitsEvidence(rights) {
		return protocol.Rights{}, protocol.Reject(protocol.InvalidSchema, id)
	}
	return rights, nil
}

func pathGrantID(task string, hop int) string {
	return fmt.Sprintf("%s-G%d", task, hop)
}

func (c *Scene) createPath(ctx context.Context, request pathRequest) (string, error) {
	id, mode, depth, target := request.ID, request.Mode, request.Depth, request.Target
	rights, err := c.pathRights(request)
	if err != nil {
		return "", err
	}
	principal, delegate := "A", "A1"
	if depth == 1 {
		principal, delegate = "B", target
	}
	if c.Local.Domain != principal {
		var leaf string
		err := c.Peers.post(ctx, principal, "/scene/tasks", request, &leaf)
		return leaf, err
	}
	if principal == "A" {
		err = c.bindRequest(ctx, "task-request", id, request)
	} else {
		err = c.Peers.post(ctx, "A", "/scene/task-reservations", request, nil)
	}
	if err != nil {
		return "", err
	}
	grantee, err := c.publicIdentity(ctx, delegate)
	if err != nil {
		return "", err
	}
	owner, err := c.publicIdentity(ctx, "C0")
	if err != nil {
		return "", err
	}
	task, err := getLedger[protocol.Task](ctx, c, "task/"+id)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		window := protocol.Window{NotBefore: c.now().Unix() - 5, Expires: c.now().Add(6 * time.Hour).Unix()}
		task = protocol.Task{ID: id, Mode: mode, PrincipalDomain: principal, Delegate: grantee.DID, ResourceDomain: "C",
			ResourceOwner: owner.DID, AuthorityScope: PurchaseScope, Window: window, Rights: rights}
		if err := c.submit(ctx, "I"+principal, "RegisterTask", task); err != nil {
			return "", err
		}
		task, err = getLedger[protocol.Task](ctx, c, "task/"+id)
	}
	if err != nil {
		return "", err
	}
	if mode != task.Mode || principal != task.PrincipalDomain || grantee.DID != task.Delegate ||
		!task.Rights.Within(rights) || !rights.Within(task.Rights) {
		return "", protocol.Reject(protocol.StateConflict, id)
	}
	err = distribute(ctx, "task/"+id, func(domain string) error {
		if c.Local.Domain == domain {
			return c.Local.Wallet.PutTask(ctx, task)
		}
		return c.Peers.post(ctx, domain, "/materials/tasks", task.ID, nil)
	})
	if err != nil {
		return "", err
	}
	domain, err := getLedger[protocol.Domain](ctx, c, "domain/"+principal)
	if err != nil {
		return "", err
	}
	first, err := c.profileForDID(task.RootIssuer(domain))
	if err != nil {
		return "", err
	}
	from := first.name
	var leaf string
	var parent protocol.GrantInput
	for i := range depth {
		to := "B0"
		switch {
		case i == 0:
			to = delegate
		case i == depth-1:
			to = target
		case i%2 == 0:
			to = "A1"
		}
		tokenID := pathGrantID(id, i)
		grant, err := c.createGrant(ctx, task, tokenID, from, to, depth-i-1, task.Rights, parent)
		if err != nil {
			return "", err
		}
		leaf = grant.Claims.ID
		parent, from = grant, to
	}
	return leaf, c.assign(ctx, pathAssignment{Actor: from, Task: task.ID, Leaf: leaf})
}

func (c *Scene) createGrant(ctx context.Context, task protocol.Task, id, from, to string, depth int, rights protocol.Rights, parent protocol.GrantInput) (protocol.GrantInput, error) {
	profile, _ := c.actorProfileOf(from)
	if c.Local.Domain != profile.domain {
		return c.Peers.issueGrant(ctx, profile.domain, grantStep{task.ID, id, from, to, depth, parent.Claims.ID})
	}
	input, err := c.signedGrant(ctx, task, id, from, to, depth, rights, parent)
	if err != nil {
		return input, err
	}
	if err := c.ensure(ctx, "grant/"+id, from, "RegisterGrant", input); err != nil {
		return input, err
	}
	return input, c.deliverGrant(ctx, input)
}

func (c *Scene) signedGrant(ctx context.Context, task protocol.Task, id, from, to string, depth int, rights protocol.Rights, parent protocol.GrantInput) (protocol.GrantInput, error) {
	local := c.Local.Wallet
	draftKey := "issued/" + id
	var prior protocol.GrantInput
	raw, err := local.Material(ctx, draftKey)
	if err == nil {
		if err := protocol.Decode(raw, &prior); err != nil {
			return prior, err
		}
		if _, err := c.matchGrant(prior, task, from, to, depth, rights, parent); err != nil {
			return prior, err
		}
		anchor, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
		if err == nil {
			if protocol.DigestBytes([]byte(prior.Token)) != anchor.Digest {
				prior, err = loadMaterial[protocol.GrantInput](ctx, local, draftKey+"/draft/"+anchor.Digest)
				if err != nil {
					return prior, err
				}
			}
			return c.matchGrant(prior, task, from, to, depth, rights, parent)
		}
		if !missingAnchor(err, "grant/"+id) {
			return prior, err
		}
	} else if !missingAnchor(err, draftKey) {
		return prior, err
	}
	signer, ok := c.actorProfileOf(from)
	if !ok || signer.domain != c.Local.Domain {
		return prior, protocol.Reject(protocol.Unauthorized, from)
	}
	issuer, issuerCredential, err := c.localCredential(ctx, signer)
	if err != nil {
		return prior, err
	}
	subject, err := c.publicIdentity(ctx, to)
	if err != nil {
		return prior, err
	}
	subjectCredential, err := c.credentialFor(ctx, to)
	if err != nil {
		return prior, err
	}
	digest, err := task.Digest()
	if err != nil {
		return prior, err
	}
	claims := protocol.GrantClaims{ID: id, Issuer: issuer.Identity.DID, Subject: subject.DID,
		IssuerCredential:  issuerCredential,
		SubjectCredential: subjectCredential,
		TaskID:            task.ID, TaskDigest: digest, Depth: depth, Rights: rights, Window: task.Window}
	if raw != nil {
		renew, err := c.canRenewGrant(ctx, prior.Claims, claims)
		if err != nil || !renew {
			return prior, err
		}
	}
	if parent.Token != "" {
		if parent.Claims.SubjectCredential != issuerCredential {
			// A committed prefix cannot be rebound to a renewed credential.
			if _, err := c.Ledger.Snapshot(ctx, parent.Claims.ID, c.now().Unix()); err != nil {
				return prior, err
			}
			return prior, protocol.Reject(protocol.StateConflict, parent.Claims.ID)
		}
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
	kept, err := storeDraft(ctx, local, draftKey, raw, prior.Token, input)
	if err != nil {
		return kept, err
	}
	return c.matchGrant(kept, task, from, to, depth, rights, parent)
}

// canRenewGrant allows an uncommitted draft to follow expiry renewal only.
// Key rotation or revocation still invalidates the original signed operation.
func (c *Scene) canRenewGrant(ctx context.Context, prior, next protocol.GrantClaims) (bool, error) {
	changed := false
	for _, pair := range [][2]string{{prior.IssuerCredential, next.IssuerCredential}, {prior.SubjectCredential, next.SubjectCredential}} {
		if pair[0] == pair[1] {
			continue
		}
		old, err := getLedger[protocol.Credential](ctx, c, "credential/"+pair[0])
		if err != nil || old.Status != protocol.Active || old.Expires > c.now().Unix() {
			return false, err
		}
		fresh, err := getLedger[protocol.Credential](ctx, c, "credential/"+pair[1])
		if err != nil || old.SubjectVersion != fresh.SubjectVersion || old.IssuerVersion != fresh.IssuerVersion || old.Subject != fresh.Subject || old.Issuer != fresh.Issuer {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

// matchGrant lets a retry reuse the exact signed operation, including after an acknowledgement is lost.
func (c *Scene) matchGrant(grant protocol.GrantInput, task protocol.Task, from, to string, depth int, rights protocol.Rights, parent protocol.GrantInput) (protocol.GrantInput, error) {
	issuer, _ := c.actorProfileOf(from)
	subject, _ := c.actorProfileOf(to)
	claims := grant.Claims
	if claims.Issuer != c.actorDID(issuer) || claims.Subject != c.actorDID(subject) || claims.TaskID != task.ID ||
		claims.Depth != depth || claims.ParentID != parent.Claims.ID || !claims.Rights.Within(rights) || !rights.Within(claims.Rights) {
		return protocol.GrantInput{}, protocol.Reject(protocol.StateConflict, claims.ID)
	}
	return grant, nil
}

// Delegate binds one issuance to the caller's operation ID within the task.
func (c *Scene) Delegate(ctx context.Context, actor, taskID, target string, limit int64, operationID string) (string, error) {
	if c.Local.Domain != "A" {
		var id string
		err := c.Peers.post(ctx, "A", "/scene/delegate", assignmentRequest{Actor: actor, Task: taskID, Target: target, Limit: limit, Operation: operationID}, &id)
		return id, err
	}
	caller, err := c.delegateWallet(ctx, actor)
	if err != nil {
		return "", err
	}
	profile, ok := c.actorProfileOf(target)
	if !ok || profile.role != "buyer" || limit <= 0 || !protocol.ValidRecordID(operationID) ||
		!protocol.ValidRecordID(taskID) || len(taskID) > MaxTaskIDBytes {
		return "", protocol.Reject(protocol.InvalidSchema, target)
	}
	parent, err := c.actorGrant(ctx, taskID, caller.Identity.DID)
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
	id := operationGrantID(taskID, actor, operationID)
	intent := struct {
		Actor, Target, Task, Parent string
		Limit                       int64
	}{actor, target, taskID, parent.Claims.ID, limit}
	if err := c.bindRequest(ctx, "delegation", id, intent); err != nil {
		return "", err
	}
	assignment, err := c.stageAssignment(ctx, target, taskID, id)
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
	return id, c.assign(ctx, assignment)
}

const walletPathChanged = "WALLET_PATH_CHANGED"

// The source may change after a commit, even before its acknowledgement arrives.
type replacementIntent struct {
	Request assignmentRequest
	Source  protocol.Grant
}

func (c *Scene) replacementSource(ctx context.Context, request assignmentRequest, issuer string) (protocol.Grant, error) {
	key := "replacement/" + request.Task + "/" + request.Operation
	wallet := c.Local.Wallet
	intent, err := loadMaterial[replacementIntent](ctx, wallet, key)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		path, readErr := c.assigned(ctx, request.Old, request.Task)
		if readErr != nil {
			return protocol.Grant{}, readErr
		}
		old, readErr := c.findIssuedHop(ctx, path, issuer)
		if readErr != nil {
			return protocol.Grant{}, readErr
		}
		if old.ParentID == "" {
			return protocol.Grant{}, protocol.Reject(protocol.Unauthorized, old.ID)
		}
		intent, err = keepMaterial(ctx, wallet, key, replacementIntent{Request: request, Source: old})
	}
	if err != nil {
		return protocol.Grant{}, err
	}
	if intent.Request != request {
		return protocol.Grant{}, protocol.Reject(protocol.StateConflict, request.Operation)
	}
	return intent.Source, nil
}

// A rotated issuer fails signature verification before the registry checks
// credential versions. Confirm rotation from the pinned credential, never from an unverified kid.
func (c *Scene) staleReplacement(ctx context.Context, claims protocol.GrantClaims, cause error) bool {
	var rejection *protocol.Error
	if !errors.As(cause, &rejection) {
		return false
	}
	if rejection.Code == protocol.KeyVersionStale {
		return true
	}
	if rejection.Code != protocol.Unauthorized || rejection.Object != claims.Issuer {
		return false
	}
	credential, err := getLedger[protocol.Credential](ctx, c, "credential/"+claims.IssuerCredential)
	if err != nil || credential.Subject != claims.Issuer {
		return false
	}
	issuer, err := getLedger[protocol.Identity](ctx, c, "identity/"+claims.Issuer)
	return err == nil && credential.SubjectVersion < issuer.KeyVersion
}

// Replace returns the committed ID even if the wallet delivery fails or is superseded.
func (c *Scene) Replace(ctx context.Context, actor, taskID, oldActor, target string, limit int64, operationID string) (string, error) {
	request := assignmentRequest{Actor: actor, Task: taskID, Old: oldActor, Target: target, Limit: limit, Operation: operationID}
	if c.Local.Domain != "A" {
		var id string
		err := c.Peers.post(ctx, "A", "/scene/replace", request, &id)
		var pending *protocol.Error
		if errors.As(err, &pending) && (pending.Code == protocol.DeliveryPending ||
			pending.Code == protocol.StateConflict && pending.Reason != "") {
			id = pending.Object
		}
		return id, err
	}
	caller, err := c.delegateWallet(ctx, actor)
	if err != nil {
		return "", err
	}
	profile, ok := c.actorProfileOf(target)
	if !ok || profile.role != "buyer" || limit <= 0 || oldActor == target || !protocol.ValidRecordID(operationID) || !protocol.ValidRecordID(taskID) || len(taskID) > MaxTaskIDBytes {
		return "", protocol.Reject(protocol.InvalidSchema, target)
	}
	old, err := c.replacementSource(ctx, request, caller.Identity.DID)
	if err != nil {
		return "", err
	}
	parent, err := loadMaterial[protocol.GrantInput](ctx, c.Local.Wallet, "grant/"+old.ParentID)
	if err != nil {
		return "", err
	}
	task, err := getLedger[protocol.Task](ctx, c, "task/"+taskID)
	if err != nil {
		return "", err
	}
	rights := withAmountLimit(old.Rights, limit)
	id := operationGrantID(taskID, target, operationID)
	assignment, err := c.stageAssignment(ctx, target, taskID, id)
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
		// Even an MVCC conflict may follow a successful concurrent retry.
		committed, readErr := getLedger[protocol.Grant](ctx, c, "grant/"+id)
		if readErr != nil {
			if protocol.CodeOf(readErr) != protocol.PathInvalid {
				return "", protocol.Reject(protocol.StateUnavailable, operationID)
			}
			if c.staleReplacement(ctx, next.Claims, err) {
				return "", protocol.Reject(protocol.StateConflict, operationID)
			}
			return "", err
		}
		if committed.Digest != protocol.DigestBytes([]byte(next.Token)) {
			return "", err
		}
	}
	// A suspension or an interrupted delivery can mask a terminal task.
	// The signed grant's expiry is final even when a peer reports only suspension.
	if task.Status == protocol.Cancelled {
		return id, &protocol.Error{Code: protocol.StateConflict, Object: id, Reason: protocol.TaskCancelled}
	}
	if next.Claims.Expires <= c.now().Unix() {
		return id, &protocol.Error{Code: protocol.StateConflict, Object: id, Reason: protocol.GrantExpired}
	}
	err = c.deliverGrant(ctx, next)
	if err == nil {
		err = c.assign(ctx, assignment)
		if protocol.CodeOf(err) == protocol.StateConflict {
			return id, &protocol.Error{Code: protocol.StateConflict, Object: id, Reason: walletPathChanged}
		}
	}
	if err != nil {
		code := protocol.DeliveryPending
		var refusal *protocol.Error
		if errors.As(err, &refusal) {
			switch refusal.Code {
			case protocol.TaskCancelled, protocol.KeyVersionStale:
				code = protocol.StateConflict
			case protocol.GrantExpired:
				// A future window can open. A pinned credential past its
				// expiry, or a grant that elapsed during delivery, cannot.
				if next.Claims.Expires <= c.now().Unix() || c.expiredBinding(ctx, refusal.Object) {
					code = protocol.StateConflict
				}
			case protocol.AncestorInactive, protocol.Unauthorized, protocol.DomainInactive:
				// A suspension can end. Revocation of a pinned record is permanent.
				if refusal.Reason == protocol.Revoked {
					code = protocol.StateConflict
				} else if reason := c.endedBinding(ctx, next.Claims); reason != "" {
					return id, &protocol.Error{Code: protocol.StateConflict, Object: id, Reason: reason}
				}
			}
		}
		return id, &protocol.Error{Code: code, Object: id, Reason: protocol.CodeOf(err)}
	}
	return id, nil
}

func (c *Scene) expiredBinding(ctx context.Context, id string) bool {
	credential, err := getLedger[protocol.Credential](ctx, c, "credential/"+id)
	return err == nil && credential.ID == id && credential.Expires <= c.now().Unix()
}

// A suspended path can mask an expired credential. Check only the original
// bindings, never the wallet's current renewal. An inconclusive read cannot
// turn a temporary refusal into a permanent one.
func (c *Scene) endedBinding(ctx context.Context, grant protocol.GrantClaims) string {
	now := c.now().Unix()
	for hop := 0; hop < protocol.MaxDepth; hop++ {
		// Each parent subject is the child issuer, with the same credential.
		for _, id := range []string{grant.SubjectCredential, grant.IssuerCredential} {
			if hop > 0 && id == grant.SubjectCredential {
				continue
			}
			credential, err := getLedger[protocol.Credential](ctx, c, "credential/"+id)
			if err != nil {
				return ""
			}
			if credential.Status == protocol.Revoked {
				return protocol.Unauthorized
			}
			if now >= credential.Expires {
				return protocol.GrantExpired
			}
		}
		if grant.ParentID == "" {
			break
		}
		parent, err := getLedger[protocol.Grant](ctx, c, "grant/"+grant.ParentID)
		if err != nil {
			return ""
		}
		if parent.Status == protocol.Revoked {
			return protocol.AncestorInactive
		}
		grant = parent.GrantClaims
	}
	return ""
}

func (c *Scene) delegateWallet(ctx context.Context, actor string) (walletActor, error) {
	wallet, err := c.wallet(ctx, actor)
	if err != nil {
		return walletActor{}, err
	}
	if wallet.Identity.Domain != "A" || wallet.Identity.Role != "delegate" {
		return walletActor{}, protocol.Reject(protocol.Unauthorized, actor)
	}
	return wallet, nil
}

func (c *Scene) actorGrant(ctx context.Context, taskID, did string) (protocol.GrantInput, error) {
	const pageSize = 16
	for after := ""; ; {
		keys, err := c.Local.Wallet.GrantKeys(ctx, taskID, did, after, pageSize)
		if err != nil {
			return protocol.GrantInput{}, err
		}
		for _, key := range keys {
			record, err := getLedger[protocol.Grant](ctx, c, key)
			if protocol.CodeOf(err) == protocol.PathInvalid {
				continue
			}
			if err != nil {
				return protocol.GrantInput{}, err
			}
			if record.Status != protocol.Active || record.TaskID != taskID || record.Subject != did {
				continue
			}
			return loadMaterial[protocol.GrantInput](ctx, c.Local.Wallet, key)
		}
		if len(keys) < pageSize {
			break
		}
		after = strings.TrimPrefix(keys[len(keys)-1], "grant/")
	}
	return protocol.GrantInput{}, protocol.Reject(protocol.PathInvalid, taskID)
}

func (c *Scene) findIssuedHop(ctx context.Context, path assignedPath, issuerDID string) (protocol.Grant, error) {
	id := path.Leaf
	for index := len(path.Grants) - 1; id != "" && index >= 0; index-- {
		grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
		if err != nil {
			return protocol.Grant{}, err
		}
		if grant.Issuer == issuerDID {
			return grant, nil
		}
		id = grant.ParentID
	}
	return protocol.Grant{}, protocol.Reject(protocol.Unauthorized, path.Leaf)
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

// Delegate uses the issuer and Replace the buyer, keeping their operation IDs disjoint.
func operationGrantID(task, actor, operation string) string {
	return task + "-" + actor + "-" + protocol.DigestBytes([]byte(operation))[:operationDigestLength]
}

func (c *Scene) GrantStatus(ctx context.Context, id, status string) error {
	if c.Local.Domain == "" {
		return c.Peers.post(ctx, "C", "/scene/manage-grant", statusChange{id, status}, nil)
	}
	grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
	if err != nil {
		return err
	}
	issuer, err := c.profileForDID(grant.Issuer)
	if err != nil {
		return err
	}
	method := map[string]string{protocol.Suspended: "SuspendGrant", protocol.Active: "ResumeGrant", protocol.Revoked: "RevokeGrant"}[status]
	if method == "" {
		return protocol.Reject(protocol.InvalidSchema, id)
	}
	if c.Local.Domain != issuer.domain {
		return c.Peers.post(ctx, issuer.domain, "/scene/grant-status", statusChange{id, status}, nil)
	}
	return c.submit(ctx, issuer.name, method, protocol.Mutation{ID: id, ExpectedRevision: grant.Revision})
}

func (c *Scene) profileForDID(did string) (actorProfile, error) {
	for _, profile := range c.profiles() {
		if c.actorDID(profile) == did {
			return profile, nil
		}
	}
	return actorProfile{}, protocol.Reject(protocol.PathInvalid, did)
}

// RevokeDelegation sends an A delegate's revocation to the registry for eligibility checks.
func (c *Scene) RevokeDelegation(ctx context.Context, name, id string) error {
	caller, err := c.delegateWallet(ctx, name)
	if err != nil {
		return err
	}
	grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+id)
	if err != nil {
		return err
	}
	_, err = c.Ledger.Submit(ctx, caller.Identity.Manager, "RevokeGrant", protocol.Mutation{ID: id, ExpectedRevision: grant.Revision})
	return err
}

// GrantTree uses the wallet's task index to find committed grants, including replaced grants.
func (c *Scene) GrantTree(ctx context.Context, task string) ([]protocol.Grant, error) {
	if !protocol.ValidRecordID(task) {
		return nil, protocol.Reject(protocol.InvalidSchema, task)
	}
	var grants []protocol.Grant
	for after := ""; ; {
		var page framework.GrantPage
		var err error
		if c.Local.Domain == "A" {
			page, err = c.Local.GrantPage(ctx, task, after)
		} else {
			query := url.Values{"task": {task}, "after": {after}}
			err = c.Peers.get(ctx, "A", "/scene/grants?"+query.Encode(), &page)
		}
		if err != nil {
			return nil, err
		}
		grants = append(grants, page.Grants...)
		if page.Next == "" {
			return grants, nil
		}
		if page.Next <= after {
			return nil, protocol.Reject(protocol.InvalidSchema, task)
		}
		after = page.Next
	}
}

func (c *Scene) deliverGrant(ctx context.Context, input protocol.GrantInput) error {
	return distribute(ctx, "grant/"+input.Claims.ID, func(domain string) error {
		return c.Peers.DeliverGrant(ctx, domain, input)
	})
}
