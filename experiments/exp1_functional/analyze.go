package exp1functional

import (
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"grad/experiments/harness"
	"grad/experiments/harness/workbench"
	"grad/experiments/runner"
	"grad/procurement/api"
	"grad/procurement/domain"
	"grad/procurement/seed"
	"grad/protocol/registry"
)

func (r WorkflowRecord) matches() bool {
	if r.TaskID == "" || r.RunID == "" || r.DecisionID == "" || r.OrderDecisions != 1 || !r.hasWorkerTraces() || len(r.Models) != 2 ||
		r.QuoteCount != 1 || r.QuoteAmountMinor != r.AmountMinor || r.ID != fmt.Sprintf("%s-%d", r.Mode, r.AmountMinor) ||
		(r.Mode != registry.ModeResourcePreauth && r.Mode != registry.ModeDomainAuthority) {
		return false
	}
	roles := map[string]bool{"a1": false, "b1": false}
	for _, model := range r.Models {
		seen, expected := roles[model.Role]
		if !expected || seen || model.RunID != r.RunID || model.Provider == "" || model.RequestedModel == "" || len(model.ResponseModels) == 0 {
			return false
		}
		roles[model.Role] = true
	}
	if r.AmountMinor == 80000 {
		return r.Status == "DECIDED" && r.OrderDecision == "ALLOW" && r.OrderOutcome == "ALLOW" && r.OrderCount == 1 && r.OrderAmountMinor == r.AmountMinor
	}
	return r.AmountMinor == 120000 && r.Status == "GATEWAY_DENIED" && r.OrderDecision == domain.CodeAmountLimit && r.OrderOutcome == "DENY" && r.OrderCount == 0
}

// hasWorkerTraces requires the observed delegation and both execution calls
// from the expected worker identities and domains.
func (r WorkflowRecord) hasWorkerTraces() bool {
	hasTool := func(domainID, subject string, name domain.ToolName, code string) bool {
		return slices.ContainsFunc(r.Tools, func(tool workbench.Tool) bool {
			return tool.DomainID == domainID && tool.SubjectDID == subject &&
				tool.Name == string(name) && tool.Output.Code == code && tool.Error == (code != "OK")
		})
	}
	orderCode := "OK"
	if r.AmountMinor == 120000 {
		orderCode = domain.CodeAmountLimit
	}
	return hasTool("A", seed.SubjectA1, domain.DelegateGrantTool, "OK") &&
		hasTool("B", seed.SubjectB1, domain.RequestQuoteTool, "OK") &&
		hasTool("B", seed.SubjectB1, domain.CreateOrderTool, orderCode)
}

type SummaryRow struct {
	ID                 string `csv:"case_id"`
	Mode               string `csv:"mode"`
	ExpectedAmount     int64  `csv:"amount_minor"`
	QuoteCount         int    `csv:"quote_count"`
	OrderCount         int    `csv:"order_count"`
	ObservedDecision   string `csv:"observed_decision"`
	BrowserStatus      string `csv:"browser_status"`
	ActorModelCount    int    `csv:"actor_model_count"`
	ToolCalls          int    `csv:"tool_calls"`
	Synthetic          bool   `csv:"synthetic_model"`
	Status             string `csv:"status"`
	MissingObservation string `csv:"missing_observation"`
}

func sameBuildIdentity(pinned, observed *api.BuildIdentity) bool {
	return pinned != nil && observed != nil && pinned.DeploymentID == observed.DeploymentID && maps.Equal(pinned.Backends, observed.Backends)
}

// Analyze checks the retained workflow facts without calling the model, MCP,
// or workbench and writes a separate case table for the thesis.
func Analyze(input *harness.AnalysisInputs, output string) error {
	var conclusion harness.RunConclusion
	found, err := input.JSON("summary.json", &conclusion)
	if err != nil {
		return err
	}
	if !found || (conclusion.Status != "PASS" && conclusion.Status != "FAILED") {
		return fmt.Errorf("summary.json: final run status is unavailable")
	}
	var cases []runner.Case
	if _, err := input.JSON(runner.CasesFile, &cases); err != nil {
		return err
	}
	var workflows []WorkflowRecord
	if _, err := input.JSON("workflows.json", &workflows); err != nil {
		return err
	}
	var driver driverMetadata
	hasDriver, err := input.JSON("driver-metadata.json", &driver)
	if err != nil {
		return err
	}
	sources := make(map[string]modelSource, len(driver.Sources))
	if hasDriver {
		var manifest runner.Manifest
		if _, err := input.JSON("manifest.json", &manifest); err != nil {
			return err
		}
		observedWork := slices.ContainsFunc(cases, func(row runner.Case) bool {
			return row.ID != documentCaseID && row.Status != runner.UpstreamBlocked
		})
		digest, err := hex.DecodeString(driver.BinarySHA256)
		if (observedWork && (err != nil || len(digest) != 32)) || driver.Mode != "grad-agent/streamable-http" ||
			len(driver.Sources) != 2 || manifest.SyntheticModel != driver.Synthetic {
			return fmt.Errorf("invalid driver metadata")
		}
		if slices.ContainsFunc(cases, func(row runner.Case) bool {
			return row.ID != documentCaseID && row.Status == runner.Pass
		}) && (driver.PinnedWorkbench == nil ||
			!sameBuildIdentity(driver.PinnedWorkbench, driver.Workbench) ||
			!sameBuildIdentity(driver.PinnedWorkbench, driver.FinalWorkbench)) {
			return fmt.Errorf("passing workbench cases lack matching build identity")
		}
		for _, source := range driver.Sources {
			if (source.Role != "a1" && source.Role != "b1") || sources[source.Role].Role != "" ||
				source.Provider == "" || source.Endpoint == "" || source.RequestedModel == "" {
				return fmt.Errorf("invalid driver model source for role %q", source.Role)
			}
			sources[source.Role] = source
		}
	}
	planned := make(map[string]bool, len(procurementCases)+1)
	planned[documentCaseID] = false
	for _, c := range procurementCases {
		planned[c.id()] = true
	}
	observed := make(map[string]runner.Case, len(cases))
	for _, c := range cases {
		if _, expected := planned[c.ID]; !expected || observed[c.ID].ID != "" {
			return fmt.Errorf("cases.json: unexpected or duplicate case %q", c.ID)
		}
		observed[c.ID] = c
	}
	recorded := make(map[string]WorkflowRecord, len(workflows))
	for _, workflow := range workflows {
		if !planned[workflow.ID] || recorded[workflow.ID].ID != "" {
			return fmt.Errorf("workflows.json: unexpected or duplicate workflow %q", workflow.ID)
		}
		recorded[workflow.ID] = workflow
	}
	row := func(id string, workflow bool) (SummaryRow, error) {
		caseRecord, hasCase := observed[id]
		record, hasWorkflow := recorded[id]
		var missing string
		switch {
		case !hasCase && workflow && !hasWorkflow:
			missing = "missing case record in cases.json and workflow record in workflows.json"
		case !hasCase:
			missing = "missing case record in cases.json"
		case workflow && !hasWorkflow:
			missing = "missing workflow record in workflows.json"
		}
		if missing != "" && conclusion.Status == "PASS" {
			return SummaryRow{}, fmt.Errorf("%s: %s", id, missing)
		}
		if !hasCase || (missing != "" && caseRecord.Status == runner.Pass) {
			caseRecord.Status = runner.UpstreamBlocked
		}
		if hasWorkflow && caseRecord.Status != runner.UpstreamBlocked && (caseRecord.Status == runner.Pass) != record.matches() {
			return SummaryRow{}, fmt.Errorf("workflow record %s disagrees with its terminal case status", id)
		}
		if hasWorkflow && caseRecord.Status == runner.Pass {
			for _, model := range record.Models {
				source := sources[model.Role]
				if source.Provider != model.Provider || source.RequestedModel != model.RequestedModel {
					return SummaryRow{}, fmt.Errorf("workflow record %s does not match the configured model for %s", id, model.Role)
				}
			}
		}
		return SummaryRow{
			ID: id, QuoteCount: record.QuoteCount,
			OrderCount: record.OrderCount, ObservedDecision: record.OrderDecision, BrowserStatus: record.Status, ActorModelCount: len(record.Models),
			ToolCalls: len(record.Tools), Synthetic: workflow && driver.Synthetic, Status: caseRecord.Status, MissingObservation: missing,
		}, nil
	}
	rows := make([]SummaryRow, 0, len(planned))
	for _, c := range procurementCases {
		observation, err := row(c.id(), true)
		if err != nil {
			return err
		}
		observation.Mode, observation.ExpectedAmount = c.mode, c.amount
		rows = append(rows, observation)
	}
	document, err := row(documentCaseID, false)
	if err != nil {
		return err
	}
	rows = append(rows, document)
	return harness.WriteCSV(filepath.Join(output, "workflows.csv"), rows)
}
