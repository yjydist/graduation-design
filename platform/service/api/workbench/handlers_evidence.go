package workbench

import (
	"net/http"

	"grad/platform/core/domain/auth"
	"grad/platform/internal/httpx"
	preg "grad/protocol/registry"
)

func (s *Server) runEvidence(w http.ResponseWriter, r *http.Request, principal auth.Principal) {
	if s.cfg.Evidence == nil {
		writeError(w, r, preg.ErrCodeStateUnavailable, "operation unavailable in this domain")
		return
	}
	out, err := s.cfg.Evidence.ProjectRunEvidence(r.Context(), principal, r.PathValue("runId"))
	if err != nil {

		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Server) decision(w http.ResponseWriter, r *http.Request, principal auth.Principal) {
	if s.cfg.Evidence == nil {
		writeError(w, r, preg.ErrCodeStateUnavailable, "decision unavailable")
		return
	}
	record, err := s.cfg.Evidence.ReadDecision(r.Context(), principal, r.PathValue("decisionId"))
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, record)
}
