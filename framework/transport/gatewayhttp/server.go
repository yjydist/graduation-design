// Package gatewayhttp exposes the gateway's transport-neutral operations using
// bounded JSON, independent of the application's browser routes.
package gatewayhttp

import (
	"net/http"

	"grad/framework/gateway"
	"grad/framework/transport/httpx"
	"grad/framework/transport/mtls"
	"grad/framework/wallet"
	"grad/protocol"
	"grad/protocol/registry"
)

type Options struct {
	// ActionErrorStatus maps application-owned error codes to HTTP statuses.
	// Framework errors use the shared default mapper.
	ActionErrorStatus func(string) int
}

func Mount(mux *http.ServeMux, service *gateway.AuthGateway, opts Options) {
	mux.HandleFunc("POST /auth/challenges", func(w http.ResponseWriter, r *http.Request) {
		var input protocol.ChallengeRequest
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		res, err := service.CreateChallenge(r.Context(), input)
		write(w, r, http.StatusCreated, res, err, opts)
	})
	mux.HandleFunc("POST /access/execute", func(w http.ResponseWriter, r *http.Request) {
		var input protocol.AccessEvidencePackage
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		res, err := service.Execute(r.Context(), httpx.RequestID(r), input)
		write(w, r, http.StatusOK, res, err, opts)
	})
	mux.HandleFunc("POST /contexts/{taskId}", func(w http.ResponseWriter, r *http.Request) {
		identity, ok := caller(r)
		if !ok || !service.AuthorizeContext(identity) {
			forbid(w, r)
			return
		}
		var input gateway.ContextUpdateRequest
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		res, err := service.UpdateContext(r.Context(), r.PathValue("taskId"), input)
		write(w, r, http.StatusOK, res, err, opts)
	})
	mux.HandleFunc("GET /decisions/{id}", func(w http.ResponseWriter, r *http.Request) {
		identity, ok := caller(r)
		if !ok {
			forbid(w, r)
			return
		}
		res, err := service.GetDecision(r.Context(), r.PathValue("id"), identity)
		write(w, r, http.StatusOK, res, err, opts)
	})
	mux.HandleFunc("POST /internal/reconciliation-cases", func(w http.ResponseWriter, r *http.Request) {
		identity, ok := caller(r)
		if !ok {
			forbid(w, r)
			return
		}
		var input protocol.ReconciliationCaseRequest
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		res, err := service.RegisterReconciliationCase(r.Context(), identity, input)
		write(w, r, http.StatusAccepted, res, err, opts)
	})
	mux.HandleFunc("POST /audit/reconciliations", func(w http.ResponseWriter, r *http.Request) {
		identity, ok := caller(r)
		if !ok || !service.AuthorizeAudit(identity) {
			forbid(w, r)
			return
		}
		var input protocol.AuditReconciliationRequest
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		res, err := service.AuditReconciliation(r.Context(), identity, input)
		write(w, r, http.StatusOK, res, err, opts)
	})
}

// MountReceipts attaches a role-bound wallet receipt receiver. Authorization
// runs before parsing the receipt.
func MountReceipts(mux *http.ServeMux, agent *wallet.AgentWallet, authorized func(mtls.Identity) bool) {
	mux.HandleFunc("POST /internal/reconciliation-receipts", func(w http.ResponseWriter, r *http.Request) {
		identity, ok := mtls.Caller(r)
		if !ok || authorized == nil || !authorized(identity) {
			forbid(w, r)
			return
		}
		var input protocol.ReconciliationReceipt
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		res, err := agent.ApplyReconciliationReceipt(r.Context(), input)
		write(w, r, http.StatusOK, res, err, Options{})
	})
}

func caller(r *http.Request) (gateway.CallerIdentity, bool) {
	identity, ok := mtls.Caller(r)
	return gateway.CallerIdentity{DID: identity.DID, Role: identity.Role}, ok
}

func forbid(w http.ResponseWriter, r *http.Request) {
	httpx.WriteDomainError(w, r, registry.NewError(protocol.ErrCodeAuditForbidden, "authenticated caller is not authorized"))
}

func write(w http.ResponseWriter, r *http.Request, status int, result any, err error, opts Options) {
	if err == nil {
		httpx.WriteJSON(w, status, result)
		return
	}
	mapped := httpx.MapError(err)
	if opts.ActionErrorStatus != nil && mapped.StatusCode == http.StatusInternalServerError {
		if code := opts.ActionErrorStatus(mapped.Code); code >= 400 && code < 600 {
			httpx.WriteError(w, code, httpx.RequestID(r), mapped.Code, mapped.DecisionID, http.StatusText(code))
			return
		}
	}
	httpx.WriteDomainError(w, r, err)
}
