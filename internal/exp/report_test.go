package exp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/lifecycle"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/workspace"
)

func TestReportFormatsAndRedaction(t *testing.T) {
	dir := t.TempDir()
	report := summary{Instance: "verify-test", Channel: "authchannel", StartedAt: time.Unix(1, 0).UTC(),
		Suites: []suiteReport{{Name: "Exp-1", Rows: 1, Files: []string{"functional.csv"}}}}
	if err := writeSummary(dir, report); err != nil {
		t.Fatal(err)
	}
	if err := saveCSV(dir, "functional.csv", [][]string{{"product", "code"}, {"P2", "AMOUNT_LIMIT_EXCEEDED"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed summary
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Suites) != 1 || parsed.Suites[0].Rows != 1 {
		t.Fatalf("summary: %s", raw)
	}
	wire, err := os.ReadFile(filepath.Join(dir, "functional.csv"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(wire)).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][1] != "AMOUNT_LIMIT_EXCEEDED" {
		t.Fatalf("csv: %s (%v)", wire, err)
	}
	for _, secret := range [][]byte{[]byte("Bearer "), []byte("privateKey"), []byte("nonce"), []byte("salt"), []byte("Authorization")} {
		if bytes.Contains(raw, secret) || bytes.Contains(wire, secret) {
			t.Fatalf("report exposes %q", secret)
		}
	}
}

func TestStatisticsNearestRank(t *testing.T) {
	twenty := make([]float64, 20)
	for i := range twenty {
		twenty[i] = float64(len(twenty) - i)
	}
	for _, tc := range []struct {
		name           string
		samples        []float64
		mean, p50, p95 float64
	}{
		{"empty", nil, 0, 0, 0},
		{"single", []float64{7}, 7, 7, 7},
		{"unsorted", []float64{5, 1, 3, 2, 4}, 3, 3, 5},
		{"twenty", twenty, 10.5, 10, 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mean, p50, p95 := stats(tc.samples)
			if mean != tc.mean || p50 != tc.p50 || p95 != tc.p95 {
				t.Fatalf("statistics = (%v, %v, %v), want (%v, %v, %v)", mean, p50, p95, tc.mean, tc.p50, tc.p95)
			}
		})
	}
}

func TestRevocationReports(t *testing.T) {
	start := time.Unix(1, 0)
	rounds := []revocationRound{
		measureRevocation(start, start.Add(2*time.Millisecond), start.Add(5*time.Millisecond),
			framework.EventNotice{Block: 1, ObservedUnixNs: start.Add(-time.Millisecond).UnixNano()}),
		measureRevocation(start, start.Add(4*time.Millisecond), start.Add(9*time.Millisecond),
			framework.EventNotice{Block: 2, ObservedUnixNs: start.Add(3 * time.Millisecond).UnixNano()}),
		measureRevocation(start, start.Add(6*time.Millisecond), start.Add(12*time.Millisecond),
			framework.EventNotice{Block: 3, ObservedUnixNs: start.Add(10 * time.Millisecond).UnixNano()}),
	}
	rounds[0].code, rounds[1].code = protocol.AncestorInactive, protocol.AncestorInactive
	rounds[2].code, rounds[2].allowed = "ALLOW", true
	dir := t.TempDir()
	details, distributions := revocationRows(rounds)
	wantDetails := [][]string{
		{"round", "request_to_confirmation_ms", "request_to_event_ms", "event_after_confirmation_ms", "request_to_result_ms", "code", "block", "allowed_after_event", "order_check"},
		{"1", "2.000", "0.000", "0.000", "5.000", protocol.AncestorInactive, "1", "0", "OK"},
		{"2", "4.000", "3.000", "0.000", "9.000", protocol.AncestorInactive, "2", "0", "OK"},
		{"3", "6.000", "10.000", "4.000", "12.000", "ALLOW", "3", "1", "OK"},
	}
	wantDistributions := [][]string{
		{"metric", "rounds", "mean_ms", "p50_ms", "p95_ms", "max_ms", "allowed_after_event", "unconfirmed"},
		{"request_to_confirmation_ms", "3", "4.000", "4.000", "6.000", "6.000", "1", "0"},
		{"request_to_event_ms", "3", "4.333", "3.000", "10.000", "10.000", "1", "0"},
		{"event_after_confirmation_ms", "3", "1.333", "0.000", "4.000", "4.000", "1", "0"},
		{"request_to_result_ms", "3", "8.667", "9.000", "12.000", "12.000", "1", "0"},
	}
	assertCSV(t, dir, "revocation.csv", details, wantDetails)
	assertCSV(t, dir, "revocation_summary.csv", distributions, wantDistributions)
}

func TestRevocationAuditCountsOrderDespiteDeniedResponse(t *testing.T) {
	for _, code := range []string{protocol.AncestorInactive, protocol.PolicyDenied, protocol.StateUnavailable, "ALLOW"} {
		t.Run(code, func(t *testing.T) {
			access := procurement.Execution{Decision: framework.Decision{TaskID: "other", Action: procurement.OrderCreate, Code: code, Allow: code == "ALLOW"}}
			var resultErr error
			if !access.Decision.Allow {
				resultErr = protocol.Reject(code, "grant")
			}
			if code == protocol.StateUnavailable {
				access = procurement.Execution{} // No gateway receipt.
			}
			orders := []procurement.Order{{TaskID: "current"}}
			var unrelated revocationRound
			if err := unrelated.checkResult("other", access, resultErr, orders, nil); (err == nil) != (code == protocol.AncestorInactive) ||
				unrelated.allowed != access.Decision.Allow {
				t.Fatalf("unrelated order affected result: %+v, %v", unrelated, err)
			}
			round := revocationRound{response: 5 * time.Millisecond}
			if err := round.checkResult("current", access, resultErr, orders, nil); err == nil {
				t.Fatal("accepted a committed order after revocation")
			}
			details, summary := revocationRows([]revocationRound{round})
			if details[1][4] != "5.000" || details[1][5] != code || details[1][7] != "1" {
				t.Fatalf("lost timing, response or order evidence: %v", details)
			}
			for _, row := range summary[1:] {
				if row[6] != "1" {
					t.Fatalf("incorrect allowed_after_event: %v", row)
				}
			}
		})
	}
}

func TestComparisonReportSeparatesOutcomes(t *testing.T) {
	samples := []measurement{
		{decision: framework.Decision{Code: "ALLOW", StateMillis: 1, CryptoMillis: 2, TransactionMillis: 1}, committedTransactionMillis: 3, total: 6},
		{decision: framework.Decision{Code: protocol.PolicyDenied, StateMillis: 11, CryptoMillis: 20, TransactionMillis: 1}, committedTransactionMillis: 2, total: 33},
		{decision: framework.Decision{Code: "ALLOW", StateMillis: 3, CryptoMillis: 4, TransactionMillis: 1}, committedTransactionMillis: 5, total: 12},
	}
	rows := append([][]string{comparisonHeader}, comparisonRows("B1", samples)...)
	want := [][]string{
		{"configuration", "outcome", "phase", "samples", "mean_ms", "p50_ms", "p95_ms"},
		{"B1", "ALLOW", "state", "2", "2.000", "1.000", "3.000"},
		{"B1", "ALLOW", "crypto", "2", "3.000", "2.000", "4.000"},
		{"B1", "ALLOW", "committed_transaction", "2", "4.000", "3.000", "5.000"},
		{"B1", "ALLOW", "total", "2", "9.000", "6.000", "12.000"},
		{"B1", protocol.PolicyDenied, "state", "1", "11.000", "11.000", "11.000"},
		{"B1", protocol.PolicyDenied, "crypto", "1", "20.000", "20.000", "20.000"},
		{"B1", protocol.PolicyDenied, "committed_transaction", "1", "2.000", "2.000", "2.000"},
		{"B1", protocol.PolicyDenied, "total", "1", "33.000", "33.000", "33.000"},
	}
	assertCSV(t, t.TempDir(), "comparison.csv", rows, want)
}

type sampleOrders struct {
	procurement.GatewayStore
	rows []procurement.Order
	fail bool
}

func (s sampleOrders) OrderHistory(_ context.Context, before int64, limit int) ([]procurement.Order, int64, error) {
	end := int(min(before, int64(len(s.rows))))
	if s.fail && end < len(s.rows) {
		return nil, 0, fmt.Errorf("sample orders unavailable")
	}
	start := max(0, end-limit)
	return s.rows[start:end], int64(start), nil
}

func TestPairedOrderAuditWalksAllPages(t *testing.T) {
	for _, fault := range []string{"none", "warmup", "sample", "read failure"} {
		t.Run(fault, func(t *testing.T) {
			orders := sampleOrders{fail: fault == "read failure"}
			orders.rows = append(orders.rows, procurement.Order{TaskID: "task", QuoteID: fault})
			for i := range 201 {
				orders.rows = append(orders.rows, procurement.Order{TaskID: "task", QuoteID: fmt.Sprintf("P1-%d", i)})
			}
			orders.rows = append(orders.rows, procurement.Order{TaskID: "other", QuoteID: "sample"})
			denied := map[string]bool{"warmup": true, "sample": true}
			err := checkPairedOrders(t.Context(), orders, "task", denied)
			if (err != nil) != (fault != "none") {
				t.Fatalf("P2 audit with %q: %v", fault, err)
			}
		})
	}
}

type depthFixture struct {
	t        *testing.T
	hops     map[string]int
	requests map[string]int
}

func (f depthFixture) WalletView(context.Context, string) (procurement.WalletView, error) {
	return procurement.WalletView{Actor: "B1", DID: "buyer-did"}, nil
}

func (f depthFixture) CreatePath(_ context.Context, task, mode string, limit int64, hops int, target string) (string, error) {
	f.t.Helper()
	if mode != protocol.ResourcePreauth || limit != 100000 || target != "B1" || f.hops[task] != 0 {
		f.t.Fatalf("unexpected path fixture: %s %s %d %d %s", task, mode, limit, hops, target)
	}
	f.hops[task] = hops
	return task + "-leaf", nil
}

func (f depthFixture) Evidence(_ context.Context, actor string, request protocol.AccessRequest, disclose []string) (protocol.AccessEvidence, error) {
	f.t.Helper()
	hops := f.hops[request.TaskID]
	if actor != "B1" || request.Action != procurement.QuoteRead || request.Attributes["productId"] != "P1" ||
		request.Attributes["quantity"] != 1 || disclose != nil || hops == 0 {
		f.t.Fatalf("unexpected %d-hop proof request by %s: %+v", hops, actor, request)
	}
	f.requests[request.TaskID]++
	return protocol.AccessEvidence{Request: request, LeafID: request.TaskID + "-leaf", Grants: make([]string, hops)}, nil
}

func (f depthFixture) Verify(_ context.Context, leaf string, _ int64) (framework.VerificationResult, error) {
	return framework.VerificationResult{Snapshot: protocol.VerifiedChainSnapshot{
		Identities:     map[string]protocol.Identity{"C0": {}, "B1": {}},
		Certifications: map[string]protocol.Certification{"C": {}, "B": {}},
	}}, nil
}

func TestDepthReportUsesOneBuyerQuotePath(t *testing.T) {
	paths := depthFixture{t: t, hops: make(map[string]int), requests: make(map[string]int)}
	processed := make(map[string]int)
	execute := func(_ context.Context, evidence protocol.AccessEvidence) (procurement.Execution, error) {
		processed[evidence.Request.TaskID]++
		hash, err := protocol.Digest(evidence.Request)
		return procurement.Execution{Decision: framework.Decision{Allow: true, Code: "ALLOW", Actor: "buyer-did", TaskID: evidence.Request.TaskID, Action: procurement.QuoteRead, RequestHash: hash}, Quote: &procurement.Quote{ID: "quote", Actor: "buyer-did", Product: "P1", TaskID: evidence.Request.TaskID, Quantity: 1, Total: 80000, Expires: 10}}, err
	}
	rows, err := depthRows(t.Context(), paths, execute, paths, "depth", 3)
	header := []string{"hops", "samples", "mean_ms", "p50_ms", "p95_ms", "evidence_bytes", "observed", "identities", "certifications"}
	if err != nil || len(rows) != 5 || !slices.Equal(rows[0], header) {
		t.Fatalf("depth rows = %v (%v)", rows, err)
	}
	for i, hops := range []int{1, 2, 4, 8} {
		task := fmt.Sprintf("depth-%d", hops)
		row := rows[i+1]
		if paths.hops[task] != hops || paths.requests[task] != 5 || processed[task] != 5 ||
			len(row) != len(header) || row[0] != fmt.Sprint(hops) || row[1] != "3" || row[6] != "ALLOW" || row[7] != "2" || row[8] != "2" {
			t.Fatalf("unexpected %d-hop measurement: row %v, proofs %d, executions %d", hops, row, paths.requests[task], processed[task])
		}
	}
	for _, invalid := range []string{"empty", "wrong-actor", "wrong-price"} {
		bad := func(ctx context.Context, e protocol.AccessEvidence) (procurement.Execution, error) {
			got, err := execute(ctx, e)
			switch invalid {
			case "empty":
				got.Quote = &procurement.Quote{}
			case "wrong-actor":
				got.Quote.Actor = "B2"
			case "wrong-price":
				got.Quote.Total = 1
			}
			return got, err
		}
		if _, err := depthRows(t.Context(), paths, bad, paths, invalid, 3); err == nil {
			t.Fatalf("accepted %s quote", invalid)
		}
	}
	deny := func(context.Context, protocol.AccessEvidence) (procurement.Execution, error) {
		return procurement.Execution{Decision: framework.Decision{Code: protocol.PolicyDenied}}, protocol.Reject(protocol.PolicyDenied, "")
	}
	if _, err := depthRows(t.Context(), paths, deny, paths, "deny", 3); err == nil {
		t.Fatal("depth report accepted a denied quote")
	}
}

func assertCSV(t *testing.T, dir, name string, rows, want [][]string) {
	t.Helper()
	if err := saveCSV(dir, name, rows); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	got, err := csv.NewReader(file).ReadAll()
	if err != nil || !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("%s = %v (%v), want %v", name, got, err, want)
	}
}

func TestFunctionalRejectsIncompletePurchaseEvidence(t *testing.T) {
	quote := &procurement.Quote{ID: "quote", Actor: "B1", TaskID: "task", Product: "P1", Quantity: 1, Total: 80001, Expires: 10}
	allowed := procurement.Execution{Decision: framework.Decision{Allow: true, Code: "ALLOW", Actor: "B1", TaskID: "task", Action: procurement.QuoteRead, RequestHash: protocol.DigestBytes([]byte("quote"))}, Quote: quote}
	if err := checkFunctionalQuote("B1", "task", "P1", allowed, nil); err == nil {
		t.Error("accepted incorrect quote amount")
	}
	if err := checkFunctionalOrder("P1", quote, allowed, nil); err == nil {
		t.Error("accepted a missing order receipt")
	}
	denied := procurement.Execution{Decision: framework.Decision{Code: protocol.PolicyDenied, Reason: procurement.AmountLimitExceeded,
		Actor: "B1", TaskID: "task", Action: procurement.OrderCreate, RequestHash: protocol.DigestBytes([]byte("order"))}}
	if err := checkFunctionalOrder("P2", quote, denied, protocol.Deny(denied.Reason, "")); err == nil {
		t.Error("accepted amount denial with a quote for another product")
	}
	quote.Product, quote.Total = "P2", 120000
	for _, reason := range []string{procurement.AmountLimitExceeded, procurement.QuoteExpired, "TASK_RISK_BLOCKED"} {
		denied.Reason = reason
		err := checkFunctionalOrder("P2", quote, denied, protocol.Deny(reason, ""))
		if (err == nil) != (reason == procurement.AmountLimitExceeded) {
			t.Errorf("denial %s: %v", reason, err)
		}
	}
}

func TestEventObserverWaitEvent(t *testing.T) {
	token := protocol.GenerateNonce()
	suspended := framework.EventNotice{
		TxID: "tx-suspend", Block: 17, Kind: "domain", ID: "B", Status: protocol.Suspended,
		ObservedUnixNs: time.Unix(1000, 500).UnixNano(),
	}
	want := framework.EventNotice{
		TxID:           "tx-match",
		Block:          19,
		Kind:           "domain",
		ID:             "B",
		Status:         protocol.Active,
		ObservedUnixNs: suspended.ObservedUnixNs - 100,
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/events" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch calls.Add(1) {
		case 1:
			json.NewEncoder(w).Encode([]framework.EventNotice{suspended})
		case 2:
			json.NewEncoder(w).Encode([]framework.EventNotice{
				{TxID: "tx-stale", Block: 16, Kind: "domain", ID: "B", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-kind", Block: 18, Kind: "grant", ID: "B", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-id", Block: 18, Kind: "domain", ID: "A", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-status", Block: 18, Kind: "domain", ID: "B", Status: protocol.Suspended, ObservedUnixNs: suspended.ObservedUnixNs},
			})
		case 3:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			json.NewEncoder(w).Encode([]framework.EventNotice{want})
		}
	}))
	defer server.Close()

	observer := eventObserver{log: &procurement.DomainHTTP{Base: map[string]string{"C": server.URL}, Token: token, Client: server.Client()}}
	if got, err := observer.waitEvent(t.Context(), "domain", "B", protocol.Suspended); err != nil || got != suspended {
		t.Fatalf("waitEvent suspension = %+v, %v, want %+v", got, err, suspended)
	}
	got, err := observer.waitEvent(t.Context(), "domain", "B", protocol.Active)
	if err != nil || got != want {
		t.Fatalf("waitEvent = %+v, %v, want %+v", got, err, want)
	}
	if calls.Load() < 4 {
		t.Fatalf("expected retries across stale and transient responses, got %d calls", calls.Load())
	}

	unauthorized := &procurement.DomainHTTP{Base: map[string]string{"C": server.URL}, Token: protocol.GenerateNonce(), Client: server.Client()}
	if _, err := unauthorized.Events(t.Context()); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("unauthorized fetch = %v, want HTTP 403", err)
	}
}

func TestCentralizedBaselineVerify(t *testing.T) {
	now := int64(1000)
	window := protocol.Window{NotBefore: 900, Expires: 1100}
	digest := protocol.DigestBytes([]byte("anchor"))
	rootDID := "did:web:127.0.0.1%3A18100"
	issuerA := "did:web:127.0.0.1%3A18101"
	actorA0 := issuerA + ":subjects:A0"
	actorA1 := issuerA + ":subjects:A1"
	issuerC := "did:web:127.0.0.1%3A18103"
	actorC0 := issuerC + ":subjects:C0"
	rights := protocol.Rights{
		Resources: []string{procurement.Catalog},
		Actions:   []string{procurement.QuoteRead},
		Audiences: []string{"C"},
	}
	task := protocol.Task{
		ID:              "c0-task",
		Mode:            protocol.DomainAuthority,
		PrincipalDomain: "A",
		Delegate:        actorA1,
		ResourceDomain:  "C",
		ResourceOwner:   actorC0,
		AuthorityScope:  procurement.PurchaseScope,
		Rights:          rights,
		Window:          window,
		State:           protocol.State{Status: protocol.Active, Revision: 1},
	}
	taskDigest, err := task.Digest()
	if err != nil {
		t.Fatal(err)
	}
	grant := protocol.Grant{
		GrantClaims: protocol.GrantClaims{
			ID:                "c0-task-G0",
			Issuer:            actorA0,
			Subject:           actorA1,
			IssuerCredential:  actorA0 + "-1",
			SubjectCredential: actorA1 + "-1",
			TaskID:            task.ID,
			TaskDigest:        taskDigest,
			Rights:            rights,
			Window:            window,
			Depth:             0,
		},
		Digest: digest,
		State:  protocol.State{Status: protocol.Active, Revision: 1},
	}
	view := protocol.VerifiedChainSnapshot{
		Root: protocol.Root{
			ApplicationKey: protocol.ApplicationKey{DID: rootDID, KeyID: rootDID + "#key-1", KeyVersion: 1, DocumentDigest: digest},
			Modes:          []string{protocol.ResourcePreauth, protocol.DomainAuthority},
		},
		Task:   task,
		Grants: []protocol.Grant{grant},
		Domains: map[string]protocol.Domain{
			"A": {ID: "A", DID: issuerA, Certification: "cert-A", Authorities: map[string]string{procurement.PurchaseScope: actorA0}, State: protocol.State{Status: protocol.Active, Revision: 1}},
			"C": {ID: "C", DID: issuerC, Certification: "cert-C", Authorities: map[string]string{procurement.PurchaseScope: actorC0}, State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		Certifications: map[string]protocol.Certification{
			"A": {CertificationClaims: protocol.CertificationClaims{ID: "cert-A", Issuer: rootDID, Domain: "A", Window: window, Scopes: []protocol.IssuerScope{{Issuer: issuerA, KeyVersion: 1, Claims: []string{"domain", "role"}}}}, Digest: digest, State: protocol.State{Status: protocol.Active, Revision: 1}},
			"C": {CertificationClaims: protocol.CertificationClaims{ID: "cert-C", Issuer: rootDID, Domain: "C", Window: window, Scopes: []protocol.IssuerScope{{Issuer: issuerC, KeyVersion: 1, Claims: []string{"domain", "role"}}}}, Digest: digest, State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		Identities: map[string]protocol.Identity{
			issuerA: {ApplicationKey: protocol.ApplicationKey{DID: issuerA, KeyID: issuerA + "#key-1", KeyVersion: 1, DocumentDigest: digest}, Domain: "A", Role: "issuer", State: protocol.State{Status: protocol.Active, Revision: 1}},
			actorA0: {ApplicationKey: protocol.ApplicationKey{DID: actorA0, KeyID: actorA0 + "#key-1", KeyVersion: 1, DocumentDigest: digest}, Domain: "A", Role: "owner", State: protocol.State{Status: protocol.Active, Revision: 1}},
			actorA1: {ApplicationKey: protocol.ApplicationKey{DID: actorA1, KeyID: actorA1 + "#key-1", KeyVersion: 1, DocumentDigest: digest}, Domain: "A", Role: "delegate", State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		Credentials: map[string]protocol.Credential{
			actorA0 + "-1": {ID: actorA0 + "-1", Subject: actorA0, Issuer: issuerA, SubjectVersion: 1, IssuerVersion: 1, Digest: digest, Window: window, State: protocol.State{Status: protocol.Active, Revision: 1}},
			actorA1 + "-1": {ID: actorA1 + "-1", Subject: actorA1, Issuer: issuerA, SubjectVersion: 1, IssuerVersion: 1, Digest: digest, Window: window, State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		ValidFrom:  window.NotBefore,
		ValidUntil: window.Expires,
	}

	records, err := snapshotRecords(view)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "c0.db")
	baseline, err := openCentralized(t.Context(), path, records)
	if err != nil {
		t.Fatal(err)
	}
	defer baseline.db.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	var journal string
	err = baseline.db.WithTx(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journal)
	})
	if err != nil || journal != "wal" {
		t.Fatalf("baseline journal = %q, %v, want wal", journal, err)
	}

	result, err := baseline.Verify(t.Context(), grant.ID, now)
	if err != nil {
		t.Fatalf("baseline Verify: %v", err)
	}
	if result.CacheHit || result.ObservedBlock != 0 || !reflect.DeepEqual(result.Snapshot, view) {
		t.Fatalf("baseline result = %+v, want snapshot %+v", result, view)
	}
	if _, err := baseline.Verify(t.Context(), "missing-grant", now); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("missing grant = %v, want %s", err, protocol.PathInvalid)
	}
}

func TestExperimentRunsUseIndependentOutputDirectories(t *testing.T) {
	root := t.TempDir()
	manager := lifecycle.Manager{Root: root}
	first, err := newRunDirectory(manager, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSummary(first, summary{Instance: "first"}); err != nil {
		t.Fatal(err)
	}
	second, err := newRunDirectory(manager, root)
	if err != nil || second == first {
		t.Fatalf("second output dir: %q %v", second, err)
	}
	if err := saveCSV(second, "comparison.csv", [][]string{{"partial"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(first, "summary.json"))
	var record summary
	if err != nil || json.Unmarshal(raw, &record) != nil || record.Instance != "first" {
		t.Fatal("partial output changed the previous summary")
	}
}

func rejectOutput(t *testing.T, manager lifecycle.Manager, out string) {
	t.Helper()
	// A cancelled context keeps this an offline test even if validation regresses.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := Run(ctx, manager, Options{Suite: "Exp-1", Out: out, Samples: 1, RevocationRounds: 1})
	if err == nil || !strings.Contains(err.Error(), "--out .local/experiments") {
		t.Errorf("expected independent output suggestion for %q, got %v", out, err)
	}
}

func TestExperimentOutputSurvivesDamagedDemoParent(t *testing.T) {
	manager := lifecycle.Manager{Root: t.TempDir()}
	parent := filepath.Dir(manager.Dir("demo"))
	if err := os.MkdirAll(filepath.Dir(parent), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parent, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newRunDirectory(manager, ".local/experiments"); err != nil {
		t.Fatalf("independent output: %v", err)
	}
	if _, err := newRunDirectory(manager, filepath.Join(parent, "reports")); !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("expected malformed output path to fail with ENOTDIR, got %v", err)
	}
	if got, err := os.ReadFile(parent); err != nil || string(got) != "unrelated" {
		t.Fatalf("damaged demo parent changed: %q, %v", got, err)
	}
}

func TestExperimentOutputRemainsReservedDuringReset(t *testing.T) {
	manager := lifecycle.Manager{Root: t.TempDir()}
	dir := manager.Dir("demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(manager.Root, "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	actual, err := resolveOutput(filepath.Join(link, "reports"))
	if err != nil {
		t.Fatal(err)
	}
	entries, err := outputReservations(manager)
	if err != nil {
		t.Fatal(err)
	}
	// Reset removes the allocation between discovery and comparison.
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, actual} {
		if err := checkOutput(entries, path); err == nil || !strings.Contains(err.Error(), "--out .local/experiments") {
			t.Errorf("lost reservation for %s after reset: %v", path, err)
		}
	}
}

func TestExperimentOutputPreservesWorkspaceLocks(t *testing.T) {
	for _, name := range []string{"instance-demo", "foreground-demo", "tokens-demo", "allocation", "fabric-tools"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			manager := lifecycle.Manager{Root: root}
			lockDir := filepath.Join(root, ".local", "locks")
			rejectOutput(t, manager, filepath.Join(lockDir, name))
			rejectOutput(t, manager, filepath.Join(".local", "locks", name, "reports"))
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Errorf("unexpected instance or output: %v, %v", entries, err)
			}
			if err := os.MkdirAll(lockDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(lockDir, filepath.Join(root, "lock-alias")); err != nil {
				t.Fatal(err)
			}
			rejectOutput(t, manager, filepath.Join("lock-alias", name))
			rejectOutput(t, manager, filepath.Join("lock-alias", name, "reports"))
			if entries, err := os.ReadDir(lockDir); err != nil || len(entries) != 0 {
				t.Errorf("created output in workspace locks: %v, %v", entries, err)
			}
			if _, err := newRunDirectory(manager, "lock-alias/"+name+"-standalone"); err != nil {
				t.Fatalf("rejected independent sibling of lock: %v", err)
			}
			lock, err := workspace.Root(root).Lock(t.Context(), name)
			if err != nil {
				t.Fatalf("cannot acquire lock after output checks: %v", err)
			}
			lock.Close()
		})
	}
}

func TestExperimentRejectsDemoOutputFromCheckoutAlias(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "Checkout")
	if err := os.MkdirAll(filepath.Join(dir, "cmd", "grad-clean"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmd", "grad-clean", "main.go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(parent, "checkout")
	if _, err := os.Stat(alias); os.IsNotExist(err) {
		// A checkout differing only by case can have its own output tree.
		if err := os.Mkdir(alias, 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := newRunDirectory(lifecycle.Manager{Root: dir}, filepath.Join(alias, ".local/locks/instance-demo")); err != nil {
			t.Fatalf("rejected independent checkout: %v", err)
		}
		alias = filepath.Join(parent, "linked")
		if err := os.Symlink(dir, alias); err != nil {
			t.Fatal(err)
		}
	}
	canonical, err := workspace.FindRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := workspace.FindRoot(alias)
	if err != nil {
		t.Fatal(err)
	}
	demo := workspace.Root(canonical).Dir("demo")
	rejectOutput(t, lifecycle.Manager{Root: root}, filepath.Join(demo, "reports"))
	if _, err := os.Stat(filepath.Join(dir, ".local")); !os.IsNotExist(err) {
		t.Fatalf("output check touched workspace: %v", err)
	}
}

func TestExperimentOutputVolumeAlias(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// macOS exposes the same directory under two mount paths. Neither
	// spelling contains a symlink after resolving /var to /private/var.
	alias := filepath.Join("/System/Volumes/Data", root)
	original, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := os.Stat(alias); err != nil || !os.SameFile(original, other) {
		t.Skip("temporary directory has no Data volume alias")
	}
	manager := lifecycle.Manager{Root: root}
	for _, reserved := range manager.ReservedOutputPaths() {
		rel, err := filepath.Rel(root, reserved)
		if err != nil {
			t.Fatal(err)
		}
		rejectOutput(t, manager, filepath.Join(alias, rel, "reports"))
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("output check touched workspace: %v, %v", entries, err)
	}
	demo := manager.Dir("demo")
	if err := os.MkdirAll(demo, 0700); err != nil {
		t.Fatal(err)
	}
	rejectOutput(t, manager, filepath.Join("/System/Volumes/Data", demo, "existing-parent", "reports"))
	if entries, err := os.ReadDir(demo); err != nil || len(entries) != 0 {
		t.Fatalf("output check touched demo: %v, %v", entries, err)
	}
	if _, err := newRunDirectory(manager, filepath.Join("/System/Volumes/Data", demo+"-standalone")); err != nil {
		t.Fatalf("rejected independent sibling: %v", err)
	}
	reservations, err := outputReservations(manager)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(demo); err != nil {
		t.Fatal(err)
	}
	if err := checkOutput(reservations, filepath.Join("/System/Volumes/Data", demo, "reports")); err == nil {
		t.Fatal("lost reservation through volume alias after reset")
	}
}

func TestExperimentRejectsDemoOutputBeforeCreatingAnything(t *testing.T) {
	root := t.TempDir()
	manager := lifecycle.Manager{Root: root}
	demo := manager.Dir("demo")
	relative, err := filepath.Rel(root, demo)
	if err != nil {
		t.Fatal(err)
	}
	rejectOutput(t, manager, demo)
	rejectOutput(t, manager, filepath.Join(relative, "reports"))
	rejectOutput(t, manager, ".local/instances/demo/reports")
	rejectOutput(t, manager, ".local/instances/.demo-reset-"+workspace.Root(root).ID()+"/reports")
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected instance or output: %v, %v", entries, err)
	}
	if err := os.MkdirAll(demo, 0o700); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"alias": relative, "dangling": filepath.Join(demo, "missing")} {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
		rejectOutput(t, manager, filepath.Join(link, "nested", "reports"))
	}
	if entries, err := os.ReadDir(demo); err != nil || len(entries) != 0 {
		t.Fatalf("created output in demo: %v, %v", entries, err)
	}
	if _, err := os.Stat(manager.Dir("")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected allocation: %v", err)
	}
	sibling := relative + "-standalone"
	if err := os.MkdirAll(filepath.Join(root, sibling), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sibling, filepath.Join(root, "reports")); err != nil {
		t.Fatal(err)
	}
	if _, err := newRunDirectory(manager, "reports/independent"); err != nil {
		t.Fatalf("rejected link to independent sibling directory: %v", err)
	}
}

func TestKeptAllocationAndIndependentReportSurviveDemoReset(t *testing.T) {
	root := t.TempDir()
	for _, tool := range []string{"docker", "ps"} {
		if err := os.WriteFile(filepath.Join(root, tool), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", root)
	manager := lifecycle.Manager{Root: root}
	if err := os.MkdirAll(manager.Dir("demo"), 0o700); err != nil {
		t.Fatal(err)
	}
	// With no chaincode binary, startup stops just after allocating the
	// temporary instance. --keep-instance must retain this failure for inspection.
	opts := Options{Suite: "Exp-1", Out: ".local/experiments", Keep: true, Samples: 1, RevocationRounds: 1}
	if err := Run(t.Context(), manager, opts); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "authregistry") {
		t.Fatalf("expected startup to stop at missing chaincode, got %v", err)
	}
	dirs, err := os.ReadDir(manager.Dir(""))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("missing retained allocation: %v, %v", dirs, err)
	}
	instance, err := manager.Load(dirs[0].Name())
	if err != nil || !instance.Ephemeral {
		t.Fatalf("invalid retained allocation: %v, %v", instance, err)
	}
	batch, err := newRunDirectory(manager, opts.Out)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSummary(batch, summary{Instance: instance.Name}); err != nil {
		t.Fatal(err)
	}
	if err := saveCSV(batch, "functional.csv", [][]string{{"observed"}, {"ALLOW"}}); err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for _, path := range []string{filepath.Join(batch, "functional.csv"), filepath.Join(batch, "summary.json"), filepath.Join(manager.Dir(instance.Name), "instance.json")} {
		before[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := workspace.Root(root).Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(manager.Dir("demo")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("demo remained after reset: %v", err)
	}
	for path, want := range before {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("reset changed %s: %v", path, err)
		}
	}
}

func TestQuorumPauseRejectsApplicationErrors(t *testing.T) {
	for _, err := range []error{nil, protocol.Reject(protocol.InvalidSchema, "task"), context.DeadlineExceeded} {
		if got := verifyPause(err, 42, 42); got == nil {
			t.Fatalf("accepted non-ordering result: %v", err)
		}
	}
}

func TestRevocationAuditFailureKeepsUncertaintyAndPositiveEvidence(t *testing.T) {
	rounds := make([]revocationRound, 3)
	denied := procurement.Execution{Decision: framework.Decision{TaskID: "task", Action: procurement.OrderCreate, Code: protocol.AncestorInactive}}
	rejected := protocol.Reject(protocol.AncestorInactive, "grant")
	if err := rounds[0].checkResult("task", denied, rejected, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := rounds[1].checkResult("task", denied, rejected, nil, context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing check error: %v", err)
	}
	allow := procurement.Execution{Decision: framework.Decision{Code: "ALLOW", Allow: true}}
	if err := rounds[2].checkResult("task", allow, nil, nil, context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing check error: %v", err)
	}
	rows, summary := revocationRows(rounds)
	for i, want := range [][]string{{"0", "OK"}, {"", "ERROR"}, {"1", "ERROR"}} {
		if !slices.Equal(rows[i+1][7:], want) {
			t.Fatalf("round %d: %v", i+1, rows[i+1])
		}
	}
	for _, row := range summary[1:] {
		if !slices.Equal(row[6:], []string{"1", "1"}) {
			t.Fatalf("wrong confirmed and unknown counts: %v", row)
		}
	}
}

func TestRevocationRequiresCurrentOrderDecision(t *testing.T) {
	rejected := protocol.Reject(protocol.AncestorInactive, "grant")
	for _, fault := range []string{"other task", "other action", "extra quote"} {
		t.Run(fault, func(t *testing.T) {
			access := procurement.Execution{Decision: framework.Decision{TaskID: "task", Action: procurement.OrderCreate, Code: protocol.AncestorInactive}}
			switch fault {
			case "other task":
				access.TaskID = "other"
			case "other action":
				access.Action = procurement.QuoteRead
			case "extra quote":
				access.Quote = &procurement.Quote{ID: "unrelated"}
			}
			var round revocationRound
			if err := round.checkResult("task", access, rejected, nil, nil); err == nil {
				t.Fatal("accepted an unrelated denial")
			}
		})
	}
	var missing revocationRound
	if err := missing.checkResult("task", procurement.Execution{}, nil, nil, context.DeadlineExceeded); err == nil || missing.allowed || missing.code != protocol.StateUnavailable {
		t.Fatalf("an empty result cannot confirm a leak: %+v, %v", missing, err)
	}
}

func TestUnexpectedStepResult(t *testing.T) {
	err := checkStep("SUSPENDED", protocol.AncestorInactive, "ALLOW", nil)
	if err == nil || err.Error() != "SUSPENDED expected ANCESTOR_INACTIVE, got ALLOW" {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
	cause := protocol.Reject(protocol.AncestorInactive, "grant")
	if err := checkStep("ACTIVE", "ALLOW", protocol.AncestorInactive, cause); !errors.Is(err, cause) {
		t.Fatalf("lost cause: %v", err)
	}
}

func TestAllowedReceiptsMatchCurrentPurchase(t *testing.T) {
	wallet := &functionalWallet{paths: []string{"task"}}
	quoted, _ := wallet.Quote(t.Context(), "B2", "task", "P1", 1)
	ordered, _ := wallet.Order(t.Context(), "B2", "task", quoted.Quote.ID)
	for _, fault := range []string{"valid", "bare allow", "wrong buyer", "wrong task", "wrong decision", "wrong request", "invalid digest"} {
		t.Run(fault, func(t *testing.T) {
			q, o := quoted, ordered
			quote, order := *q.Quote, *o.Order
			q.Quote, o.Order = &quote, &order
			switch fault {
			case "bare allow":
				q.Quote, o.Order = nil, nil
			case "wrong buyer":
				q.Actor, quote.Actor, o.Actor, order.Actor = "did:B1", "did:B1", "did:B1", "did:B1"
			case "wrong task":
				quote.TaskID, order.TaskID = "other", "other"
			case "wrong decision":
				q.TaskID, o.TaskID = "other", "other"
			case "wrong request":
				q.SubmittedHash, o.SubmittedHash = o.RequestHash, q.RequestHash
			case "invalid digest":
				q.RequestHash, q.SubmittedHash = "x", "x"
				o.RequestHash, o.SubmittedHash, order.RequestHash = "x", "x", "x"
			}
			qErr := checkFunctionalQuote("did:B2", "task", "P1", q, nil)
			oErr := checkFunctionalOrder("P1", quoted.Quote, o, nil)
			if (qErr == nil) != (fault == "valid") || (oErr == nil) != (fault == "valid") {
				t.Fatalf("quote %v, order %v", qErr, oErr)
			}
		})
	}
}
