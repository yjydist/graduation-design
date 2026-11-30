// Package gateway exposes the L3 HTTP/mTLS REST adapter over the L2 supplier C gateway domain service.
package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	domgw "grad/platform/core/domain/gateway"
	"grad/platform/internal/httpx"
	"grad/platform/internal/mtls"
	"grad/protocol"
	"grad/protocol/registry"
)

// ErrorBody is the canonical structured error envelope returned by gateway HTTP endpoints.
type ErrorBody = httpx.ErrorEnvelope

type domainService interface {
	CreateChallenge(ctx context.Context, req domgw.ChallengeRequest) (*domgw.ChallengeResponse, error)
	UpdateContext(ctx context.Context, taskID string, req domgw.ContextUpdateRequest) (*domgw.ContextResponse, error)
	ExecuteAccess(ctx context.Context, requestID string, rawBody []byte) (*domgw.ExecuteResponse, error)
	GetDecision(ctx context.Context, id string) (*domgw.DecisionRecord, error)
	CheckReady(ctx context.Context) (*domgw.ReadyStatus, error)
	RegisterOrderOutcomeCase(ctx context.Context, caller domgw.CallerIdentity, req domgw.OrderOutcomeCaseRequest) (*domgw.OrderOutcomeCaseResponse, error)
	AuditOrderOutcome(ctx context.Context, caller domgw.CallerIdentity, req domgw.AuditOrderOutcomeRequest) (*domgw.AuditOrderOutcomeResponse, error)
}

// Server serves REST endpoints for supplier C's resource access gateway over an L2 domain Service.
type Server struct {
	ops     domainService
	handler http.Handler
}

// NewServer constructs a configured gateway HTTP Server backed by svc.
func NewServer(svc *domgw.Service) (*Server, error) {
	if svc == nil {
		return nil, fmt.Errorf("gateway domain service is required")
	}
	return newServerWithOps(svc), nil
}

func newServerWithOps(ops domainService) *Server {
	s := &Server{ops: ops}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/auth/challenges", s.handleCreateChallenge)
	mux.HandleFunc("POST /v1/contexts/{taskId}", s.handleUpdateContext)
	mux.HandleFunc("POST /v1/access/execute", s.handleExecute)
	mux.HandleFunc("GET /v1/decisions/{id}", s.handleGetDecision)
	mux.HandleFunc("GET /v1/health/ready", s.handleReady)
	mux.HandleFunc("POST /v1/internal/order-outcome-cases", s.handleRegisterOrderOutcomeCase)
	mux.HandleFunc("POST /v1/audit/order-outcomes", s.handleAuditOrderOutcome)
	s.handler = httpx.JSONRoutes(mux)
	return s
}

// Handler returns the HTTP handler for the gateway wrapped with X-Request-Id middleware.
func (s *Server) Handler() http.Handler {
	return s.handler
}

func (s *Server) handleCreateChallenge(w http.ResponseWriter, r *http.Request) {
	var req domgw.ChallengeRequest
	if !httpx.DecodeRequest(w, r, &req) {
		return
	}
	resp, err := s.ops.CreateChallenge(r.Context(), req)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleUpdateContext(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("taskId")
	if strings.TrimSpace(taskID) == "" {
		httpx.WriteDomainError(w, r, registry.NewError(protocol.ErrCodeInvalidSchema, "taskId path parameter is required"))
		return
	}
	var req domgw.ContextUpdateRequest
	if !httpx.DecodeRequest(w, r, &req) {
		return
	}
	resp, err := s.ops.UpdateContext(r.Context(), taskID, req)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Server) handleExecute(w http.ResponseWriter, r *http.Request) {
	reqID := httpx.RequestID(r)
	var body json.RawMessage
	if !httpx.DecodeRequest(w, r, &body) {
		return
	}
	resp, err := s.ops.ExecuteAccess(r.Context(), reqID, body)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetDecision(w http.ResponseWriter, r *http.Request) {
	decID := r.PathValue("id")
	if strings.TrimSpace(decID) == "" {
		httpx.WriteDomainError(w, r, registry.NewError(protocol.ErrCodeInvalidSchema, "decision id is required"))
		return
	}
	rec, err := s.ops.GetDecision(r.Context(), decID)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	status, err := s.ops.CheckReady(r.Context())
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

func (s *Server) handleRegisterOrderOutcomeCase(w http.ResponseWriter, r *http.Request) {
	var req domgw.OrderOutcomeCaseRequest
	if !httpx.DecodeRequest(w, r, &req) {
		return
	}
	resp, err := s.ops.RegisterOrderOutcomeCase(r.Context(), extractCallerIdentity(r), req)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, resp)
}

func (s *Server) handleAuditOrderOutcome(w http.ResponseWriter, r *http.Request) {
	var req domgw.AuditOrderOutcomeRequest
	if !httpx.DecodeRequest(w, r, &req) {
		return
	}
	resp, err := s.ops.AuditOrderOutcome(r.Context(), extractCallerIdentity(r), req)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func extractCallerIdentity(r *http.Request) domgw.CallerIdentity {
	id, ok := mtls.Caller(r)
	if !ok {
		return domgw.CallerIdentity{}
	}
	return domgw.CallerIdentity{
		Role: id.Role,
		DID:  id.DID,
	}
}
