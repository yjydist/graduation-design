package e1

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"grad/experiments/harness"
	domgw "grad/platform/core/domain/gateway"
	"grad/protocol"
	"grad/protocol/registry"
)

const AnalysisVersion = "e1-analyzer/v3"

type E1ModeReconciliation struct {
	Mode                   string            `json:"mode"`
	LLMTraceCases          []string          `json:"llmTraceCases"`
	MissingLLMTraceCases   []string          `json:"missingLlmTraceCases,omitempty"`
	LLMTraceModelMatch     bool              `json:"llmTraceModelMatch"`
	F05DelegationAnchored  bool              `json:"f05DelegationAnchored"`
	F15DelegationAnchored  bool              `json:"f15DelegationAnchored"`
	F06HTTPRoundTrips      int               `json:"f06HttpRoundTrips"`
	F06QuoteID             string            `json:"f06QuoteId,omitempty"`
	F06OrderID             string            `json:"f06OrderId,omitempty"`
	F06CreationDecisionID  string            `json:"f06CreationDecisionId,omitempty"`
	F06ChallengeIDs        []string          `json:"f06ChallengeIds,omitempty"`
	F06QuoteAmountMinor    int64             `json:"f06QuoteAmountMinor"`
	F06OrderAmountMinor    int64             `json:"f06OrderAmountMinor"`
	F06PrimaryDBMatched    bool              `json:"f06PrimaryDbMatched"`
	F07QuoteAmountMinor    int64             `json:"f07QuoteAmountMinor"`
	F07Denials             map[string]string `json:"f07Denials,omitempty"`
	F07ZeroOrderSideEffect bool              `json:"f07ZeroOrderSideEffect"`
	F08OrderID             string            `json:"f08OrderId,omitempty"`
	F08RetryReusedOrder    bool              `json:"f08RetryReusedOrder"`
	F14ExpiredDenied       bool              `json:"f14ExpiredDenied"`
	F15ReissuedAllowed     bool              `json:"f15ReissuedAllowed"`
	F16EvidenceHash        string            `json:"f16EvidenceHash,omitempty"`
	F16BindingsVerified    bool              `json:"f16BindingsVerified"`
	ProbeAndBlockChecked   int               `json:"probeAndBlockChecked"`
	Anomalies              []string          `json:"anomalies,omitempty"`
}

type E1BlockInterval struct {
	FirstExclusive    int64 `json:"firstExclusive"`
	LastInclusive     int64 `json:"lastInclusive"`
	NonProbeWriteKeys int   `json:"nonProbeWriteKeys"`
}

type E1RecomputedReport struct {
	AnalysisVersion             string                           `json:"analysisVersion"`
	Experiment                  string                           `json:"experiment"`
	SourceRunID                 string                           `json:"sourceRunId"`
	SourceRunDir                string                           `json:"sourceRunDir"`
	RunStatus                   string                           `json:"runStatus"`
	RunStage                    string                           `json:"runStage,omitempty"`
	RunError                    string                           `json:"runError,omitempty"`
	SourceCommit                string                           `json:"sourceCommit,omitempty"`
	DeploymentID                string                           `json:"deploymentId,omitempty"`
	ModelProvider               string                           `json:"modelProvider,omitempty"`
	RequestedModel              string                           `json:"requestedModel,omitempty"`
	ResponseModels              []string                         `json:"responseModels,omitempty"`
	InputFilesSHA256            map[string]string                `json:"inputFilesSha256"`
	MissingInputFiles           []string                         `json:"missingInputFiles,omitempty"`
	SummaryVerdicts             int                              `json:"summaryVerdicts"`
	PassedCases                 int                              `json:"passedCases"`
	FailedCases                 int                              `json:"failedCases"`
	UpstreamBlockedCases        int                              `json:"upstreamBlockedCases"`
	NotExecutedCases            int                              `json:"notExecutedCases"`
	Cases                       []CaseResult                     `json:"cases"`
	CapturedGatewayRequests     int                              `json:"capturedGatewayRequests"`
	LLMSessions                 int                              `json:"llmSessions"`
	LLMToolCalls                int                              `json:"llmToolCalls"`
	LLMErrorSessions            int                              `json:"llmErrorSessions"`
	Blocks                      int                              `json:"blocks"`
	BlocksContinuous            bool                             `json:"blocksContinuous"`
	StoredQuotes                int                              `json:"storedQuotes"`
	StoredOrders                int                              `json:"storedOrders"`
	StoredDecisions             int                              `json:"storedDecisions"`
	StoredChallenges            int                              `json:"storedChallenges"`
	StoredBusinessKeys          int                              `json:"storedBusinessKeys"`
	AuthorizationModes          map[string]*E1ModeReconciliation `json:"authorizationModes"`
	F06BlockInterval            *E1BlockInterval                 `json:"f06BlockIntervalAfterFirstDecision,omitempty"`
	PublishedAuditChecked       bool                             `json:"publishedAuditChecked"`
	PublishedAuditMatches       bool                             `json:"publishedAuditMatches"`
	PublishedAuditMismatches    []string                         `json:"publishedAuditMismatches,omitempty"`
	ReconciliationPassed        bool                             `json:"reconciliationPassed"`
	Anomalies                   []string                         `json:"anomalies,omitempty"`
	FailureAndMissingDiagnostic []string                         `json:"failureAndMissingDiagnostic,omitempty"`
}

func Analyze(runDir, outDir string) (*E1RecomputedReport, error) {
	inputs, absOut, err := harness.OpenAnalysis(runDir, outDir)
	if err != nil {
		return nil, err
	}
	rep := &E1RecomputedReport{
		AnalysisVersion:    AnalysisVersion,
		Experiment:         "E1",
		SourceRunID:        filepath.Base(runDir),
		SourceRunDir:       filepath.ToSlash(runDir),
		InputFilesSHA256:   inputs.Hashes,
		AuthorizationModes: map[string]*E1ModeReconciliation{},
	}

	var manifest harness.RunIdentity
	if _, err := inputs.JSON("manifest.json", &manifest); err != nil {
		return nil, err
	}
	if manifest.RunID != "" {
		rep.SourceRunID = manifest.RunID
	}
	rep.SourceCommit = manifest.SourceCommit

	var driverMetadata DriverMetadata
	if _, err := inputs.JSON(DriverMetadataFile, &driverMetadata); err != nil {
		return nil, err
	}
	rep.DeploymentID = driverMetadata.DeploymentID
	rep.ModelProvider = driverMetadata.Model.Provider
	rep.RequestedModel = driverMetadata.Model.RequestedModel

	var final harness.RunConclusion
	finalRecorded, err := inputs.JSON("summary.json", &final)
	if err != nil {
		return nil, err
	}
	var driver DriverSummary
	driverRecorded, err := inputs.JSON(DriverSummaryFile, &driver)
	if err != nil {
		return nil, err
	}
	if finalRecorded {
		rep.RunStatus, rep.RunStage, rep.RunError = final.Status, final.Stage, final.Diagnostic
		if final.RunID != "" {
			rep.SourceRunID = final.RunID
		}
	} else if driverRecorded {
		rep.RunStatus, rep.RunStage = driver.Status, driver.Stage
	} else {
		rep.RunStatus = "MISSING_SUMMARY"
		rep.FailureAndMissingDiagnostic = append(rep.FailureAndMissingDiagnostic, "summary.json is absent")
	}
	if rep.RunError == "" {
		rep.RunError = driver.Error
	}
	if rep.DeploymentID == "" {
		rep.DeploymentID = driver.DeploymentID
	}
	if err := reconcileCases(rep, driver.Cases, final.MissingItems); err != nil {
		return nil, err
	}

	reqRows, err := harness.ReadAnalysisCSV[RequestRow](inputs, "requests.csv")
	if err != nil {
		return nil, err
	}
	rep.CapturedGatewayRequests = len(reqRows)

	var traces []e1Trace
	if _, err := inputs.JSON("llm-traces.json", &traces); err != nil {
		return nil, err
	}
	rep.LLMSessions = len(traces)
	for _, tr := range traces {
		if tr.Error != "" {
			rep.LLMErrorSessions++
		}
		if tr.Result != nil {
			rep.LLMToolCalls += tr.Result.ToolCallsCount
			rep.ResponseModels = append(rep.ResponseModels, tr.Result.ResponseModels...)
		}
	}

	slices.Sort(rep.ResponseModels)
	rep.ResponseModels = slices.Compact(rep.ResponseModels)
	slices.Sort(driverMetadata.Model.ResponseModels)
	if !slices.Equal(rep.ResponseModels, driverMetadata.Model.ResponseModels) {
		rep.Anomalies = append(rep.Anomalies, "manifest responseModels differ from recorded SDK responses")
	}

	var evidence domgw.TaskObservation
	for _, input := range []struct {
		name        string
		destination any
	}{
		{"db-challenges.json", &evidence.Challenges}, {"db-decisions.json", &evidence.Decisions},
		{"db-orders.json", &evidence.Orders}, {"db-quotes.json", &evidence.Quotes},
		{"db-business-keys.json", &evidence.BusinessKeys},
	} {
		if _, err := inputs.JSON(input.name, input.destination); err != nil {
			return nil, err
		}
	}
	challenges := map[string]domgw.ChallengeObservation{}
	for _, item := range evidence.Challenges {
		challenges[item.ChallengeID] = item
	}
	decisions := map[string]domgw.DecisionRecord{}
	for _, item := range evidence.Decisions {
		decisions[item.DecisionID] = item
	}
	orders := map[string]domgw.CommittedOrder{}
	orderByKey := map[string]bool{}
	for _, item := range evidence.Orders {
		orders[item.OrderID] = item
		orderByKey[item.IdempotencyKey] = true
	}
	quotes := map[string]domgw.QuotePayload{}
	for _, item := range evidence.Quotes {
		quotes[item.QuoteID] = item
	}
	keyRowsByKey := map[string]bool{}
	for _, item := range evidence.BusinessKeys {
		keyRowsByKey[item.IdempotencyKey] = true
	}
	rep.StoredChallenges, rep.StoredDecisions = len(challenges), len(decisions)
	rep.StoredOrders, rep.StoredQuotes, rep.StoredBusinessKeys = len(orders), len(quotes), len(evidence.BusinessKeys)

	type transactionPosition struct {
		height int64
		code   string
	}
	blocks := map[int64]blockEvidence{}
	txIndex := map[string]transactionPosition{}
	rawBlocks, err := inputs.Read("blocks.jsonl")
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(strings.NewReader(string(rawBlocks)))
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for line := 1; scanner.Scan(); line++ {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var block blockEvidence
		if err := json.Unmarshal([]byte(raw), &block); err != nil {
			return nil, fmt.Errorf("decode blocks.jsonl line %d: %w", line, err)
		}
		height := int64(block.Point.Number)
		if _, exists := blocks[height]; exists {
			return nil, fmt.Errorf("blocks.jsonl line %d repeats block %d", line, height)
		}
		blocks[height] = block
		for _, tx := range block.Transactions {
			txIndex[tx.TxID] = transactionPosition{height: height, code: tx.ValidationCode}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read blocks.jsonl: %w", err)
	}
	rep.Blocks = len(blocks)
	if len(blocks) > 0 {
		continuous := true
		for h := int64(0); h < int64(len(blocks)); h++ {
			if _, exists := blocks[h]; !exists {
				continuous = false
				break
			}
		}
		rep.BlocksContinuous = continuous
	}

	// 7. Reconcile RP and BM modes
	for _, spec := range []struct {
		short, mode string
	}{{"rp", registry.RP}, {"bm", registry.BM}} {
		mr := &E1ModeReconciliation{
			Mode:       spec.mode,
			F07Denials: map[string]string{},
		}
		rep.AuthorizationModes[spec.short] = mr

		modelMatch := true
		seenTraceCases := map[string]bool{}
		casesWithToolTraces := map[string]bool{}
		for _, tr := range traces {
			if tr.Mode != spec.mode {
				continue
			}
			seenTraceCases[tr.Case] = true
			if tr.Result == nil || tr.Error != "" {
				modelMatch = false
				continue
			}
			if len(tr.Result.ToolTraces) > 0 {
				casesWithToolTraces[tr.Case] = true
			}
			if rep.RequestedModel == "" || tr.Result.RequestedModel != rep.RequestedModel || len(tr.Result.ResponseModels) == 0 {
				modelMatch = false
			}
			for _, model := range tr.Result.ResponseModels {
				if model == "" || !slices.Contains(driverMetadata.Model.ResponseModels, model) {
					modelMatch = false
				}
			}
			if rep.ModelProvider != "" && tr.Result.Provider != rep.ModelProvider {
				modelMatch = false
			}
			if tr.Result.LLMLatencyMs <= 0 {
				modelMatch = false
			}
			for _, tt := range tr.Result.ToolTraces {
				if tt.ToolName == "delegate_grant" && !tt.IsError {
					if anchored, _ := tt.Output["anchored"].(bool); anchored {
						if tr.Case == "F05" {
							mr.F05DelegationAnchored = true
						}
						if tr.Case == "F15" {
							mr.F15DelegationAnchored = true
						}
					}
				}
			}
		}
		for c := range seenTraceCases {
			mr.LLMTraceCases = append(mr.LLMTraceCases, c)
		}
		slices.Sort(mr.LLMTraceCases)
		for _, plannedCase := range ModelDrivenCases() {
			if !casesWithToolTraces[plannedCase] {
				mr.MissingLLMTraceCases = append(mr.MissingLLMTraceCases, plannedCase)
			}
		}
		mr.LLMTraceModelMatch = len(mr.MissingLLMTraceCases) == 0 && modelMatch

		// F06 positive loop
		var f06Rows []RequestRow
		for _, r := range reqRows {
			if r.Case == "F06" && r.Mode == spec.mode {
				f06Rows = append(f06Rows, r)
			}
		}
		mr.F06HTTPRoundTrips = len(f06Rows)
		var f06QuoteReq, f06OrderReq *RequestRow
		if len(f06Rows) == 4 &&
			f06Rows[0].HTTPStatus == http.StatusCreated && f06Rows[1].HTTPStatus == http.StatusOK &&
			f06Rows[2].HTTPStatus == http.StatusCreated && f06Rows[3].HTTPStatus == http.StatusOK {
			f06QuoteReq, f06OrderReq = &f06Rows[1], &f06Rows[3]
			mr.F06QuoteID = f06QuoteReq.QuoteID
			mr.F06OrderID = f06OrderReq.OrderID
			mr.F06CreationDecisionID = f06OrderReq.DecisionID
			mr.F06ChallengeIDs = []string{f06QuoteReq.ChallengeID, f06OrderReq.ChallengeID}
			qRow := quotes[mr.F06QuoteID]
			oRow := orders[mr.F06OrderID]
			mr.F06QuoteAmountMinor = qRow.TotalAmountMinor
			mr.F06OrderAmountMinor = oRow.TotalAmountMinor
			mr.F06PrimaryDBMatched = f06QuoteReq.QuoteID != "" &&
				f06QuoteReq.QuoteID == f06OrderReq.QuoteID &&
				mr.F06QuoteAmountMinor == domgw.DefaultProductPriceMinor &&
				mr.F06OrderAmountMinor == domgw.DefaultProductPriceMinor &&
				oRow.CreationDecisionID == f06OrderReq.DecisionID &&
				oRow.QuoteID == f06QuoteReq.QuoteID
			if !mr.F06PrimaryDBMatched {
				mr.Anomalies = append(mr.Anomalies, "F06 primary DB quote/order mismatch")
			}
		} else {
			mr.Anomalies = append(mr.Anomalies, fmt.Sprintf("F06 expected 4 round trips (201/200/201/200), observed %d", len(f06Rows)))
		}

		// F07 negative controls
		var f07Rows []RequestRow
		for _, r := range reqRows {
			if r.Case == "F07" && r.Mode == spec.mode {
				f07Rows = append(f07Rows, r)
			}
		}
		var f07QuoteReq *RequestRow
		var f07NegReqs []RequestRow
		zeroSideEffect := true
		if len(f07Rows) >= 6 && f07Rows[1].HTTPStatus == http.StatusOK {
			f07QuoteReq = &f07Rows[1]
			mr.F07QuoteAmountMinor = quotes[f07QuoteReq.QuoteID].TotalAmountMinor
			for _, r := range f07Rows {
				if r.Action == protocol.ActionOrderCreate {
					f07NegReqs = append(f07NegReqs, r)
					if r.Code != "" {
						mr.F07Denials[r.Code] = r.DecisionID
					}
					if r.OrderID != "" || orderByKey[r.Key] || keyRowsByKey[r.Key] {
						zeroSideEffect = false
					}
				}
			}
			if mr.F07Denials[protocol.ErrCodeAmountMismatch] == "" || mr.F07Denials[protocol.ErrCodeAmountLimitExceeded] == "" || mr.F07QuoteAmountMinor != domgw.SecondaryProductPriceMinor {
				mr.Anomalies = append(mr.Anomalies, "F07 missing Q1200 or required negative control denials")
			}
			mr.F07ZeroOrderSideEffect = zeroSideEffect && len(f07NegReqs) >= 2
		} else {
			mr.F07ZeroOrderSideEffect = false
			mr.Anomalies = append(mr.Anomalies, fmt.Sprintf("F07 incomplete: observed %d requests", len(f07Rows)))
		}

		// Cross-check decisions -> challenges -> blocks -> probes for F06/F07
		checkReqs := make([]RequestRow, 0, 5)
		for _, r := range []*RequestRow{f06QuoteReq, f06OrderReq, f07QuoteReq} {
			if r != nil {
				checkReqs = append(checkReqs, *r)
			}
		}
		checkReqs = append(checkReqs, f07NegReqs...)
		for _, r := range checkReqs {
			dec := decisions[r.DecisionID]
			chal := challenges[r.ChallengeID]
			if dec.DecisionID == "" || dec.FabricCheckpoint == nil || dec.ProbeCheckedMonoNs == nil || chal.ChallengeID == "" || chal.DecisionID == nil {
				mr.Anomalies = append(mr.Anomalies, fmt.Sprintf("%s missing decision or challenge row for %s", r.Case, r.DecisionID))
				continue
			}
			blockNo := dec.BlockNumber
			probeBlock := dec.ProbeBlock
			probeTx := dec.ProbeTxID
			sentMono := dec.ProbeSentMonoNs
			checkedMono := *dec.ProbeCheckedMonoNs
			deadlineMono := dec.ProbeDeadlineMonoNs
			bl, blOK := blocks[blockNo]
			txInfo, txOK := txIndex[probeTx]
			ok := dec.ChallengeID == chal.ChallengeID &&
				*chal.DecisionID == dec.DecisionID &&
				chal.ConsumedAt != nil &&
				dec.TaskID == chal.TaskID &&
				dec.TaskID == r.TaskID &&
				r.RequestHash == chal.RequestHash &&
				blOK && bl.Point.Hash == dec.BlockHash &&
				txOK && txInfo.height == probeBlock && txInfo.code == "VALID" &&
				sentMono <= checkedMono && checkedMono < deadlineMono
			if ok {
				mr.ProbeAndBlockChecked++
			} else {
				mr.Anomalies = append(mr.Anomalies, fmt.Sprintf("%s decision %s failed challenge/block/probe cross-check", r.Case, r.DecisionID))
			}
		}

		var retry retryEvidence
		recorded, err := inputs.JSON("F08-"+spec.short+".json", &retry)
		if err != nil {
			return nil, err
		}
		if recorded && retry.FirstOrder != nil && retry.RetryOrder != nil {
			mr.F08OrderID = retry.FirstOrder.OrderID
			mr.F08RetryReusedOrder = retry.FirstChallenge != "" && retry.RetryChallenge != "" &&
				retry.FirstChallenge != retry.RetryChallenge &&
				retry.FirstOrder.OrderID != "" && retry.FirstOrder.OrderID == retry.RetryOrder.OrderID &&
				retry.OrderRowsAfter-retry.OrderRowsBefore == 1
		}

		var expired expiryEvidence
		if _, err := inputs.JSON("F14-expired-"+spec.short+".json", &expired); err != nil {
			return nil, err
		}
		mr.F14ExpiredDenied = isDomainExpiry(expired.Code)

		var reissued reissuedEvidence
		if _, err := inputs.JSON("F15-reissued-"+spec.short+".json", &reissued); err != nil {
			return nil, err
		}
		mr.F15ReissuedAllowed = reissued.Quote.Decision == domgw.DecisionAllow

		var binding bindingEvidence
		if _, err := inputs.JSON("F16-"+spec.short+".json", &binding); err != nil {
			return nil, err
		}
		mr.F16EvidenceHash = binding.KBEvidenceHash
		mr.F16BindingsVerified = binding.bindingsVerified()
		if !mr.F16BindingsVerified {
			mr.Anomalies = append(mr.Anomalies, "F16 evidence bindings or negative controls are incomplete or inconsistent")
		}
	}

	// 8. Check no business on-chain writes in F06 block interval
	var f06Blocks []int64
	for _, r := range reqRows {
		if r.Case == "F06" && r.DecisionID != "" {
			if dec := decisions[r.DecisionID]; dec.FabricCheckpoint != nil {
				f06Blocks = append(f06Blocks, dec.BlockNumber)
			}
		}
	}
	if len(f06Blocks) >= 2 {
		slices.Sort(f06Blocks)
		first, last := f06Blocks[0], f06Blocks[len(f06Blocks)-1]
		nonProbe := 0
		for h := first + 1; h <= last; h++ {
			for _, tx := range blocks[h].Transactions {
				if tx.ValidationCode != "VALID" {
					continue
				}
				for _, k := range tx.WriteKeys {
					if !strings.HasPrefix(k, "probe/") {
						nonProbe++
					}
				}
			}
		}
		rep.F06BlockInterval = &E1BlockInterval{
			FirstExclusive:    first,
			LastInclusive:     last,
			NonProbeWriteKeys: nonProbe,
		}
		if nonProbe != 0 {
			rep.Anomalies = append(rep.Anomalies, fmt.Sprintf("F06 interval (%d,%d] had %d non-probe on-chain writes", first, last, nonProbe))
		}
	}

	// 9. Cross-check against published audit.json if present
	var pub struct {
		RunID                   string `json:"runId"`
		SummaryVerdicts         int    `json:"summaryVerdicts"`
		CapturedGatewayRequests int    `json:"capturedGatewayRequests"`
		LLMSessions             int    `json:"llmSessions"`
		LLMToolCalls            int    `json:"llmToolCalls"`
		Blocks                  int    `json:"blocks"`
		StoredQuotes            int    `json:"storedQuotes"`
		StoredOrders            int    `json:"storedOrders"`
		StoredDecisions         int    `json:"storedDecisions"`
		AuthorizationModes      map[string]struct {
			F06OrderID            string            `json:"F06OrderId"`
			F06CreationDecisionID string            `json:"F06CreationDecisionId"`
			F06QuoteID            string            `json:"F06QuoteId"`
			F07Denials            map[string]string `json:"F07Denials"`
			F08OrderID            string            `json:"F08OrderId"`
			F16EvidenceHash       string            `json:"F16EvidenceHash"`
		} `json:"authorizationModes"`
	}
	recorded, err := inputs.JSON("audit.json", &pub)
	if err != nil {
		return nil, err
	}
	if recorded {
		rep.PublishedAuditChecked = true
		var mismatches []string
		cmpInt := func(label string, got, want int) {
			if got != want {
				mismatches = append(mismatches, fmt.Sprintf("%s: got %d want %d", label, got, want))
			}
		}
		cmpInt("summaryVerdicts", rep.SummaryVerdicts, pub.SummaryVerdicts)
		cmpInt("capturedGatewayRequests", rep.CapturedGatewayRequests, pub.CapturedGatewayRequests)
		cmpInt("llmSessions", rep.LLMSessions, pub.LLMSessions)
		cmpInt("llmToolCalls", rep.LLMToolCalls, pub.LLMToolCalls)
		cmpInt("blocks", rep.Blocks, pub.Blocks)
		cmpInt("storedQuotes", rep.StoredQuotes, pub.StoredQuotes)
		cmpInt("storedOrders", rep.StoredOrders, pub.StoredOrders)
		cmpInt("storedDecisions", rep.StoredDecisions, pub.StoredDecisions)
		for short, wantMode := range pub.AuthorizationModes {
			gotMode := rep.AuthorizationModes[short]
			if gotMode == nil {
				mismatches = append(mismatches, short+": missing mode")
				continue
			}
			if gotMode.F06OrderID != wantMode.F06OrderID {
				mismatches = append(mismatches, short+".F06OrderId mismatch")
			}
			if gotMode.F06CreationDecisionID != wantMode.F06CreationDecisionID {
				mismatches = append(mismatches, short+".F06CreationDecisionId mismatch")
			}
			if gotMode.F06QuoteID != wantMode.F06QuoteID {
				mismatches = append(mismatches, short+".F06QuoteId mismatch")
			}
			if gotMode.F08OrderID != wantMode.F08OrderID {
				mismatches = append(mismatches, short+".F08OrderId mismatch")
			}
			if gotMode.F16EvidenceHash != wantMode.F16EvidenceHash {
				mismatches = append(mismatches, short+".F16EvidenceHash mismatch")
			}
			for k, v := range wantMode.F07Denials {
				if gotMode.F07Denials[k] != v {
					mismatches = append(mismatches, short+".F07Denials."+k+" mismatch")
				}
			}
		}
		slices.Sort(mismatches)
		rep.PublishedAuditMismatches = mismatches
		rep.PublishedAuditMatches = len(mismatches) == 0
	}

	// 10. Summarize diagnostics and overall reconciliation verdict
	if rep.RunStatus != "PASS" {
		rep.FailureAndMissingDiagnostic = append(rep.FailureAndMissingDiagnostic,
			fmt.Sprintf("run status=%s stage=%s passed=%d/%d failed=%d upstreamBlocked=%d notExecuted=%d llmErrorSessions=%d",
				rep.RunStatus, rep.RunStage, rep.PassedCases, rep.SummaryVerdicts, rep.FailedCases, rep.UpstreamBlockedCases, rep.NotExecutedCases, rep.LLMErrorSessions))
		for _, c := range rep.Cases {
			if c.Category == CaseFail {
				rep.FailureAndMissingDiagnostic = append(rep.FailureAndMissingDiagnostic, fmt.Sprintf("root failure %s: %s", c.Name, firstLine(c.Error)))
			}
		}
	}

	allModesOK := true
	for _, short := range []string{"rp", "bm"} {
		mr := rep.AuthorizationModes[short]
		if mr == nil || !mr.F06PrimaryDBMatched || !mr.F07ZeroOrderSideEffect || !mr.F08RetryReusedOrder ||
			!mr.F14ExpiredDenied || !mr.F15ReissuedAllowed || !mr.F16BindingsVerified ||
			!mr.F05DelegationAnchored || !mr.F15DelegationAnchored || !mr.LLMTraceModelMatch ||
			mr.ProbeAndBlockChecked != 5 || len(mr.Anomalies) > 0 {
			allModesOK = false
		}
	}
	rep.ReconciliationPassed = rep.RunStatus == "PASS" &&
		rep.PassedCases == 16 &&
		rep.FailedCases == 0 &&
		rep.NotExecutedCases == 0 &&
		rep.BlocksContinuous &&
		allModesOK &&
		rep.F06BlockInterval != nil && rep.F06BlockInterval.NonProbeWriteKeys == 0 &&
		len(rep.Anomalies) == 0 &&
		(!rep.PublishedAuditChecked || rep.PublishedAuditMatches)

	rep.MissingInputFiles = inputs.Missing
	sourceTable, err := inputs.SourceTable(absOut)
	if err != nil {
		return nil, err
	}
	if err := harness.WriteJSON(filepath.Join(absOut, "recomputed.json"), rep); err != nil {
		return nil, err
	}
	md := renderE1RecomputedMarkdown(rep, sourceTable)
	if err := harness.WriteAtomic(filepath.Join(absOut, "recomputed-table.md"), []byte(md), 0o644); err != nil {
		return nil, err
	}
	return rep, nil
}

func reconcileCases(report *E1RecomputedReport, cases []CaseResult, missing []harness.MissingItem) error {
	byName := map[string]CaseResult{}
	for _, entry := range cases {
		if _, exists := byName[entry.Name]; exists {
			return fmt.Errorf("%s repeats case %q", DriverSummaryFile, entry.Name)
		}
		byName[entry.Name] = entry
	}
	for number := 1; number <= 16; number++ {
		name := fmt.Sprintf("F%02d", number)
		entry, exists := byName[name]
		if !exists {
			reason := "case missing from driver summary"
			for _, planned := range missing {
				if planned.ID == name {
					reason = planned.Reason
					break
				}
			}
			entry = CaseResult{Name: name, Category: CaseNotExecuted, MissingReason: reason}
		}
		switch entry.Category {
		case CasePass:
			report.PassedCases++
		case CaseFail:
			report.FailedCases++
		case CaseUpstreamBlocked:
			if entry.BlockedByCase == "" {
				return fmt.Errorf("%s case %s omits blockedByCase", DriverSummaryFile, name)
			}
			report.UpstreamBlockedCases++
			report.FailedCases++
		case CaseNotExecuted:
			report.NotExecutedCases++
		default:
			return fmt.Errorf("%s case %s has invalid category %q", DriverSummaryFile, name, entry.Category)
		}
		report.Cases = append(report.Cases, entry)
		delete(byName, name)
	}
	if len(byName) > 0 {
		return fmt.Errorf("%s includes unknown case names", DriverSummaryFile)
	}
	report.SummaryVerdicts = len(report.Cases)
	return nil
}

func renderE1RecomputedMarkdown(rep *E1RecomputedReport, sourceTable string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# E1 离线复算结果 (%s)\n\n", rep.SourceRunID)
	fmt.Fprintf(&b, "- 分析版本: `%s`\n", rep.AnalysisVersion)
	fmt.Fprintf(&b, "- 源运行 ID: `%s`\n", rep.SourceRunID)
	fmt.Fprintf(&b, "- 原始运行目录: `%s`\n", rep.SourceRunDir)
	fmt.Fprintf(&b, "- 运行状态: `%s` (对账通过: `%v`)\n", rep.RunStatus, rep.ReconciliationPassed)
	if rep.ModelProvider != "" || rep.RequestedModel != "" {
		fmt.Fprintf(&b, "- 模型提供方与请求名: `%s / %s`\n", rep.ModelProvider, rep.RequestedModel)
		if len(rep.ResponseModels) > 0 {
			fmt.Fprintf(&b, "- 响应模型: `%s`\n", strings.Join(rep.ResponseModels, ", "))
		}
	}
	b.WriteString("\n## 关键计数\n\n")
	b.WriteString("| 指标 | 离线复算值 |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| F01-F16 通过数 | %d/%d (失败 %d, 上游阻断 %d, 未执行 %d) |\n", rep.PassedCases, rep.SummaryVerdicts, rep.FailedCases, rep.UpstreamBlockedCases, rep.NotExecutedCases)
	fmt.Fprintf(&b, "| 模型会话 / 工具调用 / 异常会话 | %d / %d / %d |\n", rep.LLMSessions, rep.LLMToolCalls, rep.LLMErrorSessions)
	fmt.Fprintf(&b, "| 记录的网关请求 | %d |\n", rep.CapturedGatewayRequests)
	fmt.Fprintf(&b, "| 主库报价 / 订单 / 决定 / 挑战 / 业务键 | %d / %d / %d / %d / %d |\n", rep.StoredQuotes, rep.StoredOrders, rep.StoredDecisions, rep.StoredChallenges, rep.StoredBusinessKeys)
	fmt.Fprintf(&b, "| 导出区块数 (连续性) | %d (%v) |\n", rep.Blocks, rep.BlocksContinuous)
	if rep.F06BlockInterval != nil {
		fmt.Fprintf(&b, "| F06 决定区间非探针链上写入 | %d (区块 (%d, %d]) |\n", rep.F06BlockInterval.NonProbeWriteKeys, rep.F06BlockInterval.FirstExclusive, rep.F06BlockInterval.LastInclusive)
	}

	b.WriteString("\n## RP/BM 主库与轨迹对账\n\n")
	b.WriteString("| 检查项 | RP | BM |\n| --- | --- | --- |\n")
	rp, bm := rep.AuthorizationModes["rp"], rep.AuthorizationModes["bm"]
	fmt.Fprintf(&b, "| F05/F15 模型签发落链 | %v / %v | %v / %v |\n", rp.F05DelegationAnchored, rp.F15DelegationAnchored, bm.F05DelegationAnchored, bm.F15DelegationAnchored)
	fmt.Fprintf(&b, "| 缺少模型工具轨迹的用例 | %s | %s |\n", strings.Join(rp.MissingLLMTraceCases, ", "), strings.Join(bm.MissingLLMTraceCases, ", "))
	fmt.Fprintf(&b, "| F06 往返数 / 主库对账 | %d / %v | %d / %v |\n", rp.F06HTTPRoundTrips, rp.F06PrimaryDBMatched, bm.F06HTTPRoundTrips, bm.F06PrimaryDBMatched)
	fmt.Fprintf(&b, "| F06 订单金额 / 订单 ID | %d / `%s` | %d / `%s` |\n", rp.F06OrderAmountMinor, rp.F06OrderID, bm.F06OrderAmountMinor, bm.F06OrderID)
	fmt.Fprintf(&b, "| F07 Q1200 零订单副作用 | %v | %v |\n", rp.F07ZeroOrderSideEffect, bm.F07ZeroOrderSideEffect)
	fmt.Fprintf(&b, "| F08 同键重试复用原订单 | %v (`%s`) | %v (`%s`) |\n", rp.F08RetryReusedOrder, rp.F08OrderID, bm.F08RetryReusedOrder, bm.F08OrderID)
	fmt.Fprintf(&b, "| F06/F07 探针与区块核对通过数 | %d/5 | %d/5 |\n", rp.ProbeAndBlockChecked, bm.ProbeAndBlockChecked)
	fmt.Fprintf(&b, "| F14 过期拒绝 / F15 重签放行 / F16 绑定复算 | %v / %v / %v | %v / %v / %v |\n", rp.F14ExpiredDenied, rp.F15ReissuedAllowed, rp.F16BindingsVerified, bm.F14ExpiredDenied, bm.F15ReissuedAllowed, bm.F16BindingsVerified)

	if len(rep.FailureAndMissingDiagnostic) > 0 {
		b.WriteString("\n## 失败与缺测诊断\n\n")
		for _, d := range rep.FailureAndMissingDiagnostic {
			fmt.Fprintf(&b, "- %s\n", d)
		}
	}

	b.WriteString(sourceTable)
	return b.String()
}

// --- E6 Offline Analysis ---

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
