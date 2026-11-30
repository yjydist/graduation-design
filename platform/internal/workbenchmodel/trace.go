package workbenchmodel

// BoundedTrace sanitizes trace so only allowlisted tool names and bounded business references are persisted.
func BoundedTrace(trace ToolTrace) ToolTrace {
	out := ToolTrace{
		Step:       trace.Step,
		ToolName:   trace.ToolName,
		IsError:    trace.IsError,
		DurationMs: trace.DurationMs,
	}
	switch out.ToolName {
	case "inspect_wallet", "delegate_grant", "request_quote", "create_order", "reconcile_order", "model_result":
	default:
		out.ToolName = "unknown_tool"
	}
	out.Output = make(map[string]any)
	for _, key := range []string{
		"decision", "decisionId", "quoteId", "orderId", "caseId", "outcome", "anchored", "actionStatus",
		"totalAmountMinor", "currency", "errorCode", "code", "statusCode", "historicalStatus",
		"provider", "requestedModel", "responseModel",
	} {
		if value, ok := trace.Output[key]; ok {
			switch v := value.(type) {
			case string:
				if len(v) <= 200 {
					out.Output[key] = v
				}
			case bool, float64, int, int64:
				out.Output[key] = v
			}
		}
	}
	var key string
	var reference any
	switch out.ToolName {
	case "delegate_grant":
		key = "grantId"
		grant, _ := trace.Output["grant"].(map[string]any)
		reference = grant[key]
	case "create_order":
		key = "actionId"
		reference = trace.Output[key]
	case "reconcile_order":
		key = "decisionId"
		reference = trace.Output["creationDecisionId"]
	}
	if id, ok := reference.(string); ok && id != "" && len(id) <= 200 {
		out.Output[key] = id
	}
	return out
}

func BoundedTraces(traces []ToolTrace) []ToolTrace {
	if len(traces) == 0 {
		return nil
	}
	out := make([]ToolTrace, 0, len(traces))
	for _, trace := range traces {
		out = append(out, BoundedTrace(trace))
	}
	return out
}
