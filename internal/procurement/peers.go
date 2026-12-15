package procurement

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"grad/internal/accesshttp"
	"grad/internal/framework"
	"grad/internal/protocol"
)

// DomainHTTP addresses only the preconfigured instance listeners. Each operation
// names a public material or a domain use case, never a wallet storage key.
type DomainHTTP struct {
	Base   map[string]string
	Token  string
	Client *http.Client
}

func (h *DomainHTTP) get(ctx context.Context, domain, path string, out any) error {
	return h.exchange(ctx, domain, http.MethodGet, path, nil, out)
}

func (h *DomainHTTP) post(ctx context.Context, domain, path string, in, out any) error {
	return h.exchange(ctx, domain, http.MethodPost, path, in, out)
}

func (h *DomainHTTP) exchange(ctx context.Context, domain, method, path string, in, out any) error {
	if h == nil || h.Base[domain] == "" {
		return protocol.Reject(protocol.StateUnavailable, domain)
	}
	req, err := newJSONRequest(ctx, method, h.Base[domain]+path, in)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.Token)
	return (HTTPAccess{Client: h.Client}).exchange(req, out)
}

type assignmentRequest struct {
	Actor, Task, Old, Target string
	Limit                    int64
	Operation                string `json:",omitempty"`
}
type statusChange struct{ ID, Status string }
type certRequest struct {
	Domain, ID string
	Window     protocol.Window
	Claims     []string
}
type credentialRequest struct {
	Actor  string
	Window protocol.Window
}
type proofRequest struct {
	Actor     string
	Request   protocol.AccessRequest
	Disclose  []string
	Challenge protocol.Challenge
}

type pathAssignment struct {
	Actor, Task, Leaf string
	ExpectedLeaf      string
}
type pathRequest struct {
	ID, Mode    string
	Limit       int64
	Depth       int
	Target      string
	Constraints map[string]protocol.Constraint `json:"constraints,omitempty"`
}
type grantStep struct {
	Task, ID, From, To string
	Depth              int
	Parent             string
}

// IssueRootGrant asks the issuing domain to register a root grant for an existing task.
// The registry decides whether the issuer has the authority to sign it.
func (c *Scene) IssueRootGrant(ctx context.Context, task, id, issuer, delegate string, remainingDepth int) error {
	profile, ok := c.actorProfileOf(issuer)
	if !ok {
		return protocol.Reject(protocol.Unauthorized, issuer)
	}
	_, err := c.Peers.issueGrant(ctx, profile.domain, grantStep{Task: task, ID: id, From: issuer, To: delegate, Depth: remainingDepth})
	return err
}

func (h *DomainHTTP) issueGrant(ctx context.Context, domain string, step grantStep) (protocol.GrantInput, error) {
	var grant protocol.GrantInput
	err := h.post(ctx, domain, "/scene/grants", step, &grant)
	return grant, err
}

func missingAnchor(err error, key string) bool {
	var missing *protocol.Error
	return errors.As(err, &missing) && missing.Code == protocol.PathInvalid && missing.Object == key
}

// distribute delivers committed material to each wallet. A receiving peer can
// lag the submitting gateway. Only a missing anchor names the full ledger key.
func distribute(ctx context.Context, key string, deliver func(string) error) error {
	for _, domain := range []string{"A", "B", "C"} {
		for delay := 50 * time.Millisecond; ; delay *= 2 {
			err := deliver(domain)
			if err == nil {
				break
			}
			if delay > 400*time.Millisecond || !missingAnchor(err, key) {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	return nil
}

// publish delivers only issuer-certified public material after the ledger commit.
func (c *Scene) publish(ctx context.Context, kind, id, token string) error {
	material := framework.PublicMaterial{Kind: kind, ID: id, Token: token}
	key := kind + "/" + id
	if kind == "presentation" {
		key = "credential/" + id
	}
	return distribute(ctx, key, func(domain string) error {
		if c.Local.Domain == domain {
			return c.Local.ReceiveIdentityMaterial(ctx, material)
		}
		return c.Peers.post(ctx, domain, "/materials/identity", material, nil)
	})
}

func (c *Scene) assigned(ctx context.Context, actor, task string) (assignedPath, error) {
	p, ok := c.actorProfileOf(actor)
	if !ok || !protocol.ValidRecordID(task) {
		return assignedPath{}, protocol.Reject(protocol.InvalidSchema, task)
	}
	if c.Local.Domain == p.domain {
		return loadMaterial[assignedPath](ctx, c.Local.Wallet, "path/"+actor+"/"+task)
	}
	var path assignedPath
	err := c.Peers.get(ctx, p.domain, "/materials/path/"+url.PathEscape(actor)+"/"+url.PathEscape(task), &path)
	return path, err
}

// stageAssignment saves the buyer's expected path before the grant can commit or be delivered.
func (c *Scene) stageAssignment(ctx context.Context, actor, task, leaf string) (pathAssignment, error) {
	wallet := c.Local.Wallet
	key := "assignment/" + leaf
	intent, err := loadMaterial[pathAssignment](ctx, wallet, key)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		intent = pathAssignment{Actor: actor, Task: task, Leaf: leaf}
		_, issued := wallet.Material(ctx, "issued/"+leaf)
		switch protocol.CodeOf(issued) {
		case protocol.PathInvalid:
			path, err := c.assigned(ctx, actor, task)
			if err != nil && protocol.CodeOf(err) != protocol.PathInvalid {
				return intent, err
			}
			intent.ExpectedLeaf = path.Leaf
		case "ALLOW":
			// Older grants have no record of which wallet path they were meant to replace.
		default:
			return intent, issued
		}
		intent, err = keepMaterial(ctx, wallet, key, intent)
	}
	if err == nil && (intent.Actor != actor || intent.Task != task) {
		return intent, protocol.Reject(protocol.StateConflict, leaf)
	}
	return intent, err
}

func (c *Scene) assign(ctx context.Context, in pathAssignment) error {
	profile, ok := c.actorProfileOf(in.Actor)
	if !ok {
		return protocol.Reject(protocol.Unauthorized, in.Actor)
	}
	if c.Local.Domain != profile.domain {
		return c.Peers.post(ctx, profile.domain, "/materials/path", in, nil)
	}
	return c.installPath(ctx, profile.domain, in)
}

// installPath verifies the committed chain and updates only the expected wallet path.
func (c *Scene) installPath(ctx context.Context, domain string, in pathAssignment) error {
	profile, ok := c.actorProfileOf(in.Actor)
	if !ok || profile.domain != domain || !protocol.ValidRecordID(in.Task) || !protocol.ValidRecordID(in.Leaf) {
		return protocol.Reject(protocol.InvalidSchema, in.Actor)
	}
	view, err := c.Ledger.Snapshot(ctx, in.Leaf, c.now().Unix())
	if err != nil {
		return err
	}
	if len(view.Grants) == 0 || view.Task.ID != in.Task || view.Grants[len(view.Grants)-1].Subject != c.actorDID(profile) {
		return protocol.Reject(protocol.PathInvalid, in.Leaf)
	}
	wallet := c.Local.Wallet
	path := assignedPath{Leaf: in.Leaf, Grants: make([]string, 0, len(view.Grants))}
	for _, grant := range view.Grants {
		material, err := loadMaterial[protocol.GrantInput](ctx, wallet, "grant/"+grant.ID)
		if err != nil {
			return err
		}
		if protocol.DigestBytes([]byte(material.Token)) != grant.Digest {
			return protocol.Reject(protocol.PathInvalid, grant.ID)
		}
		path.Grants = append(path.Grants, material.Token)
	}
	replacement, err := protocol.MarshalCanonical(path)
	if err != nil {
		return err
	}
	key := "path/" + in.Actor + "/" + in.Task
	current, err := wallet.Material(ctx, key)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		if in.ExpectedLeaf != "" {
			return protocol.Reject(protocol.StateConflict, in.Task)
		}
		kept, err := wallet.KeepMaterial(ctx, key, replacement)
		if err == nil && !bytes.Equal(kept, replacement) {
			return protocol.Reject(protocol.StateConflict, in.Task)
		}
		return err
	}
	if err != nil || bytes.Equal(current, replacement) {
		return err
	}
	var prior assignedPath
	if err := protocol.Decode(current, &prior); err != nil {
		return err
	}
	if prior.Leaf != in.ExpectedLeaf {
		return protocol.Reject(protocol.StateConflict, in.Task)
	}
	return wallet.ReplaceMaterial(ctx, key, current, replacement)
}

func (c *Scene) issueStep(ctx context.Context, domain string, in grantStep) (protocol.GrantInput, error) {
	p, ok := c.actorProfileOf(in.From)
	if !ok || p.domain != domain {
		return protocol.GrantInput{}, protocol.Reject(protocol.Unauthorized, in.From)
	}
	task, err := getLedger[protocol.Task](ctx, c, "task/"+in.Task)
	var parent protocol.GrantInput
	if err == nil && in.Parent != "" {
		parent, err = loadMaterial[protocol.GrantInput](ctx, c.Local.Wallet, "grant/"+in.Parent)
	}
	if err != nil {
		return parent, err
	}
	return c.createGrant(ctx, task, in.ID, in.From, in.To, in.Depth, task.Rights, parent)
}

// controlJSON decodes a bounded request and returns only the operation's public response.
func controlJSON[I any, O any](run func(context.Context, I) (O, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in I
		if err := accesshttp.ReadJSON(w, r, &in); err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		out, err := run(r.Context(), in)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, out)
	}
}
func controlAction[I any](run func(context.Context, I) error) http.HandlerFunc {
	return controlJSON(func(ctx context.Context, in I) (struct{}, error) { return struct{}{}, run(ctx, in) })
}

func (c *Scene) controlRoutes(mux *http.ServeMux, domain string, protect func(http.HandlerFunc) http.HandlerFunc) {
	route := func(pattern string, h http.HandlerFunc) { mux.HandleFunc(pattern, protect(h)) }
	route("GET /bootstrap/live", func(w http.ResponseWriter, r *http.Request) { accesshttp.WriteJSON(w, http.StatusOK, domain) })
	if c.Local.TrustRoot {
		route("POST /scene/domain-status", controlAction(func(ctx context.Context, in statusChange) error { return c.SetDomainStatus(ctx, in.ID, in.Status) }))
		route("POST /scene/certification", controlAction(func(ctx context.Context, in certRequest) error {
			return c.Certify(ctx, in.Domain, in.ID, in.Window, in.Claims)
		}))
		return
	}
	route("POST /bootstrap/complete", controlAction(c.completeBootstrap))
	route("POST /scene/grant-status", controlAction(func(ctx context.Context, in statusChange) error {
		grant, err := getLedger[protocol.Grant](ctx, c, "grant/"+in.ID)
		if err != nil {
			return err
		}
		p, err := c.profileForDID(grant.Issuer)
		if err != nil {
			return err
		}
		if p.domain != domain {
			return protocol.Reject(protocol.Unauthorized, in.ID)
		}
		return c.GrantStatus(ctx, in.ID, in.Status)
	}))
	route("POST /scene/rotate", controlAction(func(ctx context.Context, name string) error {
		p, ok := c.actorProfileOf(name)
		if !ok || p.domain != domain {
			return protocol.Reject(protocol.Unauthorized, name)
		}
		return c.Rotate(ctx, name)
	}))
	route("GET /scene/credential/{actor}", readResult(func(r *http.Request) (string, error) {
		name := r.PathValue("actor")
		p, ok := c.actorProfileOf(name)
		if !ok || p.domain != domain {
			return "", protocol.Reject(protocol.InvalidSchema, name)
		}
		return c.credentialFor(r.Context(), name)
	}))
	route("POST /scene/renew", controlAction(func(ctx context.Context, _ struct{}) error {
		return c.renewLocalCredentials(ctx)
	}))
	route("POST /scene/credential", controlAction(func(ctx context.Context, in credentialRequest) error {
		p, ok := c.actorProfileOf(in.Actor)
		if !ok || p.domain != domain {
			return protocol.Reject(protocol.Unauthorized, in.Actor)
		}
		return c.IssueIdentity(ctx, in.Actor, in.Window)
	}))
	route("POST /scene/authority", controlAction(func(ctx context.Context, actor *string) error {
		if actor == nil {
			return protocol.Reject(protocol.InvalidSchema, domain)
		}
		return c.SetDomainAuthority(ctx, domain, *actor)
	}))
	route("POST /scene/reissue", controlAction(func(ctx context.Context, name string) error {
		p, ok := c.actorProfileOf(name)
		if !ok || p.domain != domain {
			return protocol.Reject(protocol.Unauthorized, name)
		}
		return c.ReissueIdentity(ctx, name)
	}))
	if c.Local.WalletClient {
		route("POST /scene/presentation", controlJSON(func(ctx context.Context, in proofRequest) (protocol.AccessEvidence, error) {
			if in.Challenge.ID == "" {
				return protocol.AccessEvidence{}, protocol.Reject(protocol.Unauthorized, in.Actor)
			}
			return c.present(ctx, in)
		}))
	}
	route("GET /bootstrap/registrar", readResult(func(r *http.Request) (protocol.Identity, error) { return c.publicIdentity(r.Context(), "I"+domain) }))
	route("POST /bootstrap/identities", controlAction(func(ctx context.Context, window protocol.Window) error {
		return c.bootstrapIdentities(ctx, domain, window)
	}))
	route("POST /materials/identity", controlAction(c.Local.ReceiveIdentityMaterial))
	route("POST /materials/tasks", controlAction(func(ctx context.Context, id string) error {
		task, err := getLedger[protocol.Task](ctx, c, "task/"+id)
		if err != nil {
			return err
		}
		return c.Local.Wallet.PutTask(ctx, task)
	}))
	route("GET /materials/path/{actor}/{task}", func(w http.ResponseWriter, r *http.Request) {
		actor := r.PathValue("actor")
		p, ok := c.actorProfileOf(actor)
		if !ok || p.domain != domain {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, actor))
			return
		}
		path, err := c.assigned(r.Context(), actor, r.PathValue("task"))
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, path)
	})
	route("POST /materials/path", controlAction(func(ctx context.Context, in pathAssignment) error { return c.installPath(ctx, domain, in) }))
	route("POST /scene/grants", controlJSON(func(ctx context.Context, in grantStep) (protocol.GrantInput, error) {
		return c.issueStep(ctx, domain, in)
	}))
	if c.Local.AccessGateway {
		route("GET /scene/observation", readResult(func(r *http.Request) (Observation, error) { return c.Observe(r.Context(), r.URL.Query().Get("before")) }))
		route("GET /scene/task", readResult(func(r *http.Request) (TaskSummary, error) {
			return c.taskSummary(r.Context(), r.URL.Query().Get("taskId"))
		}))
		route("GET /scene/history/{section}", readResult(func(r *http.Request) (AuditPage, error) {
			return c.AuditHistory(r.Context(), r.PathValue("section"), r.URL.Query().Get("before"))
		}))
		route("POST /scene/manage-grant", controlAction(func(ctx context.Context, in statusChange) error { return c.GrantStatus(ctx, in.ID, in.Status) }))
	}
	if domain == "A" || domain == "B" {
		route("POST /scene/tasks", controlJSON(c.createPath))
	}
	if domain == "A" {
		route("POST /scene/task-reservations", controlAction(c.reserveTask))
		route("POST /scene/delegate", controlJSON(func(ctx context.Context, in assignmentRequest) (string, error) {
			return c.Delegate(ctx, in.Actor, in.Task, in.Target, in.Limit, in.Operation)
		}))
		route("POST /scene/replace", controlJSON(func(ctx context.Context, in assignmentRequest) (string, error) {
			return c.Replace(ctx, in.Actor, in.Task, in.Old, in.Target, in.Limit, in.Operation)
		}))
		route("GET /scene/tasks", readResult(func(r *http.Request) (TaskIndexPage, error) {
			return c.TaskIndex(r.Context(), r.URL.Query().Get("before"))
		}))
		route("GET /scene/grants", readResult(func(r *http.Request) (framework.GrantPage, error) {
			query := r.URL.Query()
			return c.Local.GrantPage(r.Context(), query.Get("task"), query.Get("after"))
		}))
		route("POST /bootstrap/association", controlAction(func(ctx context.Context, w protocol.Window) error { return c.Associate(ctx, "A1", "B1", w) }))
	}
	if domain == "B" {
		route("POST /bootstrap/approval", controlAction(func(ctx context.Context, in protocol.LinkApproval) error {
			return c.submit(ctx, "IB", "ApproveIdentityLink", in)
		}))
	}
}

const bootstrapDepth = 3

// Check the deliveries owned by this domain before persisting its readiness acknowledgement.
func (c *Scene) completeBootstrap(ctx context.Context, fixtures []string) error {
	if len(fixtures) != 2 || fixtures[0] == fixtures[1] {
		return protocol.Reject(protocol.InvalidSchema, "bootstrap")
	}
	wallet := c.Local.Wallet
	for _, domain := range []string{"A", "B", "C"} {
		record, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
		if err != nil {
			return err
		}
		if _, err := loadMaterial[string](ctx, wallet, "certification/"+record.Certification); err != nil {
			return err
		}
	}
	for _, id := range fixtures {
		if !protocol.ValidRecordID(id) {
			return protocol.Reject(protocol.InvalidSchema, id)
		}
		if c.Local.TrustRoot {
			// T coordinates delivery and does not retain the purchasers' wallets.
			if _, err := c.Ledger.Snapshot(ctx, pathGrantID(id, bootstrapDepth-1), c.now().Unix()); err != nil {
				return err
			}
			continue
		}
		task, err := wallet.Task(ctx, id)
		if err != nil {
			return err
		}
		if task.ID != id {
			return protocol.Reject(protocol.PathInvalid, id)
		}
		for hop := range bootstrapDepth {
			grant, err := loadMaterial[protocol.GrantInput](ctx, wallet, "grant/"+pathGrantID(id, hop))
			if err != nil {
				return err
			}
			for _, credential := range []string{grant.Claims.IssuerCredential, grant.Claims.SubjectCredential} {
				if _, err := loadMaterial[string](ctx, wallet, "presentation/"+credential); err != nil {
					return err
				}
			}
		}
		if c.Local.Domain == "B" {
			path, err := c.assigned(ctx, "B1", id)
			if err != nil {
				return err
			}
			leaf, err := loadMaterial[protocol.GrantInput](ctx, wallet, "grant/"+path.Leaf)
			if err != nil {
				return err
			}
			if _, err := loadMaterial[protocol.IdentityMaterial](ctx, wallet, "credential/"+leaf.Claims.SubjectCredential); err != nil {
				return err
			}
		}
	}
	return saveMaterial(ctx, wallet, "bootstrap/complete", true)
}

func (c *Scene) Bootstrapped(ctx context.Context) bool {
	ready, err := loadMaterial[bool](ctx, c.Local.Wallet, "bootstrap/complete")
	return err == nil && ready
}

// Ready reports service readiness. Purchase authorization always checks the live chain.
func (c *Scene) Ready(ctx context.Context) bool {
	_, err := c.readiness(ctx)
	return err == nil
}

// readiness names the issuer needing explicit reissue so the operator can recover
// even after the superseded certification expires.
func (c *Scene) readiness(ctx context.Context) (string, error) {
	if !c.Bootstrapped(ctx) {
		return "", protocol.Reject(protocol.StateUnavailable, c.Local.Domain)
	}
	if c.Local.TrustRoot {
		return "", nil
	}
	cert, err := c.activeCertification(ctx)
	if err != nil || cert.ID == "" || cert.reissue != "" {
		return cert.reissue, err
	}
	now := c.now().Unix()
	if !cert.Window.Current(now) {
		return "", protocol.Reject(protocol.GrantExpired, cert.ID)
	}
	if _, err := loadMaterial[string](ctx, c.Local.Wallet, "certification/"+cert.ID); err != nil {
		return "", err
	}
	return "", c.expiringCredentials(ctx, func(name string) error {
		return protocol.Reject(protocol.GrantExpired, name)
	})
}

// RefreshCredentials lets the trust root renew elapsed material without reversing management changes.
func (c *Scene) RefreshCredentials(ctx context.Context) error {
	var refreshErr error
	for _, domain := range []string{"A", "B", "C"} {
		refreshErr = errors.Join(refreshErr, c.finishCertificationDelivery(ctx, domain))
		refreshErr = errors.Join(refreshErr, c.Peers.post(ctx, domain, "/scene/renew", struct{}{}, nil))
	}
	return refreshErr
}

func (c *Scene) finishCertificationDelivery(ctx context.Context, domain string) error {
	record, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return err
	}
	key := "delivered-certification/" + record.Certification
	if _, err := c.Local.Wallet.Material(ctx, key); protocol.CodeOf(err) != protocol.PathInvalid {
		return err
	}
	return c.deliverCertification(ctx, record.Certification)
}

func (c *Scene) deliverCertification(ctx context.Context, id string) error {
	key := "certification/" + id
	anchor, err := getLedger[protocol.Certification](ctx, c, key)
	if err != nil {
		return err
	}
	token, err := loadMaterial[string](ctx, c.Local.Wallet, key)
	if err != nil {
		return err
	}
	if protocol.DigestBytes([]byte(token)) != anchor.Digest {
		token, err = loadMaterial[string](ctx, c.Local.Wallet, key+"/draft/"+anchor.Digest)
		if err != nil {
			return err
		}
	}
	if err := c.publish(ctx, "certification", id, token); err != nil {
		return err
	}
	return saveMaterial(ctx, c.Local.Wallet, "delivered-certification/"+id, true)
}

type issuerCertification struct {
	protocol.Certification
	issuer  actorProfile
	reissue string
}

func (c *Scene) activeCertification(ctx context.Context) (issuerCertification, error) {
	domain, err := getLedger[protocol.Domain](ctx, c, "domain/"+c.Local.Domain)
	if err != nil || domain.Status != protocol.Active {
		return issuerCertification{}, err
	}
	cert, err := getLedger[protocol.Certification](ctx, c, "certification/"+domain.Certification)
	if err != nil || cert.Status != protocol.Active {
		return issuerCertification{}, err
	}
	issuer, _ := c.actorProfileOf("I" + c.Local.Domain)
	wallet, err := c.wallet(ctx, issuer.name)
	if err != nil {
		return issuerCertification{}, err
	}
	active := issuerCertification{Certification: cert, issuer: issuer}
	complete, err := loadMaterial[bool](ctx, c.Local.Wallet, reissueKey(wallet.Identity))
	if err != nil && protocol.CodeOf(err) != protocol.PathInvalid {
		return issuerCertification{}, err
	}
	if _, current := cert.Scope(wallet.Identity.DID, wallet.Identity.KeyVersion); !current || (err == nil && !complete) {
		active.reissue = issuer.name
	}
	return active, nil
}

func (c *Scene) renewLocalCredentials(ctx context.Context) error {
	cert, err := c.activeCertification(ctx)
	if err != nil || cert.ID == "" || cert.reissue != "" {
		return err
	}
	window := c.credentialWindow()
	_, deliveryErr := loadMaterial[string](ctx, c.Local.Wallet, "certification/"+cert.ID)
	if deliveryErr != nil && protocol.CodeOf(deliveryErr) != protocol.PathInvalid {
		return deliveryErr
	}
	if cert.Expires <= c.now().Unix() || deliveryErr != nil {
		if err := c.recertifyIssuer(ctx, cert.issuer, window); err != nil {
			return err
		}
	}
	return c.expiringCredentials(ctx, func(name string) error { return c.IssueIdentity(ctx, name, window) })
}

func (c *Scene) expiringCredentials(ctx context.Context, expire func(string) error) error {
	now := c.now().Unix()
	var renewErr error
	for _, p := range c.profiles() {
		if p.domain != c.Local.Domain || p.role == "issuer" {
			continue
		}
		id, err := c.credentialFor(ctx, p.name)
		if err != nil {
			return err
		}
		anchor, err := getLedger[protocol.Credential](ctx, c, "credential/"+id)
		if protocol.CodeOf(err) == protocol.PathInvalid {
			continue
		}
		if err != nil {
			return err
		}
		if anchor.Status == protocol.Active && anchor.Expires <= now {
			renewErr = errors.Join(renewErr, expire(p.name))
		}
	}
	return renewErr
}

// BootstrapNodes completes all participants only after both fixture paths exist.
func (c *Scene) BootstrapNodes(ctx context.Context) error {
	for _, domain := range []string{"A", "B", "C"} {
		var peer string
		if err := c.Peers.get(ctx, domain, "/bootstrap/live", &peer); err != nil {
			return err
		}
		if peer != domain {
			return protocol.Reject(protocol.Unauthorized, domain)
		}
	}
	if err := c.bootstrapTrust(ctx); err != nil {
		return err
	}
	fixtures := make([]string, 0, 2)
	for _, fixture := range []struct{ id, mode string }{{ResourceTask, protocol.ResourcePreauth}, {AuthorityTask, protocol.DomainAuthority}} {
		id, err := c.bootstrapTask(ctx, fixture.id, fixture.mode)
		if err != nil {
			return err
		}
		fixtures = append(fixtures, id)
	}
	for _, domain := range []string{"A", "B", "C"} {
		if err := c.Peers.post(ctx, domain, "/bootstrap/complete", fixtures, nil); err != nil {
			return err
		}
	}
	return c.completeBootstrap(ctx, fixtures)
}

// Fresh credentials cannot repair a signed grant, even an uncommitted draft.
// Keep each failed fixture and derive its successor from the immutable task expiry.
func (c *Scene) bootstrapTask(ctx context.Context, base, mode string) (string, error) {
	id := base
	var previousExpiry int64
	for {
		task, readErr := getLedger[protocol.Task](ctx, c, "task/"+id)
		if readErr != nil && !missingAnchor(readErr, "task/"+id) {
			return "", readErr
		}
		if readErr != nil || task.Expires > c.now().Unix() {
			var err error
			if readErr == nil {
				err = c.checkBootstrapPrefix(ctx, id)
			}
			if err == nil {
				_, err = c.CreatePath(ctx, id, mode, 100000, bootstrapDepth, "B1")
			}
			if readErr != nil || !c.expiredBinding(ctx, err) {
				return id, err
			}
		}
		if task.Expires <= previousExpiry {
			return "", protocol.Reject(protocol.StateConflict, id)
		}
		previousExpiry = task.Expires
		id = fmt.Sprintf("%s-renew-%d", base, task.Expires)
	}
}

// Validate the longest committed prefix before signing a child. After renewal
// the child's new issuer credential would mask an expired parent as PATH_INVALID.
func (c *Scene) checkBootstrapPrefix(ctx context.Context, task string) error {
	for hop := bootstrapDepth - 1; hop >= 0; hop-- {
		id := pathGrantID(task, hop)
		_, err := c.Ledger.Snapshot(ctx, id, c.now().Unix())
		if !missingAnchor(err, "grant/"+id) {
			return err
		}
	}
	return nil
}

// GRANT_EXPIRED also covers windows that have not opened yet. All fixture
// grants share the task window, but their pinned credentials expire separately.
func (c *Scene) expiredBinding(ctx context.Context, cause error) bool {
	var expired *protocol.Error
	if !errors.As(cause, &expired) || expired.Code != protocol.GrantExpired {
		return false
	}
	credential, err := getLedger[protocol.Credential](ctx, c, "credential/"+expired.Object)
	return err == nil && credential.ID == expired.Object && credential.Expires <= c.now().Unix()
}

// Events distinguishes an empty gateway log from a failed read.
func (h *DomainHTTP) Events(ctx context.Context) ([]framework.EventNotice, error) {
	var events []framework.EventNotice
	err := h.get(ctx, "C", "/events", &events)
	return events, err
}

func (c *Scene) Risk(ctx context.Context, task string) (string, error) {
	if c.GatewayStore != nil {
		return c.GatewayStore.Risk(ctx, task)
	}
	var response riskUpdate
	err := c.Peers.get(ctx, "C", "/risk/"+url.PathEscape(task), &response)
	return response.Risk, err
}

func (c *Scene) AuditDecisions(ctx context.Context) ([]framework.Decision, error) {
	if c.GatewayStore != nil {
		return c.GatewayStore.Decisions(ctx, "")
	}
	var rows []framework.Decision
	err := c.Peers.get(ctx, "C", "/decisions", &rows)
	return rows, err
}

// AuditOrders reads the gateway's committed order projection over its controlled route.
func (c *Scene) AuditOrders(ctx context.Context) ([]Order, error) {
	var orders []Order
	err := c.Peers.get(ctx, "C", "/orders", &orders)
	return orders, err
}
