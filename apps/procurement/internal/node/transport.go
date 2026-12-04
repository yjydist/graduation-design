package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"grad/framework/gateway"
	"grad/framework/identity"
	"grad/framework/ledger"
	"grad/framework/transport/gatewayhttp"
	"grad/framework/transport/httpx"
	"grad/framework/transport/mtls"
	"grad/framework/transport/registryhttp"
	"grad/procurement/api"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/seed"
	"grad/protocol"
	"grad/protocol/registry"
)

type taskContextRequest struct {
	TaskID             string `json:"taskId"`
	RequireUnfulfilled bool   `json:"requireUnfulfilled,omitempty"`
}

type orderProgress struct {
	Unknown bool `json:"unknown"`
}

type taskOutcomeRequest struct {
	TaskID  string `json:"taskId"`
	Actor   string `json:"actor,omitempty"`
	Expired bool   `json:"expired"`
}

type taskOutcome struct {
	Ordered    bool   `json:"ordered"`
	DenialCode string `json:"denialCode,omitempty"`
	DecisionID string `json:"decisionId,omitempty"`
	OrderID    string `json:"orderId,omitempty"`
}

type buyerDecision struct {
	domain.DecisionDetails
	TrustUnavailable bool `json:"trustUnavailable,omitempty"`
}

type dispatchDelivery struct {
	Dispatch        domain.Dispatch             `json:"dispatch"`
	Evidence        protocol.DelegationEvidence `json:"evidence"`
	ReplacesGrantID string                      `json:"replacesGrantId,omitempty"`
}

func (rt *runtime) internalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /internal/build-identity", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
		peerResponse(w, r, backendIdentity{DomainID: rt.cfg.DomainID, DeploymentID: rt.cfg.DeploymentID, SHA256: rt.binarySHA256}, nil)
	}))
	switch rt.cfg.DomainID {
	case "C":
		gatewayhttp.Mount(mux, rt.gateway, gatewayhttp.Options{ActionErrorStatus: api.SupplierActionStatus})
		mux.HandleFunc("POST /internal/root-grants", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			var run domain.Run
			if !httpx.DecodeRequest(w, r, &run) {
				return
			}
			if run.Task.Mode != registry.ModeResourcePreauth {
				httpx.WriteDomainError(w, r, registry.NewError(protocol.ErrCodeAuthorizationModeMismatch, "resource preauthorization required"))
				return
			}
			evidence, err := rt.signedGrant(r.Context(), run, "C", "U", "G0", protocol.DelegationEvidence{})
			peerResponse(w, r, evidence, err)
		}))
		mux.HandleFunc("POST /internal/task-context", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			var request taskContextRequest
			if !httpx.DecodeRequest(w, r, &request) {
				return
			}
			view, err := rt.state.full(r.Context(), protocol.GrantClaims{}, time.Now())
			if err != nil {
				peerResponse(w, r, nil, err)
				return
			}
			task := view.Tasks[request.TaskID]
			if task.Status != registry.Active || task.Creator != seed.SubjectU || task.Domain != "A" || !task.Interval.Current(view.Now, 0) {
				peerResponse(w, r, nil, registry.NewError(protocol.ErrCodeTaskScopeMismatch, "context requires an active task from the authorized domain"))
				return
			}
			ordered, err := rt.actions.BindInteractiveTask(r.Context(), task.ID)
			if err != nil {
				peerResponse(w, r, nil, err)
				return
			}
			if request.RequireUnfulfilled && ordered {
				peerResponse(w, r, nil, registry.NewError(protocol.ErrCodeStateChanged, "task already has an order"))
				return
			}
			current, err := rt.gatewayStore.Context(r.Context(), task.ID, false)
			if errors.Is(err, gateway.ErrNotFound) {
				var created *gateway.TrustedContext
				created, err = rt.gateway.UpdateContext(r.Context(), task.ID, gateway.ContextUpdateRequest{
					SourceID: "authorized-task", ObservedAt: view.Now.Unix(), RiskLevel: "NORMAL", AccessDeadline: task.EXP,
				})
				peerResponse(w, r, created, err)
				return
			}
			peerResponse(w, r, current, err)
		}))
		mux.HandleFunc("POST /internal/task-outcome", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			var request taskOutcomeRequest
			if !httpx.DecodeRequest(w, r, &request) {
				return
			}
			outcome, err := rt.taskOutcome(r.Context(), request)
			peerResponse(w, r, outcome, err)
		}))
		mux.HandleFunc("GET /internal/task-evidence/{task}", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			offset := 0
			if raw := r.URL.Query().Get("offset"); raw != "" {
				parsed, err := strconv.Atoi(raw)
				if err != nil || parsed < 0 {
					httpx.WriteDomainError(w, r, registry.Reject(registry.ErrCodeInvalidSchema))
					return
				}
				offset = parsed
			}
			page, err := rt.evidencePage(r.Context(), r.PathValue("task"), offset)
			peerResponse(w, r, page, err)
		}))
		mux.HandleFunc("GET /internal/buyer-decisions/{id}", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			decision, err := rt.gatewayStore.Decision(r.Context(), r.PathValue("id"))
			if err != nil {
				peerResponse(w, r, nil, err)
				return
			}
			if decision.PrincipalDomain != "A" {
				peerResponse(w, r, nil, gateway.ErrNotFound)
				return
			}
			trust, err := rt.decisionTrust(r.Context(), decision)
			// A checks task ownership before returning either the trust facts or
			// an error from reconstructing them.
			peerResponse(w, r, buyerDecision{
				DecisionDetails: domain.DecisionDetails{DecisionRecord: decision, Trust: trust}, TrustUnavailable: err != nil,
			}, nil)
		}))
	case "B":
		gatewayhttp.MountReceipts(mux, rt.wallet, func(id mtls.Identity) bool { return rt.boundPeer(id, "C") })
		mux.HandleFunc("POST /internal/dispatches", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			var input dispatchDelivery
			if !httpx.DecodeRequest(w, r, &input) {
				return
			}
			d := input.Dispatch
			if d.Phase != "EXECUTE" || rt.actorRoles[d.Actor] == "" || d.Actor != input.Evidence.Holder ||
				d.TaskID != input.Evidence.TaskID || d.RunID == "" ||
				(input.ReplacesGrantID == "" && d.Actor != seedSubject(rt, "B1")) ||
				(input.ReplacesGrantID != "" && d.Actor != seedSubject(rt, "B2")) {
				peerResponse(w, r, nil, registry.NewError(protocol.ErrCodeTaskScopeMismatch, "dispatch does not match the validated task"))
				return
			}
			digest, err := rt.delegation.Receive(r.Context(), d.Actor, input.Evidence)
			if err == nil {
				var installed protocol.DelegationEvidence
				installed, err = rt.delegation.Delivery(r.Context(), d.Actor, d.GrantID, true)
				if err == nil && !slices.Equal(installed.Grants, input.Evidence.Grants) {
					err = registry.Reject(protocol.ErrCodeTaskScopeMismatch)
				}
			}
			if err == nil {
				err = rt.wallet.AddGrant(input.Evidence)
			}
			if err == nil {
				if input.ReplacesGrantID == "" {
					err = rt.workflow.Enqueue(r.Context(), d)
				} else {
					err = rt.acceptReplacement(r.Context(), input)
				}
			}
			peerResponse(w, r, map[string]string{"receipt": digest}, err)
		}))
		mux.HandleFunc("GET /internal/dispatches/{id}/tool-traces", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			traces, err := rt.executionToolTraces(r.Context(), r.PathValue("id"))
			peerResponse(w, r, traces, err)
		}))
		mux.HandleFunc("POST /internal/order-progress/{id}", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			progress, err := rt.orderProgress(r.Context(), r.PathValue("id"))
			peerResponse(w, r, progress, err)
		}))
		mux.HandleFunc("GET /internal/dispatches/{id}", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			accepted, err := rt.workflow.HasDispatch(r.Context(), r.PathValue("id"))
			peerResponse(w, r, map[string]bool{"accepted": accepted}, err)
		}))
		mux.HandleFunc("GET /internal/dispatches/{id}/progress", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			items, err := rt.dispatchRetryStates(r.Context(), r.PathValue("id"))
			peerResponse(w, r, items, err)
		}))
		mux.HandleFunc("POST /internal/dispatches/{id}/retry", rt.from("A", func(w http.ResponseWriter, r *http.Request) {
			var request dispatchRetryRequest
			if !httpx.DecodeRequest(w, r, &request) {
				return
			}
			if request.Target.RunID != r.PathValue("id") || request.Target.Phase != "EXECUTE" || request.Target.Round < 1 ||
				request.GrantRevision == 0 || !strings.HasPrefix(request.Key, "proposal/") || len(request.Key) > 64 {
				peerResponse(w, r, nil, registry.Reject(protocol.ErrCodeInvalidSchema))
				return
			}
			receipt, err := rt.applyDispatchRetry(r.Context(), request)
			peerResponse(w, r, receipt, err)
		}))
	}
	handler := httpx.JSONRoutes(mux)
	internal := http.NewServeMux()
	internal.Handle("/registry/", registryhttp.Handler(rt.writes, func(id mtls.Identity) (registry.Management, bool) {
		caller, approved := rt.registryClients[id.Fingerprint]
		return caller, approved && id.Role == seed.RegistryClientRole && id.MSPID == caller.MSPID
	}))
	internal.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		id, ok := mtls.Caller(r)
		if !ok || !(rt.boundAuditRoute(r, id) || slices.ContainsFunc([]string{"A", "B", "C"}, func(domain string) bool {
			return rt.boundPeer(id, domain)
		})) {
			httpx.WriteDomainError(w, r, registry.NewError(protocol.ErrCodeAuditForbidden, "domain transport certificate is not approved"))
			return
		}
		handler.ServeHTTP(w, r)
	})
	return internal
}

// runToolTraces joins the buyer domain's trace store with the execution
// domain's redacted trace projection after the workbench verifies run access.
func (rt *runtime) runToolTraces(ctx context.Context, runID string) ([]domain.ToolTrace, error) {
	local, err := rt.traces.ToolTraces(ctx, runID)
	if err != nil || rt.cfg.DomainID != "A" {
		return local, err
	}
	peerCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	remote, err := peerJSON[[]domain.ToolTrace](peerCtx, rt, "B", "GET", "/internal/dispatches/"+url.PathEscape(runID)+"/tool-traces", nil)
	if err != nil {
		// Local traces remain available while the execution domain is offline.
		return local, nil
	}
	return append(local, remote...), nil
}

func (rt *runtime) executionToolTraces(ctx context.Context, runID string) ([]domain.ToolTrace, error) {
	dispatches, err := rt.workflow.ExecutionDispatches(ctx, runID)
	if err != nil || len(dispatches) == 0 {
		return nil, err
	}
	traces, err := rt.traces.ToolTraces(ctx, runID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(traces, func(trace domain.ToolTrace) bool {
		return trace.Kind != string(auth.TokenActor) || !slices.ContainsFunc(dispatches, func(dispatch domain.Dispatch) bool {
			return dispatch.Actor == trace.SubjectDID && dispatch.TaskID == trace.TaskID
		})
	}), nil
}

// orderProgress checks every execution binding, including a replaced grant's
// original intent. No wallet material is returned to the coordinator.
func (rt *runtime) orderProgress(ctx context.Context, runID string) (orderProgress, error) {
	dispatches, err := rt.workflow.ExecutionDispatches(ctx, runID)
	if err != nil {
		return orderProgress{}, err
	}
	var progress orderProgress
	for _, dispatch := range dispatches {
		if time.Now().Unix() < dispatch.Task.ExpiresAt && !dispatch.ReconcileOnly {
			return orderProgress{}, registry.NewError(protocol.ErrCodeStateChanged, "sender deadline has not elapsed")
		}
		unsettled, err := rt.recoverOrder(ctx, dispatch)
		if err != nil {
			return orderProgress{}, err
		}
		progress.Unknown = progress.Unknown || unsettled
	}
	return progress, nil
}

// taskOutcome queries only the durable facts needed by A's coordinator.
// Evidence and historical proof reconstruction are independent of settlement.
func (rt *runtime) taskOutcome(ctx context.Context, request taskOutcomeRequest) (taskOutcome, error) {
	if request.TaskID == "" {
		return taskOutcome{}, registry.Reject(protocol.ErrCodeInvalidStructure)
	}
	state, err := rt.actions.InteractiveOrderState(ctx, request.TaskID)
	if err != nil || !state.Admitted {
		return taskOutcome{}, err
	}
	if state.Ordered {
		orders, err := rt.actions.OrderPage(ctx, request.TaskID, 0, new(1))
		if err != nil {
			return taskOutcome{}, err
		}
		if len(orders) == 1 {
			return taskOutcome{Ordered: true, OrderID: orders[0].Order.OrderID, DecisionID: orders[0].DecisionID}, nil
		}
		return taskOutcome{}, registry.Reject(protocol.ErrCodeStateUnavailable)
	}
	denial, err := rt.gatewayStore.TaskDenial(ctx, request.TaskID, request.Actor, domain.OrderCreate, filterDenialCode(request.Expired))
	if err == nil && denial.DecisionID == "" && request.Expired {
		denial, err = rt.gatewayStore.TaskDenial(ctx, request.TaskID, request.Actor, domain.QuoteRead, "")
	}
	return taskOutcome{DenialCode: denial.Code, DecisionID: denial.DecisionID}, err
}

func filterDenialCode(expired bool) string {
	if expired {
		return ""
	}
	return domain.CodeAmountLimit
}

func (rt *runtime) boundPeer(id mtls.Identity, domain string) bool {
	role, did := seed.TransportRole(domain)
	return id.MSPID == domain+"Msp" && id.Role == role && id.DID == did && id.Fingerprint == rt.cfg.Peers[domain].Fingerprint
}

func (rt *runtime) auditorIdentity() gateway.CallerIdentity {
	return gateway.CallerIdentity{DID: rt.fixtures.Domains["C"].Domain.DID, Role: string(auth.RoleAuditor)}
}

// boundAuditRoute limits the separately enrolled auditor to reconciliation.
func (rt *runtime) boundAuditRoute(r *http.Request, id mtls.Identity) bool {
	if rt.cfg.DomainID != "C" || r.Method != http.MethodPost || r.URL.Path != "/audit/reconciliations" ||
		rt.cfg.AuditorFingerprint == "" || id.Fingerprint != rt.cfg.AuditorFingerprint {
		return false
	}
	auditor := rt.auditorIdentity()
	return id.MSPID == "CMsp" && id.DID == auditor.DID && id.Role == auditor.Role
}

func (rt *runtime) from(domain string, fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		identity, ok := mtls.Caller(r)
		if !ok || !rt.boundPeer(identity, domain) {
			httpx.WriteDomainError(w, r, registry.NewError(protocol.ErrCodeAuditForbidden, "domain caller is not authorized"))
			return
		}
		fn(w, r)
	}
}

func peerJSON[T any](ctx context.Context, rt *runtime, domain, method, path string, input any) (T, error) {
	var item T
	var raw []byte
	var err error
	if input != nil {
		raw, err = protocol.MarshalJCS(input)
		if err != nil {
			return item, err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, rt.cfg.Peers[domain].URL+path, bytes.NewReader(raw))
	if err != nil {
		return item, err
	}
	request.Header.Set("Accept", "application/json")
	if len(raw) > 0 {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := rt.clients[domain].Do(request)
	if err != nil {
		return item, registry.WrapError(protocol.ErrCodeStateUnavailable, "peer temporarily unavailable", err)
	}
	defer response.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(response.Body, protocol.MaxJSONBytes+1))
	if err != nil || len(raw) > protocol.MaxJSONBytes {
		return item, registry.NewError(protocol.ErrCodeStateUnavailable, "invalid peer response")
	}
	if response.StatusCode >= 400 {
		var failure httpx.ErrorEnvelope
		if json.Unmarshal(raw, &failure) != nil || failure.Code == "" {
			failure.Code = protocol.ErrCodeStateUnavailable
		}
		return item, registry.NewError(failure.Code, "peer rejected operation")
	}
	return item, json.Unmarshal(raw, &item)
}

func peerResponse(w http.ResponseWriter, r *http.Request, value any, err error) {
	if errors.Is(err, gateway.ErrNotFound) {
		err = registry.NewError("NOT_FOUND", "object not found")
	}
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, value)
}

func (rt *runtime) Authority(ctx context.Context) (api.AuthorityView, error) {
	snapshot, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
	if err != nil {
		return api.AuthorityView{}, err
	}
	d := snapshot.Domains[rt.cfg.DomainID]
	view := api.AuthorityView{DomainID: d.ID, ExpectedRevision: d.Revision, EligibleServiceIDs: []string{}}
	if authority := d.Authorities["delegation"]; eligiblePurchasingAuthority(d.ID, snapshot.Identities[authority]) {
		view.PurchasingAuthority = &authority
	}
	for _, id := range snapshot.Identities {
		if eligiblePurchasingAuthority(d.ID, id) {
			view.EligibleServiceIDs = append(view.EligibleServiceIDs, id.ID)
		}
	}
	slices.Sort(view.EligibleServiceIDs)
	return view, nil
}

func eligiblePurchasingAuthority(domainID string, id registry.Identity) bool {
	return id.ID != "" && id.Domain == domainID && id.Kind == registry.EntityService && id.Status == registry.Active
}

func (rt *runtime) SetAuthority(ctx context.Context, p auth.Principal, key string, revision uint64, did string) (*identity.OperationView, error) {
	if p.DomainID != rt.cfg.DomainID || p.Role != auth.RoleAdmin || (did != "" && !strings.HasPrefix(did, "did:web:")) {
		return nil, registry.NewError(protocol.ErrCodePolicyDenied, "local administrator required")
	}
	if did != "" {
		snapshot, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
		if err != nil {
			return nil, err
		}
		if !eligiblePurchasingAuthority(rt.cfg.DomainID, snapshot.Identities[did]) {
			return nil, registry.Reject(protocol.ErrCodeRootAuthorityInvalid)
		}
	}
	return rt.writes.Submit(ctx, p.Management, "SetDomainAuthority", key, registry.DomainAuthorityUpdate{
		Bound: registry.Bound{DeploymentID: rt.cfg.DeploymentID}, DomainID: rt.cfg.DomainID, Scope: "delegation", Subject: did, ExpectedRevision: revision,
	})
}

func (rt *runtime) Operation(ctx context.Context, p auth.Principal, id string) (*identity.OperationView, error) {
	return rt.writes.Operation(ctx, p.Management, id)
}

// AuditReconciliation binds the authenticated C session to the gateway's
// configured human auditor. The request carries only the registered case ID.
func (rt *runtime) AuditReconciliation(ctx context.Context, p auth.Principal, caseID string) (*protocol.AuditReconciliationResponse, error) {
	if rt.cfg.DomainID != "C" || p.DomainID != "C" || p.Role != auth.RoleAuditor || rt.gateway == nil {
		return nil, registry.Reject(registry.ErrCodeAuditForbidden)
	}
	return rt.gateway.AuditReconciliation(ctx, gatewayAuditCaller(p), protocol.AuditReconciliationRequest{CaseID: caseID})
}

func (rt *runtime) Decision(ctx context.Context, p auth.Principal, id string) (domain.DecisionDetails, error) {
	if rt.gateway != nil && p.DomainID == "C" && p.Role == auth.RoleAuditor {
		record, err := rt.gateway.GetDecision(ctx, id, gateway.CallerIdentity{DID: p.SubjectID, Role: string(p.Role)})
		if err != nil {
			return domain.DecisionDetails{}, err
		}
		trust, err := rt.decisionTrust(ctx, record)
		return domain.DecisionDetails{DecisionRecord: record, Trust: trust}, err
	}
	if rt.cfg.DomainID == "A" && p.DomainID == "A" && p.Role == auth.RoleBuyer {
		view, err := peerJSON[buyerDecision](ctx, rt, "C", "GET", "/internal/buyer-decisions/"+url.PathEscape(id), nil)
		if err != nil {
			return domain.DecisionDetails{}, err
		}
		owned, err := rt.workflow.OwnsTask(ctx, p.SubjectID, view.TaskID)
		if err != nil {
			return domain.DecisionDetails{}, err
		}
		if owned {
			if view.TrustUnavailable {
				return domain.DecisionDetails{}, registry.NewError(protocol.ErrCodeStateUnavailable, "historical decision trust is unavailable")
			}
			return view.DecisionDetails, nil
		}
	}
	return domain.DecisionDetails{}, registry.NewError("NOT_FOUND", "decision not found")
}

// decisionTrust projects only public facts from the exact Fabric checkpoint
// used for the decision. The current registry cannot replace that history.
func (rt *runtime) decisionTrust(ctx context.Context, record gateway.DecisionRecord) (domain.DecisionTrust, error) {
	root := rt.state.deploy.Bootstrap.Root
	trust := domain.DecisionTrust{RootDID: root.DID, RootKeyVersion: root.KeyVersion, EffectiveDeadline: record.EffectiveDeadline}
	snapshot, err := rt.decisionSnapshot(ctx, record)
	if err != nil || snapshot == nil {
		return trust, err
	}
	identity := snapshot.Identities[record.Actor]
	domainRecord := snapshot.Domains[identity.Domain]
	cert := snapshot.Certifications[domainRecord.Certification]
	credential := historicalLeafCredential(snapshot, record)
	trust = domain.DecisionTrust{
		DomainID: domainRecord.ID, RootDID: snapshot.Root.DID, RootKeyVersion: snapshot.Root.KeyVersion,
		DomainRevision: domainRecord.Revision, CertificationID: cert.ID, CertificationDigest: cert.Digest,
		IdentityIssuer: credential.Issuer, EffectiveDeadline: record.EffectiveDeadline,
	}
	return trust, nil
}

func (rt *runtime) decisionSnapshot(ctx context.Context, record gateway.DecisionRecord) (*protocol.SnapshotView, error) {
	if record.Fabric == nil || len(record.GrantPath) == 0 {
		return nil, nil
	}
	leaf := record.GrantPath[len(record.GrantPath)-1]
	historical, err := rt.state.provider.AssembleHistoricalSnapshot(ctx, leaf, record.Fabric.BlockNumber, record.DecisionAt)
	if err != nil {
		return nil, err
	}
	if historical.Fabric == nil || historical.Fabric.BlockHash != record.Fabric.BlockHash {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "historical decision checkpoint mismatch", ledger.ErrHistoryUnavailable)
	}
	return historical.Snapshot, nil
}

// historicalLeafCredential reads the public anchor identified by the verified
// grant path. The gateway retains that path even for decisions with no proof archive.
func historicalLeafCredential(snapshot *protocol.SnapshotView, record gateway.DecisionRecord) registry.Credential {
	if snapshot == nil || len(record.GrantPath) == 0 {
		return registry.Credential{}
	}
	leaf := snapshot.Grants[record.GrantPath[len(record.GrantPath)-1]]
	credential := snapshot.Credentials[leaf.GranteeCredential]
	if credential.ID == "" || credential.Subject != record.Actor || leaf.Grantee != record.Actor {
		return registry.Credential{}
	}
	return credential
}

func decisionCredential(snapshot *protocol.SnapshotView, record gateway.DecisionRecord, proof gateway.DecisionEvidence) registry.Credential {
	credential := historicalLeafCredential(snapshot, record)
	issuerJWT, _, ok := strings.Cut(proof.Package.LeafPresentation, "~")
	if !ok || credential.Digest != registry.Digest([]byte(issuerJWT)) {
		return registry.Credential{}
	}
	return credential
}

const evidencePageSize = 16

type taskEvidencePage struct {
	domain.Evidence
	More bool `json:"more"`
}

// Evidence collects bounded history pages for the existing workbench view.
// Settlement never calls this projection or reads its historical proofs.
func (rt *runtime) Evidence(ctx context.Context, task string) (domain.Evidence, error) {
	var evidence domain.Evidence
	identities := make(map[string]int)
	grants := make(map[string]int)
	for offset := 0; ; offset += evidencePageSize {
		var page taskEvidencePage
		var err error
		if rt.gateway == nil {
			path := "/internal/task-evidence/" + url.PathEscape(task) + "?offset=" + strconv.Itoa(offset)
			page, err = peerJSON[taskEvidencePage](ctx, rt, "C", "GET", path, nil)
		} else {
			page, err = rt.evidencePage(ctx, task, offset)
		}
		if err != nil {
			return domain.Evidence{}, err
		}
		if offset == 0 {
			evidence = page.Evidence
			for i, identity := range evidence.Identity {
				identities[identity.SubjectID] = i
			}
			for i, grant := range evidence.Delegations {
				grants[grant.GrantID] = i
			}
		} else {
			evidence.Decisions = append(evidence.Decisions, page.Decisions...)
			evidence.Disclosures = append(evidence.Disclosures, page.Disclosures...)
			evidence.Purchase.Quotes = append(evidence.Purchase.Quotes, page.Purchase.Quotes...)
			evidence.Purchase.Orders = append(evidence.Purchase.Orders, page.Purchase.Orders...)
			for _, identity := range page.Identity {
				i, exists := identities[identity.SubjectID]
				if !exists {
					identities[identity.SubjectID] = len(evidence.Identity)
					evidence.Identity = append(evidence.Identity, identity)
				} else if identity.DecisionID != "" {
					evidence.Identity[i].DecisionID = identity.DecisionID
				}
			}
			for _, grant := range page.Delegations {
				i, exists := grants[grant.GrantID]
				if !exists {
					grants[grant.GrantID] = len(evidence.Delegations)
					evidence.Delegations = append(evidence.Delegations, grant)
					continue
				}
				combined := &evidence.Delegations[i]
				if grant.DecisionID != "" {
					combined.DecisionID = grant.DecisionID
				}
				if combined.MaxAmountMinor == nil {
					combined.MaxAmountMinor = grant.MaxAmountMinor
				}
			}
		}
		if !page.More {
			break
		}
	}
	sortEvidenceIdentities(&evidence)
	if rt.gateway == nil && slices.ContainsFunc(evidence.Delegations, func(grant domain.DelegationEvidence) bool {
		return grant.MaxAmountMinor == nil
	}) {
		snapshot, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
		if err != nil {
			return domain.Evidence{}, err
		}
		if err := fillDelegationLimits(ctx, task, snapshot, evidence.Delegations, rt.delegation.Delivery); err != nil {
			return domain.Evidence{}, err
		}
	}
	return evidence, nil
}

func (rt *runtime) evidencePage(ctx context.Context, task string, offset int) (taskEvidencePage, error) {
	snap, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
	if err != nil {
		return taskEvidencePage{}, err
	}
	if snap.Tasks[task].Creator != seed.SubjectU {
		return taskEvidencePage{}, registry.NewError("NOT_FOUND", "task evidence not found")
	}
	limit := evidencePageSize + 1
	decisions, err := rt.gatewayStore.DecisionPage(ctx, "", task, offset, &limit)
	if err != nil {
		return taskEvidencePage{}, err
	}
	quotes, err := rt.actions.QuotePage(ctx, task, offset, &limit)
	if err != nil {
		return taskEvidencePage{}, err
	}
	orders, err := rt.actions.OrderPage(ctx, task, offset, &limit)
	if err != nil {
		return taskEvidencePage{}, err
	}
	more := len(decisions) > evidencePageSize || len(quotes) > evidencePageSize || len(orders) > evidencePageSize
	decisions = decisions[:min(len(decisions), evidencePageSize)]
	quotes = quotes[:min(len(quotes), evidencePageSize)]
	orders = orders[:min(len(orders), evidencePageSize)]
	evidence := domain.Evidence{
		Identity: []domain.IdentityEvidence{}, Disclosures: []domain.DisclosureEvidence{}, Delegations: []domain.DelegationEvidence{},
		Decisions: decisions, Purchase: domain.PurchaseEvidence{TaskID: task, Quotes: append([]domain.Quote{}, quotes...), Orders: []domain.Order{}},
	}
	if evidence.Decisions == nil {
		evidence.Decisions = []gateway.DecisionRecord{}
	}
	for _, order := range orders {
		evidence.Purchase.Orders = append(evidence.Purchase.Orders, order.Order)
	}
	identityCredentials := map[string]string{}
	grantIndexes := map[string]int{}
	for _, g := range snap.Grants {
		if g.Task != task {
			continue
		}
		grantIndexes[g.ID] = len(evidence.Delegations)
		evidence.Delegations = append(evidence.Delegations, domain.DelegationEvidence{
			GrantID: g.ID, ParentID: g.Parent, RootID: g.Root, Issuer: g.Issuer, Grantee: g.Grantee, Mode: g.Mode, Status: g.Status,
			Revision: g.Revision, RemainingDepth: &g.Depth, NBF: g.NBF, EXP: g.EXP,
		})
		rememberIdentityCredential(snap, identityCredentials, g.Issuer, g.IssuerCredential)
		rememberIdentityCredential(snap, identityCredentials, g.Grantee, g.GranteeCredential)
	}
	identityIndexes := make(map[string]int, len(identityCredentials))
	for id, credentialID := range identityCredentials {
		record := snap.Identities[id]
		cert := snap.Certifications[snap.Domains[record.Domain].Certification]
		identityIndexes[id] = len(evidence.Identity)
		evidence.Identity = append(evidence.Identity, domain.IdentityEvidence{
			SubjectID: id, DomainID: record.Domain, Kind: record.Kind, Status: record.Status,
			KeyVersion: record.KeyVersion, IssuerDID: snap.Credentials[credentialID].Issuer,
			CertificationID: cert.ID, CertificationDigest: cert.Digest,
		})
	}
	for _, decision := range decisions {
		proof, err := rt.gatewayStore.DecisionEvidence(ctx, decision.DecisionID)
		if errors.Is(err, gateway.ErrNotFound) {
			continue
		}
		if err != nil {
			return taskEvidencePage{}, err
		}
		disclosures, err := protocol.ParseSDJWTDisclosures(proof.Package.LeafPresentation)
		if err != nil {
			return taskEvidencePage{}, err
		}
		anchor, err := rt.decisionSnapshot(ctx, decision)
		if err != nil {
			return taskEvidencePage{}, err
		}
		credential := decisionCredential(anchor, decision, proof)
		roles := domain.DisclosureEvidence{
			SubjectID: decision.Actor, DecisionID: decision.DecisionID, CredentialID: credential.ID,
			IssuerDID: credential.Issuer, SubjectKeyVersion: credential.SubjectKeyVersion,
			IssuerKeyVersion: credential.IssuerKeyVersion, Status: credential.Status,
		}
		for _, claim := range disclosures {
			switch claim.Name {
			case "domain":
				roles.DomainID = claim.Value
			case "role":
				roles.Role = claim.Value
			}
		}
		if roles.DomainID != "" && roles.Role != "" {
			evidence.Disclosures = append(evidence.Disclosures, roles)
		}
		if index, ok := identityIndexes[decision.Actor]; ok {
			evidence.Identity[index].DecisionID = decision.DecisionID
		}
		for order, grantID := range decision.GrantPath {
			index, ok := grantIndexes[grantID]
			if !ok {
				continue
			}
			grant := &evidence.Delegations[index]
			grant.DecisionID = decision.DecisionID
			if order < len(proof.Package.Grants) && grant.MaxAmountMinor == nil {
				grant.MaxAmountMinor = recordedAmountLimit(snap.Grants[grantID], proof.Package.Grants[order])
			}
		}
	}
	// The supplier retains RP root issuance even before the buyer receives it.
	// The buyer-facing peer endpoint returns only this anchored projection.
	if err := fillDelegationLimits(ctx, task, snap, evidence.Delegations, rt.delegation.Delivery); err != nil {
		return taskEvidencePage{}, err
	}
	sortEvidenceIdentities(&evidence)
	return taskEvidencePage{Evidence: evidence, More: more}, nil
}

func sortEvidenceIdentities(evidence *domain.Evidence) {
	slices.SortFunc(evidence.Delegations, func(a, b domain.DelegationEvidence) int { return strings.Compare(a.GrantID, b.GrantID) })
	slices.SortFunc(evidence.Identity, func(a, b domain.IdentityEvidence) int { return strings.Compare(a.SubjectID, b.SubjectID) })
}

// fillDelegationLimits fills gaps in the proof projection from local retained
// issuance or delivery material for the same task and grant anchor.
func fillDelegationLimits(ctx context.Context, task string, snapshot *protocol.SnapshotView, grants []domain.DelegationEvidence,
	delivery func(context.Context, string, string, bool) (protocol.DelegationEvidence, error),
) error {
	for i := range grants {
		grant := &grants[i]
		anchor, ok := snapshot.Grants[grant.GrantID]
		if grant.MaxAmountMinor != nil || !ok || anchor.Task != task {
			continue
		}
		for _, received := range []bool{false, true} {
			material, err := delivery(ctx, anchor.Grantee, anchor.ID, received)
			if registry.HasCode(err, protocol.ErrCodeMaterialNotSynced) {
				continue
			}
			if err != nil {
				return err
			}
			if len(material.Grants) > 0 {
				grant.MaxAmountMinor = recordedAmountLimit(anchor, material.Grants[len(material.Grants)-1])
				if grant.MaxAmountMinor != nil {
					break
				}
			}
		}
	}
	return nil
}

func rememberIdentityCredential(snapshot *protocol.SnapshotView, identities map[string]string, subject, credentialID string) {
	oldID := identities[subject]
	current, candidate := snapshot.Credentials[oldID], snapshot.Credentials[credentialID]
	if oldID == "" || candidate.SubjectKeyVersion > current.SubjectKeyVersion ||
		(candidate.SubjectKeyVersion == current.SubjectKeyVersion && credentialID < oldID) {
		identities[subject] = credentialID
	}
}

func recordedAmountLimit(anchor registry.Grant, compact string) *int64 {
	if anchor.Digest != registry.Digest([]byte(compact)) {
		return nil
	}
	parsed, err := protocol.ParseCompactJWS(compact, protocol.TypeGrantJWS)
	if err != nil {
		return nil
	}
	var claims protocol.GrantClaims
	if protocol.DecodeStrictJSON(parsed.PayloadBytes, &claims) != nil {
		return nil
	}
	return domain.AmountLimit(claims.Constraints)
}
