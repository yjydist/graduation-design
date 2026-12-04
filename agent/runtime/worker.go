// Package runtime runs MCP-based background workers and browser assistants.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"grad/agent/llm"
	"grad/agent/mcpclient"
)

const (
	claimTool  = "claim_task"
	finishTool = "finish_task"
)

var errOutcomeRejected = errors.New("MCP rejected the task outcome")

const (
	delegatePrompt = `You are A1. The buyer has confirmed this assignment. Use the exposed MCP tools to carry it out.
For an initial delegation, call inspect_wallet with {}, then call delegate_grant with {} to deliver G2. The service fills in the approved recipient, spending limit and deadline from the assignment.
For an approved replacement, call replace_grant with {} to apply the recorded replacement approval.
Wallet inspection only reads the grant. Continue to the delegation or replacement tool and report its actual result.`
	executePrompt = "You are %s. Use only the provided MCP tools for the assigned task. Inspect the bound wallet for maxAmountMinor, request a quote, and place at most one order within the confirmed limit. Use the exact quote amount and identifiers. If the order outcome is unknown, reconcile it instead of re-sending the order."
)

type assignment struct {
	TaskID       string `json:"taskId"`
	RunID        string `json:"runId"`
	LeaseID      string `json:"leaseId,omitempty"`
	Instructions string `json:"instructions"`
}

// RunPrompt overrides the worker's model instructions for a single run.
// The MCP lease and gateway still enforce ordinary authorization.
type RunPrompt struct {
	RunID        string
	SystemPrompt string
}

// Worker selects one role and its model and MCP connection. The MCP server
// owns the task lease and binds all tool calls to the authenticated actor.
type Worker struct {
	Role     string
	Model    llm.RunnerConfig
	Endpoint mcpclient.Options
	Interval time.Duration
	Logger   *slog.Logger

	RunPrompt RunPrompt
}

// CheckWorkerMCP verifies that the configured actor can discover claim_task.
// It closes its session without claiming work or contacting a model.
func CheckWorkerMCP(ctx context.Context, endpoint mcpclient.Options) error {
	if err := validateWorkerEndpoint(endpoint); err != nil {
		return err
	}
	client, err := mcpclient.Connect(ctx, endpoint)
	if err != nil {
		return err
	}
	defer client.Close()
	return checkClaimScope(ctx, client)
}

func validateWorkerEndpoint(endpoint mcpclient.Options) error {
	if endpoint.URL != "" && endpoint.BearerToken == "" {
		return errors.New("worker MCP HTTP transport requires an actor token")
	}
	return endpoint.Validate()
}

func checkClaimScope(ctx context.Context, client *mcpclient.Client) error {
	tools, err := client.Tools(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(tools, func(tool mcpclient.Tool) bool { return tool.Name == claimTool }) {
		return errors.New("actor's MCP scope does not expose claim_task")
	}
	return nil
}

// Run repeatedly claims and executes one task at a time. A failed session is
// closed before reconnecting. The worker stops when ctx is cancelled.
func (w Worker) Run(ctx context.Context) error {
	systemPrompt := ""
	switch w.Role {
	case "a1":
		systemPrompt = delegatePrompt
	case "b1", "b2":
		systemPrompt = fmt.Sprintf(executePrompt, strings.ToUpper(w.Role))
	default:
		return errors.New("worker role must be a1, b1 or b2")
	}
	if w.RunPrompt != (RunPrompt{}) &&
		(strings.TrimSpace(w.RunPrompt.RunID) == "" || strings.TrimSpace(w.RunPrompt.SystemPrompt) == "") {
		return errors.New("a run prompt requires both a run ID and a system prompt")
	}
	if err := validateWorkerEndpoint(w.Endpoint); err != nil {
		return err
	}
	if w.Interval <= 0 {
		w.Interval = 2 * time.Second
	}
	if w.Logger == nil {
		w.Logger = slog.Default()
	}

	for ctx.Err() == nil {
		client, err := mcpclient.Connect(ctx, w.Endpoint)
		if err == nil {
			err = w.runSession(ctx, client, systemPrompt)
			if closeErr := client.Close(); closeErr != nil && err == nil {
				err = closeErr
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			w.Logger.WarnContext(ctx, "agent worker will reconnect", "role", w.Role,
				"error", llm.SanitizeError(err, w.Model.APIKey, w.Endpoint.BearerToken))
		}
		wait(ctx, w.Interval)
	}
	return nil
}

func (w Worker) runSession(ctx context.Context, client *mcpclient.Client, systemPrompt string) error {
	model := w.Model
	model.Secrets = append([]string{w.Endpoint.BearerToken}, model.Secrets...)
	for ctx.Err() == nil {
		if err := checkClaimScope(ctx, client); err != nil {
			return err
		}

		raw, rejected, err := client.Call(ctx, claimTool, nil)
		if err != nil {
			return err
		}
		if rejected {
			return errors.New("MCP task claim was rejected")
		}
		var task assignment
		if err := json.Unmarshal([]byte(raw), &task); err != nil {
			return errors.New("MCP task claim did not return an assignment object")
		}
		if task != (assignment{}) {
			if strings.TrimSpace(task.TaskID) == "" || strings.TrimSpace(task.RunID) == "" || strings.TrimSpace(task.Instructions) == "" || strings.TrimSpace(task.LeaseID) == "" {
				return errors.New("MCP assignment requires taskId, runId, leaseId and instructions")
			}
			prompt := systemPrompt
			if task.RunID == w.RunPrompt.RunID {
				prompt = w.RunPrompt.SystemPrompt
			}
			summary, err := runAssignment(ctx, model, prompt, client, task)
			if err != nil {
				return err
			}
			w.Logger.InfoContext(ctx, "agent completed task tool loop", "role", w.Role, "runId", task.RunID,
				"provider", summary.Provider, "requestedModel", summary.RequestedModel, "responseModels", summary.ResponseModels)
		}
		if !wait(ctx, w.Interval) {
			return nil
		}
	}
	return nil
}

// The backend treats COMPLETED as a request to check durable business state.
// If model execution or that check fails, release only this assignment's lease.
func runAssignment(ctx context.Context, model llm.RunnerConfig, systemPrompt string, client *mcpclient.Client, task assignment) (*llm.RunResult, error) {
	// The worker attaches the lease to every call outside the model loop.
	promptTask := task
	promptTask.LeaseID = ""
	prompt, err := json.Marshal(promptTask)
	if err != nil {
		return nil, err
	}
	summary, runErr := executeAssignment(ctx, model, systemPrompt, client, task.LeaseID, string(prompt))
	failure := "MODEL_REQUEST_FAILED"
	if runErr == nil {
		runErr = finishAssignment(ctx, client, task, "COMPLETED", "")
		if runErr == nil {
			return summary, nil
		}
		failure = "COMPLETION_UNCERTAIN"
		if errors.Is(runErr, errOutcomeRejected) {
			failure = "MODEL_ENDED_EARLY"
		}
	}
	return summary, errors.Join(runErr, finishAssignment(ctx, client, task, "FAILED", failure))
}

func executeAssignment(ctx context.Context, model llm.RunnerConfig, systemPrompt string, client *mcpclient.Client, leaseID, raw string) (*llm.RunResult, error) {
	// Claiming may open task-specific tools. Discover again after the
	// server has bound the lease instead of retaining a preclaim list.
	boundTools, err := client.Tools(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(boundTools, func(tool mcpclient.Tool) bool { return tool.Name == finishTool }) {
		return nil, errors.New("actor's MCP scope does not expose finish_task")
	}
	specs := toolSpecs(boundTools, claimTool, finishTool)
	if len(specs) == 0 {
		return nil, errors.New("MCP did not expose tools for the claimed assignment")
	}
	for i := range specs {
		schema := specs[i].InputSchema
		if properties, ok := schema["properties"].(map[string]any); ok {
			delete(properties, "leaseId")
		}
		if required, ok := schema["required"].([]any); ok {
			schema["required"] = slices.DeleteFunc(required, func(field any) bool { return field == "leaseId" })
		}
	}
	model.Secrets = append(slices.Clone(model.Secrets), leaseID)
	return llm.RunToolLoop(ctx, model, systemPrompt, raw, specs, func(ctx context.Context, name string, args map[string]any) (string, bool, error) {
		boundArgs := make(map[string]any, len(args)+1)
		maps.Insert(boundArgs, maps.All(args))
		boundArgs["leaseId"] = leaseID
		return client.Call(ctx, name, boundArgs)
	})
}

func finishAssignment(ctx context.Context, client *mcpclient.Client, task assignment, outcome, failure string) error {
	// A cancelled worker still attempts its scoped release before shutdown.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	args := map[string]any{
		"taskId": task.TaskID, "runId": task.RunID, "leaseId": task.LeaseID, "outcome": outcome,
	}
	if failure != "" {
		args["failureCategory"] = failure
	}
	_, rejected, err := client.Call(finishCtx, finishTool, args)
	if err != nil {
		return err
	}
	if rejected {
		return errOutcomeRejected
	}
	return nil
}

func toolSpecs(tools []mcpclient.Tool, exclude ...string) []llm.ToolSpec {
	specs := make([]llm.ToolSpec, 0, len(tools))
	for _, tool := range tools {
		if !slices.Contains(exclude, tool.Name) {
			specs = append(specs, llm.ToolSpec{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
		}
	}
	return specs
}

func wait(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
