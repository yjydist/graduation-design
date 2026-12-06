// Package policy evaluates the embedded procurement rules.
package policy

import (
	"context"
	_ "embed"

	"grad/internal/protocol"
	"grad/internal/service"

	"github.com/open-policy-agent/opa/v1/rego"
)

//go:embed procurement.rego
var procurement string

type Engine struct {
	query rego.PreparedEvalQuery
}

func New(ctx context.Context) (*Engine, error) {
	prepared, err := rego.New(rego.Query("data.grad.procurement.decision"),
		rego.Module("procurement.rego", procurement)).PrepareForEval(ctx)
	if err != nil {
		return nil, err
	}
	return &Engine{query: prepared}, nil
}

func (e *Engine) Authorize(ctx context.Context, input service.PolicyInput) error {
	results, err := e.query.Eval(ctx, rego.EvalInput(input))
	if err != nil {
		return err
	}
	if len(results) != 1 || len(results[0].Expressions) != 1 {
		return protocol.Reject(protocol.PolicyDenied, "")
	}
	code, _ := results[0].Expressions[0].Value.(string)
	switch code {
	case "ALLOW":
		return nil
	case protocol.AmountLimitExceeded:
		return protocol.Reject(code, "")
	default:
		return protocol.Reject(protocol.PolicyDenied, "")
	}
}
