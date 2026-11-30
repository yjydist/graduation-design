package bootstrap

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"time"

	"grad/platform/agent/llm"
	"grad/platform/agent/orchestrator"
	"grad/platform/core/domain/dispatch"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/procurement"
	"grad/platform/core/domain/wallet"
	svcmcp "grad/platform/service/mcp"
	"grad/protocol"
	"grad/protocol/registry"
)

type draftAdvisorAdapter struct {
	runner      llm.RunnerConfig
	delegateDID string
}

func (a *draftAdvisorAdapter) SuggestDraft(ctx context.Context, message string, previous *procurement.Draft) (procurement.Draft, string, error) {
	prior, err := json.Marshal(previous)
	if err != nil {
		return procurement.Draft{}, "", err
	}
	callCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	catalog := domgw.DefaultCatalogPrices(defaultSupplierID)
	items := make([]orchestrator.DraftCatalogItem, 0, len(catalog))
	for _, row := range catalog {
		items = append(items, orchestrator.DraftCatalogItem{ProductID: row.ProductID, UnitPriceMinor: row.UnitPriceMinor})
	}
	suggestion, err := orchestrator.SuggestDraft(callCtx, a.runner, message, string(prior), orchestrator.DraftPromptSpec{
		SupplierID:         defaultSupplierID,
		Currency:           defaultCurrency,
		Catalog:            items,
		DefaultProductID:   domgw.DefaultProductID,
		DefaultQuantity:    1,
		DefaultMode:        protocol.ModeResourcePreauthorized,
		DefaultAmountMinor: procurement.DefaultDraftAmountMinor,
		DefaultMinutes:     int64(procurement.DefaultDraftLifetime / time.Minute),
		MaxMinutes:         int64(procurement.MaxDraftLifetime / time.Minute),
	})
	if err != nil {
		return procurement.Draft{}, "", err
	}
	// Convert minutes without wrapping hostile values into a valid expiration.
	if suggestion.DurationMinutes > math.MaxInt64/int64(time.Minute) || suggestion.DurationMinutes < math.MinInt64/int64(time.Minute) {
		return procurement.Draft{}, "", registry.NewError(registry.ErrCodeInvalidSchema, "draft duration cannot be represented")
	}
	return procurement.Draft{
		ProductID:      suggestion.ProductID,
		Quantity:       suggestion.Quantity,
		Mode:           suggestion.Mode,
		MaxAmountMinor: suggestion.MaxAmountMinor,
		ExpiresAt:      time.Now().Add(time.Duration(suggestion.DurationMinutes) * time.Minute).Unix(),
		DelegateDID:    a.delegateDID,
		Description:    suggestion.Description,
	}, suggestion.Reply, nil
}

type delegateRunnerAdapter struct {
	runner llm.RunnerConfig
}

func (a *delegateRunnerAdapter) RunDelegate(ctx context.Context, ops *wallet.BoundOperations, req procurement.DelegateRunInput) (procurement.ModelRunResult, error) {
	cfg := a.runner
	if req.OnToolTrace != nil {
		cfg.OnToolTrace = func(t llm.ToolTrace) { req.OnToolTrace(toProcurementTrace(t)) }
	}
	server, err := svcmcp.NewBoundMCPServer(ops)
	if err != nil {
		return procurement.ModelRunResult{}, err
	}
	res, err := orchestrator.RunDelegateTask(ctx, orchestrator.MCPConnection{Server: server}, cfg, orchestrator.DelegateTaskParams{
		TaskID:            req.TaskID,
		AuthorizationMode: req.Mode,
		ParentGrantID:     req.ParentGrantID,
		ChildGrantID:      req.ChildGrantID,
		SubjectActor:      "B1",
		SubjectDID:        req.RecipientDID,
		MaxAmountMinor:    req.MaxAmountMinor,
		RemainingDepth:    0,
	})
	return toProcurementModelResult(res), err
}

type executeRunnerAdapter struct {
	runner llm.RunnerConfig
}

func (a *executeRunnerAdapter) RunExecute(ctx context.Context, ops *wallet.BoundOperations, req dispatch.ExecuteRunInput) (procurement.ModelRunResult, error) {
	cfg := a.runner
	if req.OnToolTrace != nil {
		cfg.OnToolTrace = func(t llm.ToolTrace) { req.OnToolTrace(toProcurementTrace(t)) }
	}
	server, err := svcmcp.NewBoundMCPServer(ops)
	if err != nil {
		return procurement.ModelRunResult{}, err
	}
	res, err := orchestrator.RunExecuteTask(ctx, orchestrator.MCPConnection{Server: server}, cfg, orchestrator.ExecuteTaskParams{
		TaskID:            req.TaskID,
		AuthorizationMode: req.Mode,
		Actor:             "B1",
		GrantID:           req.GrantID,
		ProductID:         req.ProductID,
		Quantity:          req.Quantity,
		MaxAmountMinor:    req.MaxAmountMinor,
		Currency:          defaultCurrency,
		IdempotencyKey:    req.OrderKey,
	})
	return toProcurementModelResult(res), err
}

func toProcurementTrace(t llm.ToolTrace) procurement.ToolTrace {
	return procurement.ToolTrace{
		Step:       t.Step,
		ToolName:   t.ToolName,
		Arguments:  t.Arguments,
		Output:     t.Output,
		RawText:    t.RawText,
		IsError:    t.IsError,
		DurationMs: t.DurationMs,
	}
}

func toProcurementModelResult(res *llm.RunResult) procurement.ModelRunResult {
	if res == nil {
		return procurement.ModelRunResult{}
	}
	traces := make([]procurement.ToolTrace, len(res.ToolTraces))
	for i, t := range res.ToolTraces {
		traces[i] = toProcurementTrace(t)
	}
	return procurement.ModelRunResult{
		Summary:         res.FinalText,
		Traces:          traces,
		Provider:        res.Provider,
		RequestedModel:  res.RequestedModel,
		ResponseModels:  slices.Clone(res.ResponseModels),
		Steps:           res.Steps,
		TotalDurationMs: res.TotalDurationMs,
	}
}
