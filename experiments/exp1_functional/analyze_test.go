package exp1functional

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/experiments/harness"
	"grad/experiments/harness/workbench"
	"grad/experiments/runner"
	"grad/procurement/domain"
	"grad/procurement/seed"
	"grad/protocol/registry"
)

func TestAnalyzeRequiresPlannedCasesAndWorkflows(t *testing.T) {
	raw := t.TempDir()
	write := func(file string, value any) {
		t.Helper()
		require.NoError(t, harness.WriteJSON(filepath.Join(raw, file), value))
	}
	write("manifest.json", runner.Manifest{RunID: "sample", Experiment: "Exp-1"})
	write("summary.json", harness.RunConclusion{RunID: "sample", Status: "PASS"})
	doc := runner.Case{ID: documentCaseID, Status: runner.Pass}
	write(runner.CasesFile, []runner.Case{doc})
	output := t.TempDir()
	_, err := runner.Analyze("Exp-1", raw, output, Analyze)
	require.ErrorContains(t, err, "missing case record")
	require.NoFileExists(t, filepath.Join(output, "summary.json"))

	cases := []runner.Case{doc}
	for _, c := range procurementCases {
		cases = append(cases, runner.Case{ID: c.id(), Status: runner.Pass})
	}
	write(runner.CasesFile, cases)
	_, err = runner.Analyze("Exp-1", raw, output, Analyze)
	require.ErrorContains(t, err, "missing workflow record")
	require.NoFileExists(t, filepath.Join(output, "summary.json"))

	write("summary.json", harness.RunConclusion{RunID: "sample", Status: "FAILED", Stage: "procurement", Diagnostic: "incomplete"})
	write(runner.CasesFile, []runner.Case{doc})
	_, err = runner.Analyze("Exp-1", raw, output, Analyze)
	require.NoError(t, err)
	rows, err := harness.ReadCSV[SummaryRow](filepath.Join(output, "workflows.csv"))
	require.NoError(t, err)
	require.Len(t, rows, 5)
	for i, c := range procurementCases {
		require.Equal(t, c.id(), rows[i].ID)
		require.Equal(t, runner.UpstreamBlocked, rows[i].Status)
		require.Contains(t, rows[i].MissingObservation, "workflows.json")
	}
}

func TestWorkflowEvidenceBindsModelsAndOrderEffects(t *testing.T) {
	allow := WorkflowRecord{
		ID: "RESOURCE_PREAUTH-80000", Mode: registry.ModeResourcePreauth, RunID: "run", TaskID: "task", Status: "DECIDED",
		QuoteCount: 1, OrderCount: 1, OrderDecisions: 1, AmountMinor: 80000, QuoteAmountMinor: 80000, OrderAmountMinor: 80000,
		OrderDecision: "ALLOW", OrderOutcome: "ALLOW", DecisionID: "decision", Tools: []workbench.Tool{
			{Name: "delegate_grant", DomainID: "A", SubjectDID: seed.SubjectA1},
			{Name: "request_quote", DomainID: "B", SubjectDID: seed.SubjectB1},
			{Name: "create_order", DomainID: "B", SubjectDID: seed.SubjectB1},
		},
		Models: []ModelObservation{
			{Role: "a1", RunID: "run", Provider: "provider", RequestedModel: "requested", ResponseModels: []string{"reported"}},
			{Role: "b1", RunID: "run", Provider: "provider", RequestedModel: "requested", ResponseModels: []string{"reported"}},
		},
	}
	for i := range allow.Tools {
		allow.Tools[i].Output.Code = "OK"
	}
	if !allow.matches() {
		t.Fatal("allowed workflow was not recognized")
	}
	missing := allow
	missing.Tools = missing.Tools[:1]
	if missing.matches() {
		t.Fatal("evidence without worker B traces passed")
	}
	deny := allow
	deny.Tools = slices.Clone(allow.Tools)
	deny.Tools[2].Output.Code = domain.CodeAmountLimit
	deny.Tools[2].Error = true
	deny.ID, deny.Status = "RESOURCE_PREAUTH-120000", "GATEWAY_DENIED"
	deny.AmountMinor, deny.QuoteAmountMinor = 120000, 120000
	deny.OrderDecision, deny.OrderOutcome = domain.CodeAmountLimit, "DENY"
	deny.OrderCount, deny.OrderAmountMinor = 0, 0
	if !deny.matches() {
		t.Fatal("amount rejection with no order was not recognized")
	}
	deny.OrderCount = 1
	if deny.matches() {
		t.Fatal("amount rejection created an order")
	}
	allow.Models[1].RunID = "other-run"
	if allow.matches() {
		t.Fatal("evidence accepted model output for a different run")
	}
}

func TestAnalyzeRejectsMissingPinnedWorkbenchIdentity(t *testing.T) {
	raw := t.TempDir()
	write := func(file string, value any) {
		t.Helper()
		require.NoError(t, harness.WriteJSON(filepath.Join(raw, file), value))
	}
	write("manifest.json", runner.Manifest{RunID: "pin-check", Experiment: "Exp-1"})
	write("summary.json", harness.RunConclusion{RunID: "pin-check", Status: "PASS"})
	cases := []runner.Case{{ID: documentCaseID, Status: runner.Pass}}
	for _, c := range procurementCases {
		cases = append(cases, runner.Case{ID: c.id(), Status: runner.Pass})
	}
	write(runner.CasesFile, cases)
	write("driver-metadata.json", driverMetadata{
		Mode:         "grad-agent/streamable-http",
		BinarySHA256: registry.Digest([]byte("agent-bin")),
		Sources: []modelSource{
			{Role: "a1", Provider: "openai", Endpoint: "https://model.example/v1", RequestedModel: "m1"},
			{Role: "b1", Provider: "openai", Endpoint: "https://model.example/v1", RequestedModel: "m1"},
		},
	})
	output := t.TempDir()
	_, err := runner.Analyze("Exp-1", raw, output, Analyze)
	require.ErrorContains(t, err, "matching build identity")
}
