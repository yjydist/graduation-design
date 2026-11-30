// Package workbench provides the L3 browser REST API adapter over L2
// core/domain/procurement and core/domain/evidence services.
package workbench

import (
	"context"
	_ "embed"
	"errors"
	"net/http"

	"grad/platform/core/domain/auth"
	"grad/platform/core/domain/evidence"
	"grad/platform/core/domain/procurement"
	"grad/platform/internal/httpx"
	preg "grad/protocol/registry"
)

// Config binds the L3 browser workbench API to its L2 domain services and readiness probe.
type Config struct {
	DeploymentID string
	DomainID     string
	Sessions     *auth.SessionService
	Authority    *procurement.AuthorityService
	Procurement  *procurement.Service
	Evidence     *evidence.Service
	Ready        func(context.Context) error
}

// Server serves the /api/v1/* browser REST API for one workbench domain (A, B, or C).
type Server struct {
	cfg     Config
	handler http.Handler
}

// NewServer validates required workbench bindings and constructs a Server.
func NewServer(cfg Config) (*Server, error) {
	if cfg.DeploymentID == "" || (cfg.DomainID != "A" && cfg.DomainID != "B" && cfg.DomainID != "C") {
		return nil, errors.New("valid workbench deployment and domain required")
	}
	if cfg.Sessions == nil || cfg.Authority == nil || cfg.Ready == nil {
		return nil, errors.New("workbench session, authority, and readiness bindings required")
	}
	return newServer(cfg), nil
}

func newServer(cfg Config) *Server {
	s := &Server{cfg: cfg}
	mux := http.NewServeMux()
	for _, endpoint := range s.routes() {
		mux.HandleFunc(endpoint.method+" "+apiPrefix+endpoint.path, endpoint.handler)
	}
	s.handler = httpx.JSONRoutes(mux)
	return s
}

const apiPrefix = "/api/v1"

//go:embed openapi.json
var openAPI []byte

type route struct {
	method, path string
	handler      http.HandlerFunc
}

func (s *Server) routes() []route {
	return []route{
		{"GET", "/openapi.json", serveOpenAPI},
		{"GET", "/health/ready", s.readiness},
		{"POST", "/session/login", s.login},
		{"GET", "/session", s.authenticated("", s.currentSession)},
		{"POST", "/session/logout", s.sessionHandler("", s.logout, false)},
		{"GET", "/management/purchasing-authority", s.authenticated(auth.RoleAdmin, s.purchasingAuthority)},
		{"POST", "/management/purchasing-authority", s.authenticated(auth.RoleAdmin, s.setPurchasingAuthority)},
		{"GET", "/operations/{operationId}", s.authenticated("", s.operation)},
		{"POST", "/chat", s.authenticated(auth.RoleBuyer, s.chat)},
		{"GET", "/drafts/{draftId}", s.authenticated(auth.RoleBuyer, s.getDraft)},
		{"PUT", "/drafts/{draftId}", s.authenticated(auth.RoleBuyer, s.updateDraft)},
		{"POST", "/drafts/{draftId}/confirm", s.authenticated(auth.RoleBuyer, s.confirmDraft)},
		{"GET", "/runs", s.authenticated(auth.RoleBuyer, s.listRuns)},
		{"GET", "/runs/{runId}", s.authenticated(auth.RoleBuyer, s.getRun)},
		{"POST", "/runs/{runId}/suspend", s.authenticated(auth.RoleBuyer, s.suspendRun)},
		{"POST", "/runs/{runId}/resume", s.authenticated(auth.RoleBuyer, s.resumeRun)},
		{"GET", "/runs/{runId}/evidence", s.authenticated(auth.RoleBuyer, s.runEvidence)},
		{"GET", "/decisions/{decisionId}", s.authenticated("", s.decision)},
	}
}

// Handler serves browser routes through the common HTTP pipeline.
func (s *Server) Handler() http.Handler { return s.handler }

func serveOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openAPI)
}

func (s *Server) readiness(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Ready(r.Context()); err != nil {
		writeError(w, r, preg.ErrCodeStateUnavailable, "workbench domain not ready")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		DomainID string `json:"domainId"`
		Ready    bool   `json:"ready"`
	}{s.cfg.DomainID, true})
}

func writeError(w http.ResponseWriter, r *http.Request, code, message string) {
	httpx.WriteDomainError(w, r, preg.NewError(code, message))
}
