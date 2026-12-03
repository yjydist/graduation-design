// Package registryhttp exposes asynchronous registry operations over mTLS.
package registryhttp

import (
	"context"
	"encoding/json"
	"net/http"

	"grad/framework/identity"
	"grad/framework/transport/httpx"
	"grad/framework/transport/mtls"
	"grad/protocol/registry"
)

// Operations admits a verified caller's mutation and reads its original outcome.
type Operations interface {
	HasBackend() bool
	Accept(context.Context, string, registry.Management, string, json.RawMessage, bool) (*identity.OperationView, error)
	Operation(context.Context, registry.Management, string) (*identity.OperationView, error)
}

// Handler binds verified TLS identities to host-approved Fabric callers before
// reading request bodies. The domain service owns operation admission and status.
func Handler(operations Operations, resolve func(mtls.Identity) (registry.Management, bool)) http.Handler {
	mux := http.NewServeMux()
	authorized := func(handle func(http.ResponseWriter, *http.Request, registry.Management)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			peer, verified := mtls.Caller(r)
			if verified && resolve != nil {
				if caller, approved := resolve(peer); approved && caller.Valid() {
					handle(w, r, caller)
					return
				}
			}
			httpx.WriteDomainError(w, r, registry.Reject(registry.ErrCodeIdentityManagementForbidden))
		}
	}
	mux.HandleFunc("POST /registry/management/{method}", authorized(func(w http.ResponseWriter, r *http.Request, caller registry.Management) {
		method := r.PathValue("method")
		switch method {
		case "RegisterIdentity":
			// Registration must go through the dual-proof coordinator.
			httpx.WriteDomainError(w, r, registry.Reject(registry.ErrCodeRegistrationProofInvalid))
			return
		case "Read", "Initialize", "Probe":
			httpx.WriteDomainError(w, r, registry.Reject(registry.ErrCodeInvalidStructure))
			return
		}
		key, ok := httpx.RequestKey(w, r)
		if !ok {
			return
		}
		var input json.RawMessage
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		if operations == nil || !operations.HasBackend() {
			httpx.WriteDomainError(w, r, registry.Reject(registry.ErrCodeStateUnavailable))
			return
		}
		view, err := operations.Accept(r.Context(), key, caller, method, input, true)
		respond(w, r, http.StatusAccepted, view, err)
	}))
	mux.HandleFunc("GET /registry/operations/{id}", authorized(func(w http.ResponseWriter, r *http.Request, caller registry.Management) {
		if operations == nil {
			httpx.WriteDomainError(w, r, registry.Reject(registry.ErrCodeStateUnavailable))
			return
		}
		view, err := operations.Operation(r.Context(), caller, r.PathValue("id"))
		respond(w, r, http.StatusOK, view, err)
	}))
	return httpx.JSONRoutes(mux)
}

func respond(w http.ResponseWriter, r *http.Request, status int, view *identity.OperationView, err error) {
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, view)
}
