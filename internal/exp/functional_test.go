package exp

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

type functionalWallet struct {
	fault       string
	editReceipt func(*procurement.Execution)
	paths       []string
	calls       []string
	audits      int
}

func (w *functionalWallet) CreatePath(_ context.Context, task, mode string, limit int64, depth int, target string) (string, error) {
	want := []string{protocol.ResourcePreauth, protocol.DomainAuthority}
	if w.fault == "path" || len(w.paths) >= len(want) || mode != want[len(w.paths)] || limit != 100000 ||
		depth != 3 || target != "B1" || !protocol.ValidRecordID(task) || slices.Contains(w.paths, task) {
		return "", fmt.Errorf("unexpected path: %s %s %d %d %s", task, mode, limit, depth, target)
	}
	w.paths = append(w.paths, task)
	return task + "-G2", nil
}

func (w *functionalWallet) decision(actor, task, product, action string) procurement.Execution {
	w.calls = append(w.calls, task+"/"+product+"/"+action)
	price, _ := procurement.ProductPrice(product)
	amount := int64(0)
	if action == procurement.OrderCreate {
		amount = price
	}
	hash := protocol.DigestBytes([]byte(action))
	return procurement.Execution{SubmittedHash: hash, Decision: framework.Decision{
		Actor: "did:" + actor, TaskID: task, Action: action, ID: "decision", Code: "ALLOW", Allow: true, RequestHash: hash,
		Business: protocol.Attributes{"product": product, "total": price, "amount": amount, "quantity": 1},
	}}
}

func (w *functionalWallet) Quote(_ context.Context, actor, task, product string, qty int64) (procurement.Execution, error) {
	if !slices.Contains(w.paths, task) {
		return procurement.Execution{}, fmt.Errorf("wallet has no path for %s", task)
	}
	out := w.decision(actor, task, product, procurement.QuoteRead)
	out.Quote = &procurement.Quote{ID: "q-" + product, Actor: out.Actor, TaskID: task, Product: product, Quantity: qty, Total: out.Business["total"].(int64), Expires: 30}
	if w.fault == "buyer" {
		out.Quote.Actor = "did:B2"
	}
	return out, nil
}

func (w *functionalWallet) Order(_ context.Context, actor, task, quote string) (procurement.Execution, error) {
	product := strings.TrimPrefix(quote, "q-")
	out := w.decision(actor, task, product, procurement.OrderCreate)
	if product == "P2" {
		out.Allow, out.Code, out.Reason = false, protocol.PolicyDenied, procurement.AmountLimitExceeded
		if w.fault == "reason" {
			out.Reason = procurement.QuoteExpired
		}
		return out, protocol.Deny(out.Reason, "")
	}
	out.Order = &procurement.Order{ID: "order", Actor: out.Actor, QuoteID: quote, TaskID: task, Total: 80000, RequestHash: out.RequestHash}
	if w.editReceipt != nil {
		w.editReceipt(&out)
	}
	return out, nil
}

func (w *functionalWallet) AuditHistory(_ context.Context, section, before string) (procurement.AuditPage, error) {
	if section != "orders" {
		return procurement.AuditPage{}, fmt.Errorf("unexpected audit section %s", section)
	}
	w.audits++
	switch before {
	case "":
		return procurement.AuditPage{Orders: []procurement.Order{
			{TaskID: w.paths[0], QuoteID: "q-P1"},
			{TaskID: "other", QuoteID: "q-P2"},
		}, Before: "older"}, nil
	case "older":
		switch w.fault {
		case "audit unavailable":
			return procurement.AuditPage{}, fmt.Errorf("audit unavailable")
		case "repeated cursor":
			if w.audits == 2 {
				return procurement.AuditPage{Before: "older"}, nil
			}
		case "committed despite refusal":
			if len(w.paths) == 2 {
				return procurement.AuditPage{Orders: []procurement.Order{{TaskID: w.paths[1], QuoteID: "q-P2"}}}, nil
			}
		}
		return procurement.AuditPage{Orders: []procurement.Order{{TaskID: w.paths[len(w.paths)-1], QuoteID: "q-P1"}}}, nil
	default:
		return procurement.AuditPage{}, fmt.Errorf("unexpected audit cursor %s", before)
	}
}

func modelOptions(t *testing.T, fault string) Options {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "private-key")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model    string            `json:"model"`
			Tools    []json.RawMessage `json:"tools"`
			Choice   string            `json:"tool_choice"`
			Messages []struct {
				Content string `json:"content"`
				ToolID  string `json:"tool_call_id"`
			} `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.Model != "fixture" || len(input.Tools) != 2 ||
			input.Choice != "required" || r.Header.Get("Authorization") != "Bearer private-key" {
			t.Error("invalid controlled model request")
			http.Error(w, "invalid", 400)
			return
		}
		tools, _ := json.Marshal(input.Tools)
		if bytes.Contains(tools, []byte("list_catalog")) || bytes.Contains(tools, []byte("taskId")) || bytes.Contains(tools, []byte("actor")) {
			t.Error("unrestricted tools")
		}
		var goal struct {
			Product string `json:"productId"`
		}
		if err := json.Unmarshal([]byte(input.Messages[1].Content), &goal); err != nil {
			t.Error(err)
		}
		name, args := "request_quote", map[string]string{"productId": goal.Product}
		if len(input.Messages) > 2 {
			var q struct {
				ID string `json:"quoteId"`
			}
			last := input.Messages[len(input.Messages)-1]
			if last.ToolID != "request_quote" || json.Unmarshal([]byte(last.Content), &q) != nil {
				t.Error("quote was not returned")
			}
			name, args = "create_order", map[string]string{"quoteId": q.ID}
		}
		switch fault {
		case "stop", "after quote":
			if fault == "after quote" && name == "request_quote" {
				break
			}
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"no"}}]}`)
			return
		case "batch":
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"first","type":"function","function":{"name":"request_quote","arguments":"{\"productId\":\"P1\"}"}},{"id":"second","type":"function","function":{"name":"list_catalog","arguments":"{}"}}]}}]}`)
			return
		case "product":
			args["productId"] = "P2"
		case "task":
			args["taskId"] = "other"
		case "catalog":
			name = "list_catalog"
			args = map[string]string{}
		}
		raw, _ := json.Marshal(args)
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}]}}]}`, name, name, string(raw))
	}))
	t.Cleanup(srv.Close)
	return Options{Endpoint: srv.URL, Model: "fixture"}
}

func TestFunctionalBothClients(t *testing.T) {
	for _, client := range []string{"deterministic", "openai-compatible"} {
		t.Run(client, func(t *testing.T) {
			opts := Options{}
			if client != "deterministic" {
				opts = modelOptions(t, "")
			}
			w := &functionalWallet{}
			out := t.TempDir()
			report, err := functionalCases(t.Context(), w, "did:B1", out, opts)
			if err != nil || len(w.paths) != 2 || report.Rows != 4 || len(w.calls) != 8 || w.audits != 4 {
				t.Fatalf("report %+v, audit pages %d: %v", report, w.audits, err)
			}
			raw, err := os.ReadFile(filepath.Join(out, "functional.csv"))
			if err != nil || bytes.Contains(raw, []byte("private-key")) {
				t.Fatal("bad report")
			}
			rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
			if err != nil || len(rows) != 5 {
				t.Fatal("missing functional samples")
			}
			for i, row := range rows[1:] {
				product := []string{"P1", "P2"}[i%2]
				price := []string{"80000", "120000"}[i%2]
				task := w.paths[i/2]
				code := expected(product)
				expectedRow := []string{modes[i/2], product, price, "request_quote", "create_order", code, code, client}
				if strings.Join(row, ",") != strings.Join(expectedRow, ",") ||
					w.calls[2*i] != task+"/"+product+"/"+procurement.QuoteRead ||
					w.calls[2*i+1] != task+"/"+product+"/"+procurement.OrderCreate {
					t.Errorf("sample row %v for %v", row, w.calls)
				}
			}
			for _, fault := range []string{"path", "buyer", "reason"} {
				if _, err := functionalCases(t.Context(), &functionalWallet{fault: fault}, "did:B1", t.TempDir(), opts); err == nil {
					t.Errorf("accepted %s", fault)
				}
			}
			for _, fault := range []string{"committed despite refusal", "audit unavailable", "repeated cursor"} {
				t.Run(fault, func(t *testing.T) {
					out := t.TempDir()
					w := &functionalWallet{fault: fault}
					if _, err := functionalCases(t.Context(), w, "did:B1", out, opts); err == nil {
						t.Fatalf("P2 denial accepted with %s", fault)
					}
					if _, err := os.Stat(filepath.Join(out, "functional.csv")); !os.IsNotExist(err) {
						t.Fatalf("unexpected report after failed audit: %v", err)
					}
				})
			}
			other := protocol.DigestBytes([]byte("another order"))
			for fault, edit := range map[string]func(*procurement.Execution){
				"missing receipt":       func(e *procurement.Execution) { e.Order = nil },
				"missing wallet hash":   func(e *procurement.Execution) { e.SubmittedHash = "" },
				"missing decision hash": func(e *procurement.Execution) { e.RequestHash = "" },
				"missing receipt hash":  func(e *procurement.Execution) { e.Order.RequestHash = "" },
				"wrong wallet hash":     func(e *procurement.Execution) { e.SubmittedHash = other },
				"wrong decision hash":   func(e *procurement.Execution) { e.RequestHash = other },
				"wrong receipt hash":    func(e *procurement.Execution) { e.Order.RequestHash = other },
				"matching invalid hashes": func(e *procurement.Execution) {
					invalid := strings.Repeat("z", 64)
					e.SubmittedHash, e.RequestHash, e.Order.RequestHash = invalid, invalid, invalid
				},
			} {
				t.Run(fault, func(t *testing.T) {
					out := t.TempDir()
					w := &functionalWallet{editReceipt: edit}
					if _, err := functionalCases(t.Context(), w, "did:B1", out, opts); err == nil || len(w.calls) != 2 {
						t.Fatalf("expected failure at the first P1 order, got %v after %v", err, w.calls)
					}
					if _, err := os.Stat(filepath.Join(out, "functional.csv")); !os.IsNotExist(err) {
						t.Fatalf("unexpected results file after failed order: %v", err)
					}
				})
			}
		})
	}
}

func TestControlledStopAfterQuoteIsNotADenial(t *testing.T) {
	opts := modelOptions(t, "after quote")
	w := &functionalWallet{}
	_, err := functionalCases(t.Context(), w, "did:B1", t.TempDir(), opts)
	if err == nil || !strings.Contains(err.Error(), "tool calls=1") || len(w.calls) != 1 {
		t.Fatalf("incomplete purchase: %v, calls %v", err, w.calls)
	}
}

func TestControlledInputFailureNeverFallsBack(t *testing.T) {
	for _, fault := range []string{"stop", "product", "task", "catalog", "batch", "missing name", "missing endpoint"} {
		t.Run(fault, func(t *testing.T) {
			opts := modelOptions(t, fault)
			if fault == "missing name" {
				opts.Model = ""
			}
			if fault == "missing endpoint" {
				opts.Endpoint = ""
			}
			w := &functionalWallet{}
			if _, err := functionalCases(t.Context(), w, "did:B1", t.TempDir(), opts); err == nil || len(w.calls) != 0 {
				t.Fatalf("invalid test performed a purchase: %v, %v", w.calls, err)
			}
		})
	}
}
