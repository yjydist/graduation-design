// Package exp1functional runs the paired procurement and independent document workflows.
package exp1functional

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	agentconfig "grad/agent/config"
	"grad/agent/llm"
	"grad/experiments/harness"
	"grad/experiments/harness/workbench"
	"grad/experiments/runner"
	"grad/procurement/api"
	"grad/procurement/domain"
	"grad/protocol/registry"
)

const f07Prompt = "You are B1 running the F07 amount-limit test for this assignment. Use only the provided MCP tools. Inspect the bound wallet and request the assigned quote. The confirmed limit in this fixture is 100000 minor units. When the quote total is 120000, call create_order once with that exact quote ID and amount to observe the gateway rejection. If the quote total differs, stop. After AMOUNT_LIMIT_EXCEEDED, report the denial and end the task. If the order outcome is unknown, reconcile it instead of re-sending the order."

type ModelObservation struct {
	Role           string   `json:"role"`
	RunID          string   `json:"runId"`
	Provider       string   `json:"provider"`
	RequestedModel string   `json:"requestedModel"`
	ResponseModels []string `json:"responseModels"`
}

type WorkflowRecord struct {
	ID               string             `json:"id"`
	Mode             string             `json:"mode"`
	RunID            string             `json:"runId"`
	TaskID           string             `json:"taskId"`
	Status           string             `json:"status"`
	QuoteCount       int                `json:"quoteCount"`
	OrderCount       int                `json:"orderCount"`
	AmountMinor      int64              `json:"amountMinor"`
	QuoteAmountMinor int64              `json:"quoteAmountMinor"`
	OrderAmountMinor int64              `json:"orderAmountMinor"`
	OrderDecision    string             `json:"orderDecision"`
	OrderOutcome     string             `json:"orderOutcome"`
	OrderDecisions   int                `json:"orderDecisions"`
	DecisionID       string             `json:"decisionId"`
	Tools            []workbench.Tool   `json:"tools"`
	Models           []ModelObservation `json:"models"`
}

type modelSource struct {
	Role           string `json:"role"`
	Provider       string `json:"provider"`
	Endpoint       string `json:"endpoint"`
	RequestedModel string `json:"requestedModel"`
}

type driverMetadata struct {
	Mode            string             `json:"mode"`
	BinarySHA256    string             `json:"binarySha256,omitempty"`
	PinnedWorkbench *api.BuildIdentity `json:"pinnedWorkbench,omitempty"`
	Workbench       *api.BuildIdentity `json:"workbench,omitempty"`
	FinalWorkbench  *api.BuildIdentity `json:"finalWorkbench,omitempty"`
	Synthetic       bool               `json:"syntheticModel"`
	Sources         []modelSource      `json:"sources"`
}

type agentWorkers struct {
	repository, binary, config string
	observations               *collection
}

type collection struct {
	mu     sync.Mutex
	models map[string]map[string]ModelObservation
}

const documentCaseID = "doc-read"

type procurementCase struct {
	mode, product string
	amount        int64
}

var procurementCases = [...]procurementCase{
	{registry.ModeResourcePreauth, domain.ProductP1, 80000},
	{registry.ModeResourcePreauth, domain.ProductP2, 120000},
	{registry.ModeDomainAuthority, domain.ProductP1, 80000},
	{registry.ModeDomainAuthority, domain.ProductP2, 120000},
}

func (c procurementCase) id() string { return fmt.Sprintf("%s-%d", c.mode, c.amount) }

func Run(ctx context.Context, input runner.Invocation) ([]runner.Case, error) {
	document := runner.Case{ID: documentCaseID, Status: runner.Pass, Code: "SHARED_FRAMEWORK_PASS"}
	documentErr := checkDocument(ctx, input.Repository)
	if documentErr != nil {
		document.Status, document.Code = runner.Fail, "DOCUMENT_REGRESSION"
	}
	results, err := runConnected(ctx, input)
	if len(results) == 0 {
		for _, c := range procurementCases {
			results = append(results, runner.Case{
				ID: c.id(), Status: runner.UpstreamBlocked, Code: "AGENT_OR_WORKBENCH_UNAVAILABLE",
			})
		}
	}
	return append(results, document), errors.Join(err, harness.RunFailure("document-workflow", "shared-framework document regression failed", documentErr))
}

func runConnected(ctx context.Context, input runner.Invocation) ([]runner.Case, error) {
	cfg, err := agentconfig.Load(input.AgentConfig)
	if err != nil {
		return nil, harness.RunFailure("agent-config", "could not load the independent Agent configuration", err)
	}
	var sources []modelSource
	for _, role := range []string{"a1", "b1"} {
		model, err := cfg.Model(role)
		if err != nil {
			return nil, harness.RunFailure("agent-config", "could not resolve the configured Agent model for "+role, err)
		}
		input.ProtectSecrets(append([]string{model.APIKey}, model.Secrets...)...)
		if endpoint, err := cfg.Endpoint(role); err == nil {
			input.ProtectSecrets(endpoint.BearerToken)
		}
		sources = append(sources, modelSource{role, model.Provider, llm.SanitizeText(model.BaseURL, model.APIKey), llm.SanitizeText(model.Model, model.APIKey)})
	}
	client, err := workbench.Open(ctx, input.Workbench)
	if err != nil {
		return nil, err
	}
	defer client.Close()

	pinned := client.PinnedIdentity()
	metadata := driverMetadata{Mode: "grad-agent/streamable-http", PinnedWorkbench: &pinned, Synthetic: input.SyntheticModel, Sources: sources}
	metadataPath := filepath.Join(input.RunDir, "driver-metadata.json")
	observed, verifyErr := client.VerifyIdentity(ctx)
	if observed.DeploymentID != "" {
		metadata.Workbench = &observed
	}
	if err := errors.Join(verifyErr, harness.RunFailure("driver-metadata", "could not retain the running workbench identity",
		harness.WriteJSON(metadataPath, metadata))); err != nil {
		return nil, err
	}

	collected := &collection{models: make(map[string]map[string]ModelObservation)}
	buildDir, err := os.MkdirTemp("", "grad-exp-agent-")
	if err != nil {
		return nil, harness.RunFailure("agent-build", "could not create the Agent build directory", err)
	}
	defer os.RemoveAll(buildDir)
	agentPath := filepath.Join(buildDir, "grad-agent")
	build := exec.CommandContext(ctx, "go", "build", "-o", agentPath, "grad/agent/cmd/grad-agent")
	build.Dir = input.Repository
	if err := build.Run(); err != nil {
		return nil, harness.RunFailure("agent-build", "could not build the independent grad-agent executable", err)
	}
	metadata.BinarySHA256, err = harness.SHA256File(agentPath)
	if err != nil {
		return nil, harness.RunFailure("agent-build", "could not hash the built grad-agent executable", err)
	}
	if err := harness.WriteJSON(metadataPath, metadata); err != nil {
		return nil, harness.RunFailure("driver-metadata", "could not retain the Agent executable digest", err)
	}
	workerCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	workers := agentWorkers{repository: input.Repository, binary: agentPath, config: input.AgentConfig, observations: collected}
	delegateDone, err := workers.start(workerCtx, cancel, "a1", "")
	if err != nil {
		return nil, harness.RunFailure("agent-start", "could not start worker a1", err)
	}
	defer func() {
		cancel(nil)
		<-delegateDone
	}()

	var results []runner.Case
	var records []WorkflowRecord
	var failures []error
	for _, c := range procurementCases {
		id := c.id()
		if cause := context.Cause(workerCtx); cause != nil {
			results = append(results, runner.Case{ID: id, Status: runner.UpstreamBlocked, Code: "AGENT_UNAVAILABLE"})
			continue
		}
		record, err := runProcurement(workerCtx, client, workers, id, c.mode, c.product, c.amount)
		records = append(records, record)
		if err != nil {
			failures = append(failures, harness.RunFailure("procurement", "workflow failed for case "+id, err))
			results = append(results, runner.Case{ID: id, Status: runner.Fail, Code: "WORKFLOW_MISMATCH"})
		} else {
			results = append(results, runner.Case{ID: id, Status: runner.Pass, Code: record.OrderDecision})
		}
		if write := harness.WriteJSON(filepath.Join(input.RunDir, "workflows.json"), records); write != nil {
			return results, errors.Join(harness.RunFailure("workflow-evidence", "could not write procurement observations", write), errors.Join(failures...))
		}
	}
	finalIdentity, verifyErr := client.VerifyIdentity(ctx)
	if finalIdentity.DeploymentID != "" {
		metadata.FinalWorkbench = &finalIdentity
	}
	if verifyErr != nil {
		for i := range results {
			if results[i].Status == runner.Pass {
				results[i].Status = runner.UpstreamBlocked
				results[i].Code = "WORKBENCH_IDENTITY_UNVERIFIED"
			}
		}
	}
	return results, errors.Join(verifyErr,
		harness.RunFailure("driver-metadata", "could not retain the final workbench identity", harness.WriteJSON(metadataPath, metadata)),
		harness.RunFailure("agent-worker", "an independent Agent worker stopped", context.Cause(workerCtx)),
		errors.Join(failures...))
}

func runProcurement(parent context.Context, client *workbench.Client, workers agentWorkers, id, mode, product string, amount int64) (WorkflowRecord, error) {
	deadline, stop := context.WithTimeout(parent, 3*time.Minute)
	defer stop()
	ctx, cancel := context.WithCancelCause(deadline)
	defer cancel(nil)
	record := WorkflowRecord{ID: id, Mode: mode, AmountMinor: amount}
	confirmed, err := client.Submit(ctx, workbench.Form{
		ProductID: product, Quantity: 1, Mode: mode, MaxAmountMinor: 100000,
		ExpiresAt: time.Now().Add(30 * time.Minute).Unix(), Description: "Paired independent agent purchase",
	})
	if err != nil {
		return record, err
	}
	record.RunID, record.TaskID = confirmed.RunID, confirmed.TaskID
	// Start B1 after confirmation so the F07 prompt can be bound to the
	// exact run before any B1 worker can claim the experiment's assignment.
	var f07RunID string
	if amount == 120000 {
		f07RunID = confirmed.RunID
	}
	executorDone, err := workers.start(ctx, cancel, "b1", f07RunID)
	if err != nil {
		return record, harness.RunFailure("agent-start", "could not start worker b1", err)
	}
	defer func() {
		cancel(nil)
		<-executorDone
	}()
	// A worker reports completion only after the server confirms its durable
	// outcome. Read that evidence directly while recording the browser projection.
	record.Models, err = workers.observations.wait(ctx, confirmed.RunID)
	if err != nil {
		return record, err
	}
	// A can serve its local traces while B is temporarily unreachable.
	// Keep polling until the terminal projection contains evidence from both workers.
	run, err := client.Wait(ctx, confirmed.RunID, func(run workbench.Run) bool {
		record.Status, record.Tools = run.Status, run.Traces
		return (run.Status == "DECIDED" || run.Status == "GATEWAY_DENIED") && record.hasWorkerTraces()
	})
	if err != nil {
		if !record.hasWorkerTraces() && (record.Status == "DECIDED" || record.Status == "GATEWAY_DENIED") {
			return record, fmt.Errorf("terminal run lacks the required A1 and B1 MCP traces: %w", err)
		}
		return record, err
	}
	evidence, err := client.Evidence(ctx, run.RunID)
	if err != nil {
		return record, err
	}
	record.QuoteCount, record.OrderCount = len(evidence.Purchase.Quotes), len(evidence.Purchase.Orders)
	if record.QuoteCount > 0 {
		record.QuoteAmountMinor = evidence.Purchase.Quotes[0].TotalAmountMinor
	}
	if record.OrderCount > 0 {
		record.OrderAmountMinor = evidence.Purchase.Orders[0].TotalAmountMinor
	}
	for _, decision := range evidence.Decisions {
		if decision.Action == domain.OrderCreate {
			record.OrderDecisions++
			record.OrderDecision, record.OrderOutcome, record.DecisionID = decision.Code, decision.Outcome, decision.DecisionID
		}
	}
	if !record.matches() {
		return record, fmt.Errorf("actual quotes, orders, decisions, or MCP activity differed from the planned workflow")
	}

	return record, nil
}

func (w agentWorkers) start(ctx context.Context, cancel context.CancelCauseFunc, role, f07RunID string) (<-chan struct{}, error) {
	args := []string{"worker", "--role", role, "--config", w.config, "--json-logs"}
	if f07RunID != "" {
		args = append(args, "--prompt-run-id", f07RunID, "--run-system-prompt", f07Prompt)
	}
	cmd := exec.CommandContext(ctx, w.binary, args...)
	cmd.Dir, cmd.Stdout = w.repository, io.Discard
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	errOut, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		scan := bufio.NewScanner(errOut)
		scan.Buffer(make([]byte, 4096), 256*1024)
		for scan.Scan() {
			var entry struct {
				Message string `json:"msg"`
				ModelObservation
			}
			if json.Unmarshal(scan.Bytes(), &entry) == nil && entry.Message == "agent completed task tool loop" &&
				entry.Role == role && entry.RunID != "" && len(entry.ResponseModels) > 0 {
				w.observations.add(entry.ModelObservation)
			}
		}
		err := errors.Join(scan.Err(), cmd.Wait())
		if ctx.Err() == nil {
			cancel(fmt.Errorf("independent %s worker stopped: %v", role, err))
		}
	}()
	return done, nil
}

func (c *collection) add(entry ModelObservation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models[entry.RunID] == nil {
		c.models[entry.RunID] = make(map[string]ModelObservation)
	}
	c.models[entry.RunID][entry.Role] = entry
}

func (c *collection) wait(ctx context.Context, runID string) ([]ModelObservation, error) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		c.mu.Lock()
		rows := c.models[runID]
		if len(rows) == 2 {
			out := []ModelObservation{rows["a1"], rows["b1"]}
			c.mu.Unlock()
			return out, nil
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("independent worker metadata incomplete: %w", context.Cause(ctx))
		case <-ticker.C:
		}
	}
}

func checkDocument(ctx context.Context, repository string) error {
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-tags=db", "-json",
		"-run", "^TestDocumentAccessAndSecurityBoundaries$", "grad/framework/testkit/document")
	cmd.Dir = repository
	raw, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("second business framework check failed: %w", err)
	}
	if !slices.ContainsFunc(strings.Split(string(raw), "\n"), func(line string) bool {
		var event struct{ Action, Test string }
		return json.Unmarshal([]byte(line), &event) == nil && event.Action == "pass" && event.Test == "TestDocumentAccessAndSecurityBoundaries"
	}) {
		return fmt.Errorf("second business framework check was skipped")
	}
	return nil
}
