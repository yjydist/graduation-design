package workbench

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"grad/experiments/harness"
	"grad/procurement/api"
	"grad/procurement/auth"
	"grad/procurement/domain"
)

func TestBrowserWorkflowRetainsSessionAndReadsEvidence(t *testing.T) {
	deploymentID, binarySHA256 := strings.Repeat("1", 64), strings.Repeat("2", 64)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/session/login" {
			cookie, err := r.Cookie("test_session")
			if err != nil || cookie.Value != "fixture-session" || r.Header.Get("X-CSRF-Token") != "fixture-csrf" {
				t.Errorf("%s lacks its bound session or CSRF header", r.URL.Path)
				w.WriteHeader(http.StatusForbidden)
				return
			}
		}
		var response any
		switch r.Method + " " + r.URL.Path {
		case "POST /api/session/login":
			var login map[string]string
			if err := json.NewDecoder(r.Body).Decode(&login); err != nil || login["username"] != "fixture" || login["password"] != "fixture-pass" {
				t.Error("login was not read from the setup's relative file")
			}
			http.SetCookie(w, &http.Cookie{Name: "test_session", Value: "fixture-session", Path: "/", Secure: true})
			response = auth.SessionView{DomainID: "A", Role: auth.RoleBuyer, CSRFToken: "fixture-csrf"}
		case "GET /api/build-identity":
			response = api.BuildIdentity{DeploymentID: deploymentID, Backends: map[string]string{
				"A": binarySHA256, "B": binarySHA256, "C": binarySHA256,
			}}
		case "POST /api/drafts":
			var draft Form
			if err := json.NewDecoder(r.Body).Decode(&draft); err != nil || draft.ProductID != domain.ProductP1 || draft.MaxAmountMinor != 100000 {
				t.Errorf("unexpected draft: %+v", draft)
			}
			response = domain.Draft{DraftID: "draft", Version: 3}
		case "POST /api/drafts/draft/confirm":
			var confirm struct{ Version int64 }
			if err := json.NewDecoder(r.Body).Decode(&confirm); err != nil || confirm.Version != 3 {
				t.Error("confirm did not use the version returned by draft creation")
			}
			response = domain.Run{RunID: "run", TaskID: "task"}
		case "GET /api/runs/run":
			response = Run{Run: domain.Run{RunID: "run", Status: "DECIDED"}, Traces: []Tool{{Name: "delegate_grant"}}}
		case "GET /api/runs/run/evidence":
			response = Evidence{Decisions: []Decision{{DecisionID: "decision", Action: domain.OrderCreate, Outcome: "ALLOW", Code: "ALLOW"}}}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("write fixture response: %v", err)
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	write := func(name string, raw []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	write("login.json", []byte(`{"username":"fixture","password":"fixture-pass"}`))
	setup, err := json.Marshal(Setup{Origin: server.URL, CAFile: "ca.pem", LoginFile: "login.json", DeploymentID: deploymentID, BackendSHA256: binarySHA256})
	if err != nil {
		t.Fatal(err)
	}
	write("setup.json", setup)
	client, err := Open(t.Context(), filepath.Join(dir, "setup.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	identity, err := client.VerifyIdentity(t.Context())
	if err != nil || identity.Backends["C"] != binarySHA256 {
		t.Fatalf("measured backend identity: %+v, %v", identity, err)
	}
	client.backendSHA256 = strings.Repeat("3", 64)
	identity, err = client.VerifyIdentity(t.Context())
	stage, reason := harness.FailureDiagnostic(err, "driver")
	if err == nil || stage != "workbench-identity" || !strings.Contains(reason, "pinned build") || identity.Backends["C"] != binarySHA256 {
		t.Fatalf("wrong build was not diagnosed with observed evidence: %+v, %v", identity, err)
	}
	confirmed, err := client.Submit(t.Context(), Form{ProductID: domain.ProductP1, Quantity: 1, MaxAmountMinor: 100000})
	if err != nil || confirmed.RunID != "run" || confirmed.TaskID != "task" {
		t.Fatalf("unexpected confirmation: %+v, %v", confirmed, err)
	}
	run, err := client.Wait(t.Context(), confirmed.RunID, func(run Run) bool { return run.Status == "DECIDED" })
	if err != nil || len(run.Traces) != 1 {
		t.Fatalf("missing workflow trace: %+v, %v", run, err)
	}
	evidence, err := client.Evidence(t.Context(), confirmed.RunID)
	if err != nil || len(evidence.Decisions) != 1 || evidence.Decisions[0].Outcome != "ALLOW" {
		t.Fatalf("missing order evidence: %+v, %v", evidence, err)
	}
}
