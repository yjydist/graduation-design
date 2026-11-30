package interdomain

import (
	"context"
	"errors"
	"net/http"

	domgw "grad/platform/core/domain/gateway"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/internal/httpx"
	"grad/platform/internal/mtls"
	"grad/protocol/registry"
)

type supplierOperations interface {
	IssueRemoteRoot(context.Context, domreg.RootGrantRequest) (*domreg.GrantDelivery, *domreg.OperationView, error)
	AckRemoteRootReceipt(context.Context, string, string) error
	ReadRemoteRootAmount(context.Context, string) (domgw.RootGrantAmount, error)
	EnsureSupplierContext(context.Context, string) error
	ReadRemoteTaskEvidence(context.Context, string) (*domgw.TaskEvidence, error)
}

type peerAuditor interface {
	AuditOrderOutcomeForPeer(context.Context, domgw.CallerIdentity, string, domgw.AuditOrderOutcomeRequest) (*domgw.AuditOrderOutcomeResponse, error)
}

// DomainCServer serves A's supplier requests and B's access and reconciliation.
type DomainCServer struct {
	supplier  supplierOperations
	auditor   peerAuditor
	brokerDID string
	handler   http.Handler
}

func NewDomainCServer(cfg Bindings, supplier *domgw.SupplierWorkbench, auditor *domgw.Service, brokerDID string, gateway http.Handler) (*DomainCServer, error) {
	if supplier == nil || auditor == nil || brokerDID == "" || gateway == nil {
		return nil, errors.New("domain C supplier, gateway, and broker bindings are required")
	}
	return newDomainCServer(cfg, supplier, auditor, brokerDID, gateway)
}

func newDomainCServer(cfg Bindings, supplier supplierOperations, auditor peerAuditor, brokerDID string, gateway http.Handler) (*DomainCServer, error) {
	mux, pins, err := domainMux("C", cfg)
	if err != nil {
		return nil, err
	}
	s := &DomainCServer{supplier: supplier, auditor: auditor, brokerDID: brokerDID}
	mux.HandleFunc("POST "+PathRoot, pins.fromDomain("A", s.issueRoot))
	mux.HandleFunc("POST "+PathRootReceipt, pins.fromDomain("A", s.rootReceipt))
	mux.HandleFunc("GET "+PathRootAmountPrefix+"{taskId}", pins.fromDomain("A", s.rootAmount))
	mux.HandleFunc("POST "+PathContext, pins.fromDomain("B", s.context))
	mux.HandleFunc("GET "+PathEvidencePrefix+"{taskId}", pins.fromDomain("A", s.evidence))
	mux.HandleFunc("POST /v1/auth/challenges", pins.fromDomain("B", gateway.ServeHTTP))
	mux.HandleFunc("POST /v1/access/execute", pins.fromDomain("B", gateway.ServeHTTP))
	mux.HandleFunc("POST /v1/internal/order-outcome-cases", pins.fromDomain("B", gateway.ServeHTTP))
	mux.HandleFunc("POST /v1/audit/order-outcomes", pins.fromDomain("B", s.audit))
	s.handler = httpx.JSONRoutes(mux)
	return s, nil
}

func (s *DomainCServer) Handler() http.Handler { return s.handler }

func (s *DomainCServer) issueRoot(w http.ResponseWriter, r *http.Request) {
	var input domreg.RootGrantRequest
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	delivery, op, err := s.supplier.IssueRemoteRoot(r.Context(), input)
	out := domreg.RootGrantResponse{Operation: op, Delivery: delivery}
	if err != nil {
		if op == nil {
			httpx.WriteDomainError(w, r, err)
			return
		}
		out.Code = registry.CodeOf(err)
		if out.Code == "" {
			out.Code = registry.ErrCodeStateUnavailable
		}
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *DomainCServer) rootReceipt(w http.ResponseWriter, r *http.Request) {
	var input domreg.RootGrantReceipt
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	if err := s.supplier.AckRemoteRootReceipt(r.Context(), input.GrantID, input.Digest); err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *DomainCServer) rootAmount(w http.ResponseWriter, r *http.Request) {
	out, err := s.supplier.ReadRemoteRootAmount(r.Context(), r.PathValue("taskId"))
	writeReply(w, r, out, err)
}

func (s *DomainCServer) context(w http.ResponseWriter, r *http.Request) {
	var input struct {
		TaskID string `json:"taskId"`
	}
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	if err := s.supplier.EnsureSupplierContext(r.Context(), input.TaskID); err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *DomainCServer) evidence(w http.ResponseWriter, r *http.Request) {
	out, err := s.supplier.ReadRemoteTaskEvidence(r.Context(), r.PathValue("taskId"))
	writeReply(w, r, out, err)
}

func (s *DomainCServer) audit(w http.ResponseWriter, r *http.Request) {
	var input domgw.AuditOrderOutcomeRequest
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	id, _ := mtls.Caller(r)
	out, err := s.auditor.AuditOrderOutcomeForPeer(r.Context(), domgw.CallerIdentity{DID: id.DID, Role: id.Role}, s.brokerDID, input)
	writeReply(w, r, out, err)
}

func writeReply(w http.ResponseWriter, r *http.Request, reply any, err error) {
	if err != nil {
		httpx.WriteDomainError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, reply)
}
