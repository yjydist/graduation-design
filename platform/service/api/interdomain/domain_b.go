package interdomain

import (
	"context"
	"errors"
	"net/http"

	"grad/platform/core/domain/dispatch"
	"grad/platform/core/domain/wallet"
	"grad/platform/internal/httpx"
)

type dispatchOperations interface {
	AcceptDispatch(context.Context, dispatch.DispatchRequest) (dispatch.DispatchStatusView, bool, error)
	GetDispatchStatus(context.Context, string) (dispatch.DispatchStatusView, error)
	InvokeBoundQuote(context.Context, string, wallet.RequestQuoteInput) (wallet.RequestQuoteOutput, error)
	InvokeBoundOrder(context.Context, string, wallet.CreateOrderInput) (wallet.CreateOrderOutput, error)
	RunProbe(context.Context, dispatch.ProbeRequest) (dispatch.ProbeResponse, error)
}

// DomainBServer serves A's dispatch commands and the supplier's order receipts.
type DomainBServer struct {
	dispatch dispatchOperations
	handler  http.Handler
}

func NewDomainBServer(cfg Bindings, service *dispatch.DispatchService, receipts *wallet.WalletContext) (*DomainBServer, error) {
	if service == nil || receipts == nil {
		return nil, errors.New("domain B dispatch and wallet services are required")
	}
	mux, pins, err := domainMux("B", cfg)
	if err != nil {
		return nil, err
	}
	s := &DomainBServer{dispatch: service}
	mux.HandleFunc("POST "+PathDispatch, pins.fromDomain("A", s.accept))
	mux.HandleFunc("GET "+PathDispatch+"/{runId}", pins.fromDomain("A", s.status))
	mux.HandleFunc("POST "+PathDispatch+"/{runId}/quote", pins.fromDomain("A", s.quote))
	mux.HandleFunc("POST "+PathDispatch+"/{runId}/order", pins.fromDomain("A", s.order))
	mux.HandleFunc("POST "+PathProbe, pins.fromDomain("A", s.probe))
	mux.HandleFunc("POST "+PathOrderOutcomeReceipts, pins.fromDomain("C", func(w http.ResponseWriter, r *http.Request) {
		handleDeliverOrderOutcomeReceipt(receipts, w, r)
	}))
	s.handler = httpx.JSONRoutes(mux)
	return s, nil
}

func (s *DomainBServer) Handler() http.Handler { return s.handler }

func (s *DomainBServer) accept(w http.ResponseWriter, r *http.Request) {
	var input dispatch.DispatchRequest
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	view, replayed, err := s.dispatch.AcceptDispatch(r.Context(), input)
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	if replayed {
		httpx.WriteJSON(w, http.StatusOK, view)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, view)
}

func (s *DomainBServer) status(w http.ResponseWriter, r *http.Request) {
	view, err := s.dispatch.GetDispatchStatus(r.Context(), r.PathValue("runId"))
	writeReply(w, r, view, err)
}

func (s *DomainBServer) quote(w http.ResponseWriter, r *http.Request) {
	var input wallet.RequestQuoteInput
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	out, err := s.dispatch.InvokeBoundQuote(r.Context(), r.PathValue("runId"), input)
	writeReply(w, r, out, err)
}

func (s *DomainBServer) order(w http.ResponseWriter, r *http.Request) {
	var input wallet.CreateOrderInput
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	out, err := s.dispatch.InvokeBoundOrder(r.Context(), r.PathValue("runId"), input)
	writeReply(w, r, out, err)
}

func (s *DomainBServer) probe(w http.ResponseWriter, r *http.Request) {
	var input dispatch.ProbeRequest
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	out, err := s.dispatch.RunProbe(r.Context(), input)
	writeReply(w, r, out, err)
}
