// Package registry provides the L3 HTTP/mTLS API adapter over the L2
// management operation domain service.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	domreg "grad/platform/core/domain/registry"
	"grad/platform/internal/httpx"
	"grad/platform/internal/mtls"
	preg "grad/protocol/registry"
)

type operationService interface {
	HasBackend() bool
	ResolveManagementCaller(fingerprint, mspID string) (preg.Management, bool)
	IsOperationAuditor(fingerprint, mspID string) bool
	Accept(ctx context.Context, opKey string, caller preg.Management, method string, input json.RawMessage, triggerBackend bool) (*domreg.OperationView, error)
	Operation(ctx context.Context, caller preg.Management, opID string) (*domreg.OperationView, error)
}

// Server adapts L2 core/domain/registry.Service to the management HTTP/mTLS API.
type Server struct {
	ops     operationService
	handler http.Handler
}

// NewServer constructs and registers the management API routes for svc.
func NewServer(svc *domreg.Service) (*Server, error) {
	if svc == nil {
		return nil, errors.New("registry domain service is required")
	}
	return newServerWithOps(svc), nil
}

func newServerWithOps(ops operationService) *Server {
	s := &Server{ops: ops}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/operations/{operationId...}", s.handleGetOperation)
	mux.HandleFunc("POST /v1/management/{method}", s.handlePostManagement)
	s.handler = httpx.JSONRoutes(mux)
	return s
}

// Handler serves registration and operation queries through the common HTTP pipeline.
func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) resolveCaller(w http.ResponseWriter, r *http.Request) (preg.Management, bool) {
	id, authenticated := mtls.Caller(r)
	if authenticated && id.Fingerprint != "" {
		if caller, ok := s.ops.ResolveManagementCaller(id.Fingerprint, id.MSPID); ok {
			return caller, true
		}
		if s.ops.IsOperationAuditor(id.Fingerprint, id.MSPID) {
			return preg.Management{MSPID: id.MSPID, CertificateSHA256: id.Fingerprint}, true
		}
	}
	httpx.WriteDomainError(w, r, preg.NewError(preg.ErrCodeIdentityManagementForbidden, "verified mTLS management caller required"))
	return preg.Management{}, false
}

func (s *Server) handleGetOperation(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.resolveCaller(w, r)
	if !ok {
		return
	}
	opID := r.PathValue("operationId")
	if opID == "" {
		httpx.WriteDomainError(w, r, preg.NewError(preg.ErrCodeInvalidSchema, "missing operationId"))
		return
	}
	view, err := s.ops.Operation(r.Context(), caller, opID)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Server) handlePostManagement(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.resolveCaller(w, r)
	if !ok {
		return
	}
	if !s.ops.HasBackend() {
		httpx.WriteDomainError(w, r, preg.NewError(preg.ErrCodeStateUnavailable, "management submission backend unavailable"))
		return
	}
	var body json.RawMessage
	if !httpx.DecodeRequest(w, r, &body) {
		return
	}
	opKey, ok := httpx.RequestKey(w, r)
	if !ok {
		return
	}
	method := r.PathValue("method")
	view, err := s.ops.Accept(r.Context(), opKey, caller, method, body, true)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, view)
}
