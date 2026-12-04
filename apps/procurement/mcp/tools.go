package mcp

import (
	"encoding/json"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"grad/procurement/domain"
	"grad/protocol/registry"
)

type toolBinding struct {
	tool   sdk.Tool
	decode func(json.RawMessage) (domain.ToolCommand, error)
}

var toolBindings = []toolBinding{
	bind[domain.InspectWalletArgs](domain.InspectWalletTool, "Inspect the bound grant and its effective spending limit within the authenticated task."),
	bind[domain.DelegateGrantArgs](domain.DelegateGrantTool, "Sign and deliver an attenuated child grant for the confirmed task."),
	bind[domain.ReplaceGrantArgs](domain.ReplaceGrantTool, "Atomically revoke and replace the confirmed task's child grant."),
	bind[domain.RequestQuoteArgs](domain.RequestQuoteTool, "Obtain a binding quote for the confirmed task. Repeat the same request if the quote response is lost."),
	bind[domain.CreateOrderArgs](domain.CreateOrderTool, "Submit the binding quote through the wallet's durable order intent."),
	bind[domain.ReconcileOrderArgs](domain.ReconcileOrderTool, "Stop delayed sends and register an unknown order outcome. Repeat for the same task to read its reconciliation receipt."),
	bind[domain.ClaimTaskArgs](domain.ClaimTaskTool, "Claim an eligible pending task for this authenticated actor."),
	bind[domain.FinishTaskArgs](domain.FinishTaskTool, "Complete only a verified durable business outcome or release this actor's task lease using the leaseId from claim_task."),
	bind[domain.ListTasksArgs](domain.ListTasksTool, "List tasks visible to the authenticated subject."),
	bind[domain.ListEvidenceArgs](domain.ListEvidenceTool, "Read evidence for an authorized procurement run."),
	bind[domain.GetAuthorityArgs](domain.GetAuthorityTool, "Read the current domain's registered delegation authority."),
	bind[domain.GetDecisionArgs](domain.GetDecisionTool, "Read a procurement decision visible to this user or auditor."),
	bind[domain.GetRunProgressArgs](domain.GetRunProgressTool, "Read the original run's current execution phase, retry availability and confirmed business result."),
	bind[domain.ProposePurchaseArgs](domain.ProposePurchaseTool, "Prepare a purchase card for the buyer to review. Explicit confirmation in the workbench is required to submit it."),
	bind[domain.ProposeRunArgs](domain.ProposeRunTool, "Prepare a card for the buyer to control an existing run. Use only the run ID supplied or found through the buyer's tools."),
	bind[domain.ProposeAuthorityArgs](domain.ProposeAuthorityTool, "Prepare a card to change the local purchasing authority. The administrator must confirm it in the workbench."),
	bind[domain.ProposeAuditArgs](domain.ProposeAuditTool, "Prepare a card to review a registered reconciliation case. The auditor must confirm it in the workbench."),
}

func bind[Args any](name domain.ToolName, description string) toolBinding {
	schema, err := jsonschema.For[Args](nil)
	if err != nil {
		panic(err)
	}
	return toolBinding{
		tool: sdk.Tool{Name: string(name), Description: description, InputSchema: schema},
		decode: func(raw json.RawMessage) (domain.ToolCommand, error) {
			if len(raw) == 0 {
				raw = json.RawMessage(`{}`)
			}
			var args Args
			if err := registry.DecodeStrictJSON(raw, &args); err != nil {
				return domain.ToolCommand{}, err
			}
			return domain.ToolCommand{Name: name, Arguments: args}, nil
		},
	}
}
