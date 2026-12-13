// Package policy evaluates the embedded procurement rules.
package policy

import (
	"context"
	_ "embed"

	"grad/internal/protocol"

	"github.com/open-policy-agent/opa/v1/rego"
)

//go:embed procurement.rego
var procurementRules string

type Engine struct {
	query rego.PreparedEvalQuery
}

func New(ctx context.Context) (*Engine, error) {
	prepared, err := rego.New(rego.Query("data.grad.procurement.decision"),
		rego.Module("procurement.rego", procurementRules)).PrepareForEval(ctx)
	if err != nil {
		return nil, err
	}
	return &Engine{query: prepared}, nil
}

func (e *Engine) Authorize(ctx context.Context, input map[string]any) error {
	results, err := e.query.Eval(ctx, rego.EvalInput(input))
	if err != nil {
		return err
	}
	if len(results) != 1 || len(results[0].Expressions) != 1 {
		return protocol.Reject(protocol.PolicyDenied, "")
	}
	decision, _ := results[0].Expressions[0].Value.(map[string]any)
	if decision["code"] == "ALLOW" {
		return nil
	}
	reason, _ := decision["reason"].(string)
	return protocol.Deny(reason, "")
}
