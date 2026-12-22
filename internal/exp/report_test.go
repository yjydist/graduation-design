package exp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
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
			procurement.EventNotice{Block: 1, ObservedUnixNs: start.Add(-time.Millisecond).UnixNano()}),
		measureRevocation(start, start.Add(4*time.Millisecond), start.Add(9*time.Millisecond),
			procurement.EventNotice{Block: 2, ObservedUnixNs: start.Add(3 * time.Millisecond).UnixNano()}),
		measureRevocation(start, start.Add(6*time.Millisecond), start.Add(12*time.Millisecond),
			procurement.EventNotice{Block: 3, ObservedUnixNs: start.Add(10 * time.Millisecond).UnixNano()}),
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

func TestTaskOrderAuditIncludesOlderOrdersOutsideDisplayLimit(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	orders, err := procurement.NewCommerce(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	// The denied quotes precede more than 200 orders on the same task.
	err = db.WithTx(ctx, func(tx *sql.Tx) error {
		for i := range 204 {
			id := fmt.Sprintf("Q%d", i)
			task := "task"
			if i == 203 {
				task = "other"
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO quotes VALUES(?, 'B1', ?, 'P2', 1, 120000, 30)", id, task); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO orders VALUES(?, 'B1', ?, 'order.create', ?, ?, ?, 120000, 1)", id, task, id, protocol.DigestBytes([]byte(id)), id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	denied := map[string]bool{"Q0": true, "Q1": true}
	if err := checkDeniedOrders(ctx, orders, "other", denied); err != nil {
		t.Fatal(err)
	}
	if err := checkDeniedOrders(ctx, orders, "task", denied); err == nil || !strings.Contains(err.Error(), "denied quote") {
		t.Fatalf("missed early order: %v", err)
	}
	count, err := orders.OrderCount(ctx)
	if err != nil || count != 204 {
		t.Fatalf("incomplete order count: %d, %v", count, err)
	}
	records, err := taskOrders(ctx, orders, "task")
	if err != nil || len(records) != 203 {
		t.Fatalf("incomplete task audit: %d, %v", len(records), err)
	}
	var round revocationRound
	refusal := procurement.Execution{Decision: framework.Decision{TaskID: "task", Action: procurement.OrderCreate, Code: protocol.AncestorInactive}}
	if err := round.checkResult("task", refusal, protocol.Reject(protocol.AncestorInactive, "grant"), records, nil); err == nil || !round.allowed {
		t.Fatalf("missed revoked task's early order: %+v, %v", round, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := checkDeniedOrders(ctx, orders, "task", denied); err == nil {
		t.Fatal("unavailable orders accepted")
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

type eventSource func() ([]procurement.EventNotice, error)

func (f eventSource) Events(context.Context) ([]procurement.EventNotice, error) { return f() }

func TestEventObserverWaitEvent(t *testing.T) {
	suspended := procurement.EventNotice{
		TxID: "tx-suspend", Block: 17, Kind: "domain", ID: "B", Status: protocol.Suspended,
		ObservedUnixNs: time.Unix(1000, 500).UnixNano(),
	}
	want := procurement.EventNotice{
		TxID:           "tx-match",
		Block:          19,
		Kind:           "domain",
		ID:             "B",
		Status:         protocol.Active,
		ObservedUnixNs: suspended.ObservedUnixNs - 100,
	}
	var calls atomic.Int32
	observer := eventObserver{log: eventSource(func() ([]procurement.EventNotice, error) {
		switch calls.Add(1) {
		case 1:
			return []procurement.EventNotice{suspended}, nil
		case 2:
			return []procurement.EventNotice{
				{TxID: "tx-stale", Block: 16, Kind: "domain", ID: "B", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-kind", Block: 18, Kind: "grant", ID: "B", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-id", Block: 18, Kind: "domain", ID: "A", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-status", Block: 18, Kind: "domain", ID: "B", Status: protocol.Suspended, ObservedUnixNs: suspended.ObservedUnixNs},
			}, nil
		case 3:
			return nil, protocol.Reject(protocol.StateUnavailable, "")
		default:
			return []procurement.EventNotice{want}, nil
		}
	})}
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
	root := workspace.Root(t.TempDir())
	first, err := root.NewRunDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSummary(first, summary{Instance: "first"}); err != nil {
		t.Fatal(err)
	}
	second, err := root.NewRunDirectory()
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

func TestExperimentReportSurvivesSessionCleanup(t *testing.T) {
	root := workspace.Root(t.TempDir())
	t.Setenv("PATH", string(root))
	old := filepath.Join(string(root), ".local", "demo", root.ID())
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	batch, err := root.NewRunDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSummary(batch, summary{Instance: "verify-test"}); err != nil {
		t.Fatal(err)
	}
	if err := saveCSV(batch, "functional.csv", [][]string{{"observed"}, {"ALLOW"}}); err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{}
	for _, path := range []string{filepath.Join(batch, "functional.csv"), filepath.Join(batch, "summary.json")} {
		before[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("cleanup changed historical demo: %v", err)
	}
	for path, want := range before {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("reset changed %s: %v", path, err)
		}
	}
}

func TestRevocationAuditFailureKeepsUncertaintyAndPositiveEvidence(t *testing.T) {
	rounds := make([]revocationRound, 4)
	denied := procurement.Execution{Decision: framework.Decision{TaskID: "task", Action: procurement.OrderCreate, Code: protocol.AncestorInactive}}
	rejected := protocol.Reject(protocol.AncestorInactive, "grant")
	if err := rounds[0].checkResult("task", denied, rejected, []procurement.Order{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := rounds[1].checkResult("task", denied, rejected, nil, context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing check error: %v", err)
	}
	allow := procurement.Execution{Decision: framework.Decision{Code: "ALLOW", Allow: true}}
	if err := rounds[2].checkResult("task", allow, nil, nil, context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("missing check error: %v", err)
	}
	source := &functionalWallet{fault: "audit unavailable", paths: []string{"task"}}
	partial, readErr := taskOrders(t.Context(), source, "task")
	if readErr == nil || !errors.Is(rounds[3].checkResult("task", denied, rejected, partial, readErr), readErr) {
		t.Fatal("lost partial order lookup failure")
	}
	rows, summary := revocationRows(rounds)
	for i, want := range [][]string{{"0", "OK"}, {"", "ERROR"}, {"1", "ERROR"}, {"1", "ERROR"}} {
		if !slices.Equal(rows[i+1][7:], want) {
			t.Fatalf("round %d: %v", i+1, rows[i+1])
		}
	}
	for _, row := range summary[1:] {
		if !slices.Equal(row[6:], []string{"2", "1"}) {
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

func TestExpiryRequiresTheReplacementAndAGatewayDecision(t *testing.T) {
	grant := protocol.Grant{GrantClaims: protocol.GrantClaims{ID: "short", TaskID: "task", Window: protocol.Window{NotBefore: 5, Expires: 15}}}
	err := protocol.Reject(protocol.GrantExpired, grant.ID)
	out := procurement.Execution{Decision: framework.Decision{ID: "decision", FailedObject: grant.ID, CreatedAt: 15,
		Code: protocol.GrantExpired, TaskID: grant.TaskID, Action: procurement.QuoteRead, StateRead: new(true)}}
	if !expiredAtGateway(grant, out, err) {
		t.Fatal("rejected expiration at the deadline")
	}
	for _, change := range []func(*procurement.Execution){
		func(e *procurement.Execution) { e.ID = "" },
		func(e *procurement.Execution) { e.CreatedAt-- },
		func(e *procurement.Execution) { e.FailedObject = "parent" },
		func(e *procurement.Execution) { e.StateRead = new(false) },
		func(e *procurement.Execution) { e.Quote = &procurement.Quote{} },
		func(e *procurement.Execution) { e.Code = protocol.PolicyDenied },
	} {
		invalid := out
		change(&invalid)
		if expiredAtGateway(grant, invalid, err) {
			t.Fatalf("invalid expiry evidence: %+v", invalid)
		}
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
	for _, fault := range []string{"valid", "bare allow", "invalid ID", "wrong buyer", "wrong task", "wrong decision", "wrong request", "invalid digest"} {
		t.Run(fault, func(t *testing.T) {
			q, o := quoted, ordered
			quote, order := *q.Quote, *o.Order
			q.Quote, o.Order = &quote, &order
			switch fault {
			case "bare allow":
				q.Quote, o.Order = nil, nil
			case "invalid ID":
				quote.ID, order.ID = "bad/id", "bad/id"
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
