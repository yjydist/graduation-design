package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"grad/experiments/e1"
	"grad/experiments/e6"
	"grad/experiments/harness"
)

func (run *formalRun) finish(ctx context.Context, runErr error) (*Result, error) {
	finished := time.Now().UTC()
	run.summary.FinishedAt, run.manifest.FinishedAt = &finished, &finished

	if run.stage == "execution" || run.stage == "teardown" {
		runErr = errors.Join(runErr, run.readDriverRecords(runErr == nil))
	}
	runErr = errors.Join(runErr, ctx.Err())
	run.summary.Aborted = ctx.Err() != nil || errors.Is(runErr, context.Canceled)
	run.conclude(runErr)
	if err := run.save(); err != nil {
		runErr = errors.Join(runErr, err)
		run.conclude(runErr)
	}

	scan := scanRunExports(run.runDir, run.instanceDir, run.secrets)
	run.summary.SecretScan, run.manifest.SecretScan = &scan, &scan
	if !scan.Passed {
		runErr = errors.Join(runErr, fmt.Errorf("sensitive field check failed: %s", strings.Join(scan.Findings, ", ")))
		run.conclude(runErr)
	}
	if err := run.save(); err != nil {
		runErr = errors.Join(runErr, err)
		run.conclude(runErr)
		runErr = errors.Join(runErr, run.save())
	}
	return &Result{RunID: run.manifest.RunID, RunDir: run.runDir, Summary: run.summary}, runErr
}

func (run *formalRun) conclude(runErr error) {
	summary := &run.summary
	switch {
	case summary.Aborted:
		summary.Status, summary.ExitCode, summary.Aborted = statusAborted, 130, true
	case runErr != nil:
		summary.Status, summary.ExitCode = statusFail, 1
	case run.opts.PlanOnly:
		summary.Status = statusPlanned
	default:
		run.stage = "finalize"
		summary.Status = statusPass
	}
	summary.Stage = run.stage
	run.manifest.Status = summary.Status
	if runErr != nil {
		summary.Diagnostic = harness.RedactSecrets(runErr.Error(), run.secrets...)
	}
	run.accountPlannedItems()
}

func (run *formalRun) readDriverRecords(required bool) error {
	if run.opts.Experiment == "E1" {
		metadata, metadataErr := readDriverRecord[e1.DriverMetadata](run.runDir, e1.DriverMetadataFile, required)
		summary, summaryErr := readDriverRecord[e1.DriverSummary](run.runDir, e1.DriverSummaryFile, required)
		run.manifest.E1, run.summary.E1 = metadata, summary
		if metadata != nil {
			model := *run.model
			if metadata.Model.Provider != "" {
				model = metadata.Model
				model.APIKeySource = run.model.APIKeySource
			}
			run.manifest.LLM = &model
			run.summary.DeploymentID = metadata.DeploymentID
		}
		if summary != nil {
			if summary.DeploymentID != "" {
				run.summary.DeploymentID = summary.DeploymentID
			}
			summaryErr = errors.Join(summaryErr, run.checkDriverStatus(summary.RunID, summary.Status, required))
		}
		return errors.Join(metadataErr, summaryErr)
	}

	metadata, metadataErr := readDriverRecord[e6.DriverMetadata](run.runDir, e6.DriverMetadataFile, required)
	summary, summaryErr := readDriverRecord[e6.DriverSummary](run.runDir, e6.DriverSummaryFile, required)
	run.manifest.E6, run.summary.E6 = metadata, summary
	if metadata != nil {
		run.summary.DeploymentID = metadata.Deployment.DeploymentID
	}
	if summary != nil {
		if summary.DeploymentID != "" {
			run.summary.DeploymentID = summary.DeploymentID
		}
		summaryErr = errors.Join(summaryErr, run.checkDriverStatus(summary.RunID, summary.Status, required))
	}
	return errors.Join(metadataErr, summaryErr)
}

func readDriverRecord[T any](dir, name string, required bool) (*T, error) {
	var record *T
	err := harness.ReadJSON(filepath.Join(dir, name), &record)
	if errors.Is(err, os.ErrNotExist) && !required {
		return nil, nil
	}
	if err == nil && record == nil {
		err = fmt.Errorf("%s contains no driver record", name)
	}
	return record, err
}

func (run *formalRun) checkDriverStatus(id, status string, required bool) error {
	if id != run.manifest.RunID {
		return fmt.Errorf("driver summary run ID %q differs from %q", id, run.manifest.RunID)
	}
	if required && status != statusPass {
		return fmt.Errorf("driver exited successfully with summary status %q", status)
	}
	return nil
}

func (run *formalRun) accountPlannedItems() {
	summary := &run.summary
	summary.MissingItems = nil
	summary.ExecutedCount = 0
	defaultReason := "planned only"
	if summary.Status == statusFail || summary.Status == statusAborted {
		defaultReason = fmt.Sprintf("not executed during %s", summary.Stage)
	}

	cases := map[string]e1.CaseResult{}
	if summary.E1 != nil {
		for _, outcome := range summary.E1.Cases {
			cases[outcome.Name] = outcome
		}
	}
	for _, item := range run.plan.Items {
		id := plannedItemID(item)
		missing := harness.MissingItem{ID: id, Status: "not_executed", Reason: defaultReason}
		if outcome, found := cases[item.ID]; found {
			switch outcome.Category {
			case e1.CasePass, e1.CaseFail:
				summary.ExecutedCount++
				continue
			case e1.CaseUpstreamBlocked, e1.CaseNotExecuted:
				missing.Status = string(outcome.Category)
				if outcome.MissingReason != "" {
					missing.Reason = harness.RedactSecrets(outcome.MissingReason, run.secrets...)
				}
			}
		}
		if e6Observed(summary.E6, item.ID) {
			summary.ExecutedCount++
			continue
		}
		summary.MissingItems = append(summary.MissingItems, missing)
	}
	summary.MissingCount = len(summary.MissingItems)
}

func e6Observed(result *e6.DriverSummary, item string) bool {
	if result == nil {
		return false
	}
	switch item {
	case "warmup-order":
		return result.RequestAccounting.Warmup > 0
	case "revoke-G1":
		return result.Revocation != nil
	case "post-revocation-window":
		return result.Revocation != nil && (result.Status == statusPass || result.RequestAccounting.Planned > 0)
	}
	return false
}

func plannedItemID(item PlannedItem) string {
	if item.Mode == "" {
		return item.ID
	}
	return item.ID + "/" + item.Mode
}

func missingItems(items []PlannedItem, reason string) []harness.MissingItem {
	missing := make([]harness.MissingItem, 0, len(items))
	for _, item := range items {
		missing = append(missing, harness.MissingItem{ID: plannedItemID(item), Status: "not_executed", Reason: reason})
	}
	return missing
}

var runScanProfile = harness.ScanProfile{PublicFiles: []string{
	"manifest.json", "summary.json", e1.DriverMetadataFile, e1.DriverSummaryFile,
	"requests.csv", "revocations.csv", "llm-traces.json", "db-challenges.json",
	"db-decisions.json", "db-orders.json", "db-quotes.json", "db-business-keys.json",
	"build.log", "network-up.log", "network-down.log", "driver.log",
}}

func scanRunExports(runDir, instanceDir string, extraSecrets []string) SecretScan {
	instanceSecrets, secretErr := harness.CollectInstanceSecrets(instanceDir)
	secrets := append(slices.Clone(extraSecrets), instanceSecrets...)
	scan, err := runScanProfile.ScanExports(runDir, secrets...)
	err = errors.Join(secretErr, err)
	report := SecretScan{Passed: err == nil && len(scan.Findings) == 0, Files: scan.Files}
	if err != nil {
		report.Findings = append(report.Findings, err.Error())
	}
	for _, finding := range scan.Findings {
		report.Findings = append(report.Findings, finding.String())
	}
	return report
}

func readPublicNetworkEnv(path string) (map[string]string, error) {
	values, err := harness.ParseEnvFile(path)
	if err != nil {
		return nil, err
	}
	public := map[string]string{}
	for _, name := range []string{
		"COMPOSE_PROJECT_NAME", "INSTANCE_ID", "FABRIC_PEER_A", "FABRIC_PEER_B", "FABRIC_PEER_C",
		"FABRIC_ORDERER_A", "FABRIC_ADMIN_A", "FABRIC_ADMIN_B", "FABRIC_ADMIN_C", "FABRIC_ADMIN_D",
		"FABRIC_ADMIN_X", "FABRIC_DB",
	} {
		if value, found := values[name]; found {
			public[name] = value
		}
	}
	return public, nil
}
