package workbench

import (
	"net/http"
	"strings"

	"grad/platform/core/domain/auth"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/internal/httpx"
	"grad/protocol"
	preg "grad/protocol/registry"
)

type browserOperation struct {
	domreg.OperationView
	TxID        *string `json:"txId"`
	BlockNumber *int64  `json:"blockNumber"`
}

func operationResponse(view *domreg.OperationView) browserOperation {
	out := browserOperation{OperationView: *view}
	if view.TxID != "" && !strings.HasPrefix(view.TxID, "pending:") {
		txID := view.TxID
		out.TxID = &txID
	}
	if view.BlockHash != "" && view.ValidationCode != nil {
		blockNumber := view.BlockNumber
		out.BlockNumber = &blockNumber
	}
	return out
}

func (s *Server) purchasingAuthority(w http.ResponseWriter, r *http.Request, principal auth.Principal) {
	view, err := s.cfg.Authority.ReadPurchasingAuthority(r.Context(), principal)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, view)
}

func (s *Server) setPurchasingAuthority(w http.ResponseWriter, r *http.Request, principal auth.Principal) {
	var input struct {
		ExpectedRevision    uint64  `json:"expectedRevision"`
		PurchasingAuthority *string `json:"purchasingAuthority"`
	}
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	authority := input.PurchasingAuthority
	if input.ExpectedRevision == 0 || input.ExpectedRevision > uint64(protocol.MaxSafeInt) ||
		(authority != nil && (!strings.HasPrefix(*authority, "did:web:") || len(*authority) <= len("did:web:"))) {
		writeError(w, r, preg.ErrCodeInvalidSchema, "positive expectedRevision and service DID or null required")
		return
	}
	key, ok := httpx.RequestKey(w, r)
	if !ok {
		return
	}
	view, err := s.cfg.Authority.SetPurchasingAuthority(r.Context(), principal, key, input.ExpectedRevision, authority)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, operationResponse(view))
}

func (s *Server) operation(w http.ResponseWriter, r *http.Request, principal auth.Principal) {
	opID := r.PathValue("operationId")
	view, err := s.cfg.Authority.GetOperation(r.Context(), principal, opID)
	if err != nil {
		if preg.HasCode(err, preg.ErrCodeIdentityManagementForbidden) || preg.HasCode(err, preg.ErrCodeOperationUnknown) {
			writeError(w, r, preg.ErrCodeOperationUnknown, "unknown operation")
			return
		}
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, operationResponse(view))
}
