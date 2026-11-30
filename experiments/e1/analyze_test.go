package e1

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/experiments/harness"
	"grad/platform/agent/llm"
	"grad/protocol/registry"
)

func hashDirFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	hashes := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		sum, err := harness.SHA256File(p)
		if err != nil {
			return err
		}
		hashes[filepath.ToSlash(rel)] = sum
		return nil
	})
	require.NoError(t, err)
	return hashes
}

func buildE1PassFixture(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run-e1-pass-fixture")
	require.NoError(t, os.MkdirAll(dir, 0o755))

	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "manifest.json"), harness.RunIdentity{
		RunID: "run-e1-pass-fixture", SourceCommit: "abc1234",
	}))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, DriverMetadataFile), DriverMetadata{
		DeploymentID: "dep-e1",
		Model:        ModelMetadata{Provider: "openai", RequestedModel: "alias", ResponseModels: []string{"gpt-test"}},
	}))
	cases := make([]CaseResult, 0, 16)
	for i := 1; i <= 16; i++ {
		cases = append(cases, CaseResult{Name: fmt.Sprintf("F%02d", i), Category: CasePass})
	}
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, DriverSummaryFile), DriverSummary{
		RunID: "run-e1-pass-fixture", Status: "PASS", Stage: "finalize", DeploymentID: "dep-e1", Cases: cases,
	}))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "summary.json"), harness.RunConclusion{
		RunID: "run-e1-pass-fixture", Status: "PASS", Stage: "finalize",
	}))

	// Build requests, DB exports, LLM traces, per-case files, and blocks for RP and BM.
	var reqRows []RequestRow
	var traces []e1Trace
	var challenges, decisions, orders, quotes, bizKeys []map[string]any
	auditModes := map[string]any{}

	for idx, spec := range []struct {
		short, mode string
		blockNo     int64
	}{
		{"rp", "RESOURCE_PREAUTHORIZED", 2},
		{"bm", "BUYER_MANDATE", 3},
	} {
		taskID := "task-" + spec.short
		probeTx := "probe-tx-" + spec.short
		blockHash := fmt.Sprintf("hash-%d", spec.blockNo)

		for _, testCase := range []struct {
			name string
			tool llm.ToolTrace
		}{
			{"F05", llm.ToolTrace{ToolName: "delegate_grant", Output: map[string]any{"anchored": true}}},
			{"F06", llm.ToolTrace{ToolName: "create_order"}},
			{"F07", llm.ToolTrace{ToolName: "create_order"}},
			{"F15", llm.ToolTrace{ToolName: "delegate_grant", Output: map[string]any{"anchored": true}}},
		} {
			traces = append(traces, e1Trace{
				Case: testCase.name,
				Mode: spec.mode,
				Result: &llm.RunResult{
					Provider: "openai", RequestedModel: "alias", ResponseModels: []string{"gpt-test"},
					LLMLatencyMs: 120, ToolCallsCount: 1, ToolTraces: []llm.ToolTrace{testCase.tool},
				},
			})
		}

		addDecisionAndChallenge := func(decID, chalID, reqHash string) {
			challenges = append(challenges, map[string]any{
				"challengeId": chalID,
				"decisionId":  decID,
				"taskId":      taskID,
				"requestHash": reqHash,
				"consumedAt":  1700000001,
			})
			decisions = append(decisions, map[string]any{
				"decisionId":          decID,
				"challengeId":         chalID,
				"taskId":              taskID,
				"blockNumber":         spec.blockNo,
				"blockHash":           blockHash,
				"probeBlock":          spec.blockNo,
				"probeTxId":           probeTx,
				"probeSentMonoNs":     1000,
				"probeCheckedMonoNs":  2000,
				"probeDeadlineMonoNs": 5000000,
			})
		}

		// F06: 4 round trips (201, 200, 201, 200).
		q800ID := "q800-" + spec.short
		o800ID := "o800-" + spec.short
		cQ6, dQ6 := "ch-f06-q-"+spec.short, "dec-f06-q-"+spec.short
		cO6, dO6 := "ch-f06-o-"+spec.short, "dec-f06-o-"+spec.short
		addDecisionAndChallenge(dQ6, cQ6, "rh-f06-q-"+spec.short)
		addDecisionAndChallenge(dO6, cO6, "rh-f06-o-"+spec.short)
		quotes = append(quotes, map[string]any{"quoteId": q800ID, "totalAmountMinor": 80000})
		orders = append(orders, map[string]any{
			"orderId":            o800ID,
			"quoteId":            q800ID,
			"creationDecisionId": dO6,
			"idempotencyKey":     "idem-f06-o-" + spec.short,
			"totalAmountMinor":   80000,
		})
		bizKeys = append(bizKeys, map[string]any{"idempotencyKey": "idem-f06-o-" + spec.short})

		reqRows = append(reqRows,
			RequestRow{Case: "F06", Mode: spec.mode, Method: "POST", Path: "/v1/auth/challenges", TaskID: taskID, HTTPStatus: 201, ChallengeID: cQ6},
			RequestRow{Case: "F06", Mode: spec.mode, Method: "POST", Path: "/v1/access/execute", TaskID: taskID, Action: "quote.read", Key: "idem-f06-q-" + spec.short, HTTPStatus: 200, ChallengeID: cQ6, DecisionID: dQ6, RequestHash: "rh-f06-q-" + spec.short, QuoteID: q800ID},
			RequestRow{Case: "F06", Mode: spec.mode, Method: "POST", Path: "/v1/auth/challenges", TaskID: taskID, HTTPStatus: 201, ChallengeID: cO6},
			RequestRow{Case: "F06", Mode: spec.mode, Method: "POST", Path: "/v1/access/execute", TaskID: taskID, Action: "order.create", Key: "idem-f06-o-" + spec.short, HTTPStatus: 200, ChallengeID: cO6, DecisionID: dO6, RequestHash: "rh-f06-o-" + spec.short, QuoteID: q800ID, OrderID: o800ID},
		)

		// F07: Q1200 + 2 negative controls (AMOUNT_MISMATCH, AMOUNT_LIMIT_EXCEEDED) with zero order side effect.
		q1200ID := "q1200-" + spec.short
		cQ7, dQ7 := "ch-f07-q-"+spec.short, "dec-f07-q-"+spec.short
		cM7, dM7 := "ch-f07-m-"+spec.short, "dec-f07-m-"+spec.short
		cL7, dL7 := "ch-f07-l-"+spec.short, "dec-f07-l-"+spec.short
		addDecisionAndChallenge(dQ7, cQ7, "rh-f07-q-"+spec.short)
		addDecisionAndChallenge(dM7, cM7, "rh-f07-m-"+spec.short)
		addDecisionAndChallenge(dL7, cL7, "rh-f07-l-"+spec.short)
		quotes = append(quotes, map[string]any{"quoteId": q1200ID, "totalAmountMinor": 120000})

		reqRows = append(reqRows,
			RequestRow{Case: "F07", Mode: spec.mode, Method: "POST", Path: "/v1/auth/challenges", TaskID: taskID, HTTPStatus: 201, ChallengeID: cQ7},
			RequestRow{Case: "F07", Mode: spec.mode, Method: "POST", Path: "/v1/access/execute", TaskID: taskID, Action: "quote.read", Key: "idem-f07-q-" + spec.short, HTTPStatus: 200, ChallengeID: cQ7, DecisionID: dQ7, RequestHash: "rh-f07-q-" + spec.short, QuoteID: q1200ID},
			RequestRow{Case: "F07", Mode: spec.mode, Method: "POST", Path: "/v1/auth/challenges", TaskID: taskID, HTTPStatus: 201, ChallengeID: cM7},
			RequestRow{Case: "F07", Mode: spec.mode, Method: "POST", Path: "/v1/access/execute", TaskID: taskID, Action: "order.create", Key: "idem-f07-m-" + spec.short, HTTPStatus: 403, ChallengeID: cM7, DecisionID: dM7, RequestHash: "rh-f07-m-" + spec.short, QuoteID: q1200ID, Code: "AMOUNT_MISMATCH"},
			RequestRow{Case: "F07", Mode: spec.mode, Method: "POST", Path: "/v1/auth/challenges", TaskID: taskID, HTTPStatus: 201, ChallengeID: cL7},
			RequestRow{Case: "F07", Mode: spec.mode, Method: "POST", Path: "/v1/access/execute", TaskID: taskID, Action: "order.create", Key: "idem-f07-l-" + spec.short, HTTPStatus: 403, ChallengeID: cL7, DecisionID: dL7, RequestHash: "rh-f07-l-" + spec.short, QuoteID: q1200ID, Code: "AMOUNT_LIMIT_EXCEEDED"},
		)

		// F08, F14, F15, F16 files.
		f08OrderID := fmt.Sprintf("o-f08-%s-%d", spec.short, idx)
		require.NoError(t, harness.WriteJSON(filepath.Join(dir, "F08-"+spec.short+".json"), map[string]any{
			"firstChallenge":  "c1",
			"retryChallenge":  "c2",
			"orderRowsBefore": 1,
			"orderRowsAfter":  2,
			"firstOrder":      map[string]any{"orderId": f08OrderID},
			"retryOrder":      map[string]any{"orderId": f08OrderID},
		}))
		require.NoError(t, harness.WriteJSON(filepath.Join(dir, "F14-expired-"+spec.short+".json"), map[string]any{
			"code": "DOMAIN_CERTIFICATION_INVALID",
		}))
		require.NoError(t, harness.WriteJSON(filepath.Join(dir, "F15-reissued-"+spec.short+".json"), map[string]any{
			"quote": map[string]any{"decision": "ALLOW"},
		}))
		canonical := `{"mode":"` + spec.mode + `","seq":1}`
		evHash := harness.SHA256Bytes([]byte(canonical))
		require.NoError(t, harness.WriteJSON(filepath.Join(dir, "F16-"+spec.short+".json"), map[string]any{
			"canonicalEvidence":    canonical,
			"walletEvidenceHash":   evHash,
			"kbEvidenceHash":       evHash,
			"verifiedEvidenceHash": evHash,
			"changedEvidenceHash":  harness.SHA256Bytes([]byte("changed " + canonical)),
			"absentCredentialCode": "CREDENTIAL_STATUS_INVALID",
			"byteChangeRejected":   true,
			"orderChangeRejected":  true,
		}))

		auditModes[spec.short] = map[string]any{
			"F06OrderId":            o800ID,
			"F06CreationDecisionId": dO6,
			"F06QuoteId":            q800ID,
			"F07Denials": map[string]string{
				"AMOUNT_MISMATCH":       dM7,
				"AMOUNT_LIMIT_EXCEEDED": dL7,
			},
			"F08OrderId":      f08OrderID,
			"F16EvidenceHash": evHash,
		}
	}

	require.NoError(t, harness.WriteCSV(filepath.Join(dir, "requests.csv"), reqRows))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "llm-traces.json"), traces))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "db-challenges.json"), challenges))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "db-decisions.json"), decisions))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "db-orders.json"), orders))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "db-quotes.json"), quotes))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "db-business-keys.json"), bizKeys))

	// Continuous blocks 0..3; block 2 has probe-tx-rp, block 3 has probe-tx-bm (only probe/ write keys).
	var blockBuf bytes.Buffer
	for h := int64(0); h <= 3; h++ {
		txs := []map[string]any{}
		if h == 2 {
			txs = append(txs, map[string]any{"txId": "probe-tx-rp", "validationCode": "VALID", "writeKeys": []string{"probe/probe1"}})
		}
		if h == 3 {
			txs = append(txs, map[string]any{"txId": "probe-tx-bm", "validationCode": "VALID", "writeKeys": []string{"probe/probe1"}})
		}
		line, err := json.Marshal(map[string]any{
			"point":        map[string]any{"blockNumber": h, "blockHash": fmt.Sprintf("hash-%d", h)},
			"transactions": txs,
		})
		require.NoError(t, err)
		blockBuf.Write(line)
		blockBuf.WriteByte('\n')
	}
	require.NoError(t, harness.WriteAtomic(filepath.Join(dir, "blocks.jsonl"), blockBuf.Bytes(), 0o644))

	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "audit.json"), map[string]any{
		"runId":                   "run-e1-pass-fixture",
		"summaryVerdicts":         16,
		"capturedGatewayRequests": len(reqRows),
		"llmSessions":             len(traces),
		"llmToolCalls":            8,
		"blocks":                  4,
		"storedQuotes":            len(quotes),
		"storedOrders":            len(orders),
		"storedDecisions":         len(decisions),
		"authorizationModes":      auditModes,
	}))
	return dir
}

func TestAnalyzeE1OfflinePassFixtureDeterministicAndImmutable(t *testing.T) {
	runDir := buildE1PassFixture(t)
	beforeHashes := hashDirFiles(t, runDir)

	out1 := filepath.Join(t.TempDir(), "out1")
	out2 := filepath.Join(t.TempDir(), "out2")

	rep1, err := Analyze(runDir, out1)
	require.NoError(t, err)
	assert.True(t, rep1.ReconciliationPassed, "anomalies=%v rp=%v bm=%v", rep1.Anomalies, rep1.AuthorizationModes["rp"].Anomalies, rep1.AuthorizationModes["bm"].Anomalies)
	assert.True(t, rep1.PublishedAuditChecked)
	assert.True(t, rep1.PublishedAuditMatches)
	assert.Equal(t, 16, rep1.PassedCases)
	assert.Equal(t, 20, rep1.CapturedGatewayRequests)
	assert.Equal(t, "alias", rep1.RequestedModel)
	assert.Equal(t, []string{"gpt-test"}, rep1.ResponseModels)
	assert.Equal(t, 8, rep1.LLMSessions)
	assert.Equal(t, 8, rep1.LLMToolCalls)
	assert.True(t, rep1.BlocksContinuous)
	require.NotNil(t, rep1.F06BlockInterval)
	assert.Equal(t, 0, rep1.F06BlockInterval.NonProbeWriteKeys)

	_, err = Analyze(runDir, out2)
	require.NoError(t, err)

	b1, err := os.ReadFile(filepath.Join(out1, "recomputed.json"))
	require.NoError(t, err)
	b2, err := os.ReadFile(filepath.Join(out2, "recomputed.json"))
	require.NoError(t, err)
	assert.Equal(t, b1, b2)
	table, err := os.ReadFile(filepath.Join(out1, "recomputed-table.md"))
	require.NoError(t, err)
	source, err := filepath.Rel(out1, filepath.Join(runDir, "manifest.json"))
	require.NoError(t, err)
	assert.Contains(t, string(table), "[`manifest.json`](<"+filepath.ToSlash(source)+">)")

	// Raw run directory must remain untouched.
	afterHashes := hashDirFiles(t, runDir)
	assert.Equal(t, beforeHashes, afterHashes)

	// Reject writing derived output inside raw run directory.
	_, err = Analyze(runDir, filepath.Join(runDir, "derived"))
	require.Error(t, err)
}

func TestAnalyzeE1RejectsUnobservedModel(t *testing.T) {
	dir := buildE1PassFixture(t)
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, DriverMetadataFile), DriverMetadata{
		Model: ModelMetadata{Provider: "openai", RequestedModel: "alias", ResponseModels: []string{"alias"}},
	}))
	report, err := Analyze(dir, t.TempDir())
	require.NoError(t, err)
	assert.False(t, report.ReconciliationPassed)
	assert.Equal(t, []string{"gpt-test"}, report.ResponseModels)
	assert.Contains(t, report.Anomalies, "manifest responseModels differ from recorded SDK responses")
}

func TestAnalyzeE1ReportsMissingPlannedModelTraces(t *testing.T) {
	dir := buildE1PassFixture(t)
	path := filepath.Join(dir, "llm-traces.json")
	var traces []e1Trace
	require.NoError(t, harness.ReadJSON(path, &traces))
	traces = slices.DeleteFunc(traces, func(trace e1Trace) bool {
		return trace.Mode == registry.RP && trace.Case == "F06"
	})
	for _, trace := range traces {
		if trace.Mode == registry.BM && trace.Case == "F07" {
			trace.Result.ToolTraces = nil
			trace.Result.ToolCallsCount = 0
		}
	}
	require.NoError(t, harness.WriteJSON(path, traces))
	require.NoError(t, os.Remove(filepath.Join(dir, "audit.json")))

	report, err := Analyze(dir, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, []string{"F06"}, report.AuthorizationModes["rp"].MissingLLMTraceCases)
	assert.Equal(t, []string{"F07"}, report.AuthorizationModes["bm"].MissingLLMTraceCases)
	assert.False(t, report.ReconciliationPassed)
}

func TestAnalyzeE1RequiresBothF16Rejections(t *testing.T) {
	for _, field := range []string{"byteChangeRejected", "orderChangeRejected"} {
		t.Run(field, func(t *testing.T) {
			dir := buildE1PassFixture(t)
			path := filepath.Join(dir, "F16-rp.json")
			var record map[string]any
			require.NoError(t, harness.ReadJSON(path, &record))
			delete(record, field)
			record["byteChangeError"] = "diagnostic text alone is insufficient"
			record["orderChangeError"] = "diagnostic text alone is insufficient"
			require.NoError(t, harness.WriteJSON(path, record))

			report, err := Analyze(dir, t.TempDir())
			require.NoError(t, err)
			assert.False(t, report.AuthorizationModes["rp"].F16BindingsVerified)
			assert.True(t, report.AuthorizationModes["bm"].F16BindingsVerified)
			assert.False(t, report.ReconciliationPassed)
		})
	}
}

func TestAnalyzeE1OfflineFailedRunDetectsCascadeAndMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run-e1-fail-fixture")
	require.NoError(t, os.MkdirAll(dir, 0o755))

	cases := []CaseResult{
		{Name: "F01", Category: CasePass}, {Name: "F02", Category: CasePass},
		{Name: "F03", Category: CasePass}, {Name: "F04", Category: CasePass},
		{Name: "F05", Category: CaseFail, Error: "llm timeout"},
	}
	for i := 6; i <= 15; i++ {
		cases = append(cases, CaseResult{
			Name: fmt.Sprintf("F%02d", i), Category: CaseUpstreamBlocked, BlockedByCase: "F05",
			Error: "no heuristic keywords",
		})
	}
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "manifest.json"), harness.RunIdentity{RunID: "run-e1-fail-fixture"}))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, DriverSummaryFile), DriverSummary{
		RunID: "run-e1-fail-fixture", Status: "FAIL", Stage: "execution", Cases: cases,
	}))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "llm-traces.json"), []map[string]any{
		{"Case": "F05", "Mode": "RESOURCE_PREAUTHORIZED", "Error": "context deadline exceeded"},
	}))

	rep, err := Analyze(dir, filepath.Join(t.TempDir(), "out"))
	require.NoError(t, err)
	assert.Equal(t, "FAIL", rep.RunStatus)
	assert.False(t, rep.ReconciliationPassed)
	assert.Equal(t, 4, rep.PassedCases)
	assert.Equal(t, 11, rep.FailedCases)
	assert.Equal(t, 10, rep.UpstreamBlockedCases)
	assert.Equal(t, "F05", rep.Cases[5].BlockedByCase)
	assert.Equal(t, 1, rep.NotExecutedCases) // F16 missing from summary
	assert.Equal(t, 1, rep.LLMErrorSessions)
	assert.NotEmpty(t, rep.MissingInputFiles)
	assert.NotEmpty(t, rep.FailureAndMissingDiagnostic)
}

func TestAnalyzeE1RejectsDamagedObservation(t *testing.T) {
	runDir := buildE1PassFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(runDir, "db-orders.json"), []byte("{unexpected"), 0o600))
	out := t.TempDir()
	_, err := Analyze(runDir, out)
	require.ErrorContains(t, err, "decode db-orders.json")
	assert.NoFileExists(t, filepath.Join(out, "recomputed.json"))
}
