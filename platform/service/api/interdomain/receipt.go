package interdomain

import (
	"net/http"

	"grad/platform/core/domain/wallet"
	"grad/platform/internal/httpx"
	"grad/platform/internal/mtls"
	"grad/protocol"
	"grad/protocol/registry"
)

// NewWalletReceiptHandler returns an L3 HTTP handler serving POST /v1/internal/order-outcome-receipts.
// It strictly enforces mTLS caller identity (did:web:c.local with C_AUDIT_SERVICE, C_AUDITOR, or
// C-AUDITOR role) via the wallet domain's AuthorizeReceiptSender before applying the receipt.
func NewWalletReceiptHandler(w *wallet.WalletContext) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+PathOrderOutcomeReceipts, func(rw http.ResponseWriter, r *http.Request) {
		handleDeliverOrderOutcomeReceipt(w, rw, r)
	})
	return httpx.JSONRoutes(mux)
}

func handleDeliverOrderOutcomeReceipt(w *wallet.WalletContext, rw http.ResponseWriter, r *http.Request) {
	id, ok := mtls.Caller(r)
	if !ok {
		httpx.WriteDomainError(rw, r, registry.NewError(protocol.ErrCodeAuditForbidden, "authenticated C receipt service required"))
		return
	}
	if authErr := wallet.AuthorizeReceiptSender(id.Role, id.DID); authErr != nil {
		httpx.WriteDomainError(rw, r, authErr)
		return
	}
	if w == nil {
		httpx.WriteDomainError(rw, r, registry.NewError(protocol.ErrCodeStateUnavailable, "wallet context unavailable"))
		return
	}
	var rec protocol.OrderOutcomeReceipt
	if !httpx.DecodeRequest(rw, r, &rec) {
		return
	}
	resp, err := w.ApplyOrderOutcomeReceipt(r.Context(), rec)
	if err != nil {
		httpx.WriteDomainError(rw, r, err)
		return
	}
	httpx.WriteJSON(rw, http.StatusOK, resp)
}
