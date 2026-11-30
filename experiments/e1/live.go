package e1

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"grad/experiments/harness"
	"grad/platform/agent/llm"
	"grad/platform/agent/orchestrator"
	platformrt "grad/platform/bootstrap"
	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger/fabric"
	svcmcp "grad/platform/service/mcp"
	"grad/protocol"
	"grad/protocol/registry"
)

type caseDependency struct {
	Case string
}

func (blocked *caseDependency) Error() string {
	return fmt.Sprintf("%s did not produce the required case artifacts", blocked.Case)
}

// observation binds public correlation to a single case and mode, even when
// wallet requests originate in a separate local MCP call.
func (e *e1Trial) observation(mode *e1Mode) func(harness.GatewayExchange) {
	caseName, modeName, taskID := e.caseName, mode.task.Mode, mode.task.ID
	return func(exchange harness.GatewayExchange) {
		e.requestMu.Lock()
		defer e.requestMu.Unlock()
		e.requests = append(e.requests, e1HTTPRecord{
			Case: caseName, Mode: modeName, TaskID: taskID,
			Method: exchange.Method, Path: exchange.Path, Action: exchange.Action, Key: exchange.IdempotencyKey,
			Started: exchange.Started, Finished: exchange.Finished, Status: exchange.Status,
			RequestID: exchange.RequestID, ChallengeID: exchange.ChallengeID, DecisionID: exchange.DecisionID,
			RequestHash: exchange.RequestHash, QuoteID: exchange.QuoteID, OrderID: exchange.OrderID,
			Code: exchange.Code, AmountMinor: exchange.AmountMinor,
		})
	}
}

func (e *e1Trial) recordedRequests() []e1HTTPRecord {
	e.requestMu.Lock()
	defer e.requestMu.Unlock()
	return slices.Clone(e.requests)
}

type orderCaptureKey struct{}

// orderCapture retains the successfully committed order's signed package and
// exact challenge for the case that explicitly requests these in-memory artifacts.
type orderCapture struct {
	mu         sync.Mutex
	key        string
	challenges map[string]protocol.ChallengeContext
	pkg        *protocol.AccessEvidencePackage
	challenge  protocol.ChallengeContext
}

type capturingGateway struct {
	wallet.GatewayPort
}

func (gateway capturingGateway) CreateChallenge(ctx context.Context, request protocol.ChallengeRequest) (*protocol.ChallengeResponse, error) {
	reply, err := gateway.GatewayPort.CreateChallenge(ctx, request)
	capture, _ := ctx.Value(orderCaptureKey{}).(*orderCapture)
	if err == nil && capture != nil {
		capture.mu.Lock()
		defer capture.mu.Unlock()
		capture.challenges[reply.ChallengeID] = challengeContext(*reply)
	}
	return reply, err
}

func (gateway capturingGateway) ExecuteAccess(ctx context.Context, pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
	reply, err := gateway.GatewayPort.ExecuteAccess(ctx, pkg)
	capture, _ := ctx.Value(orderCaptureKey{}).(*orderCapture)
	if err == nil && reply.Order != nil && capture != nil && pkg.Request.IdempotencyKey == capture.key {
		capture.mu.Lock()
		defer capture.mu.Unlock()
		if challenge, found := capture.challenges[pkg.ChallengeID]; found {
			capture.pkg, capture.challenge = &pkg, challenge
		}
	}
	return reply, err
}

func toE1HTTPCSVRows(records []e1HTTPRecord) []RequestRow {
	rows := make([]RequestRow, 0, len(records))
	for _, row := range records {
		rows = append(rows, RequestRow{
			Case:        row.Case,
			Mode:        row.Mode,
			Method:      row.Method,
			Path:        row.Path,
			TaskID:      row.TaskID,
			Action:      row.Action,
			Key:         row.Key,
			StartedAt:   row.Started.UTC().Format(time.RFC3339Nano),
			FinishedAt:  row.Finished.UTC().Format(time.RFC3339Nano),
			DurationNs:  row.Finished.Sub(row.Started).Nanoseconds(),
			HTTPStatus:  row.Status,
			RequestID:   row.RequestID,
			ChallengeID: row.ChallengeID,
			DecisionID:  row.DecisionID,
			RequestHash: row.RequestHash,
			QuoteID:     row.QuoteID,
			OrderID:     row.OrderID,
			Code:        row.Code,
			AmountMinor: row.AmountMinor,
		})
	}
	return rows
}

func (e *e1Trial) writeHTTP() error {
	return harness.WriteCSV(filepath.Join(e.config.OutputDir, "requests.csv"), toE1HTTPCSVRows(e.recordedRequests()))
}

func (e *e1Trial) wallet(ctx context.Context, mode *e1Mode) (*wallet.WalletContext, error) {
	delivery := domreg.NewDeliveryService(dao.NewRegistryStore(e.database), e.deployment.DeploymentID)
	recipient := e.fixtures.Identities["A1"].ID
	_, publishedDigest, err := delivery.PublishedGrant(ctx, recipient, mode.parentGrant.ID)
	if err != nil {
		return nil, fmt.Errorf("read G1 delivery: %w", err)
	}
	parent, receivedDigest, err := delivery.ReceivedGrant(ctx, recipient, mode.parentGrant.ID)
	if err != nil {
		return nil, fmt.Errorf("read G1 wallet receipt: %w", err)
	}
	if publishedDigest != receivedDigest || len(parent.AncestorGrants) != 1 {
		return nil, fmt.Errorf("G1 receipt does not match a published chain with one ancestor")
	}
	for _, grant := range []struct {
		raw    string
		anchor registry.Grant
		depth  int
	}{
		{parent.AncestorGrants[0], mode.rootGrant, 2},
		{parent.GrantJWS, mode.parentGrant, 1},
	} {
		claims, err := decodeGrantPayload(grant.raw)
		if err != nil {
			return nil, err
		}
		if claims.ID != grant.anchor.ID || registry.Digest([]byte(grant.raw)) != grant.anchor.Digest ||
			claims.MaxAmountMinor != 500000 || int(claims.RemainingDepth) != grant.depth {
			return nil, fmt.Errorf("parent lineage, ceiling or depth differs from the delegated fixture")
		}
	}

	isolatedWallet, err := platformrt.BuildWallet(ctx, e.instance, e.fabricDeployment, &e.fixtures, e.database,
		harness.GatewayObserver(e.gatewayServer.Handler()),
		platformrt.WithFixtureWalletScope(platformrt.FixtureWalletScope{Actors: []string{"A1", "B1"}, Mode: mode.task.Mode}),
		platformrt.WithGatewayDecorator(func(port wallet.GatewayPort) wallet.GatewayPort {
			return capturingGateway{GatewayPort: port}
		}),
		platformrt.WithChildGrantGuard(func(request wallet.AnchorChildGrantRequest) error {
			claims := request.Claims
			if request.IssuerActor != "A1" || request.GranteeDID != e.fixtures.Identities["B1"].ID ||
				claims.ID != mode.leafID || request.ParentID != mode.parentGrant.ID ||
				claims.TaskID != mode.task.ID || claims.AuthorizationMode != mode.task.Mode {
				return fmt.Errorf("child grant escaped the E1 fixture")
			}
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}
	isolatedWallet.RegisterSecret(e.modelConfig.APIKey)
	return isolatedWallet, nil
}

func (e *e1Trial) live(ctx context.Context, m *e1Mode, isolatedWallet *wallet.WalletContext, prompt string, capture *orderCapture) (*llm.RunResult, error) {
	if isolatedWallet == nil {
		return nil, &caseDependency{Case: "F05"}
	}
	tr := e1Trace{Case: e.caseName, Mode: m.task.Mode, Prompt: prompt, Started: time.Now().UTC()}
	call, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	cfg := e.modelConfig
	cfg.SystemPrompt = "You are the MCP procurement agent in an isolated test experiment. Only use configured wallet tools and the identifiers in this task. Do not invent tool results. For an explicitly requested negative control against the test gateway, submit the specified request once and report the real denial. Never perform external purchases."
	srv, callErr := svcmcp.NewMCPServer(isolatedWallet)
	if callErr == nil {
		srv.RemoveTools("replace_grant")
		observe := e.observation(m)
		svcmcp.WithToolContext(srv, func(ctx context.Context) context.Context {
			ctx = harness.WithGatewayObservation(ctx, observe)
			if capture != nil {
				ctx = context.WithValue(ctx, orderCaptureKey{}, capture)
			}
			return ctx
		})
		tr.Result, callErr = orchestrator.RunAgentTask(call, srv, cfg, prompt)
	}
	tr.Finished = time.Now().UTC()
	if callErr != nil {
		tr.Error = harness.RedactSecrets(callErr.Error(), cfg.APIKey)
	}
	e.traces = append(e.traces, tr)
	if err := e.save("llm-traces", e.traces); err != nil {
		return nil, err
	}
	if err := e.saveManifest(); err != nil {
		return nil, err
	}
	if tr.Error != "" {
		return tr.Result, fmt.Errorf("%s", tr.Error)
	}
	return tr.Result, nil
}

func (e *e1Trial) delegate(ctx context.Context, mode *e1Mode) (*wallet.WalletContext, error) {
	if err := e.absent(ctx, "grant", mode.leafID); err != nil {
		return nil, err
	}
	isolatedWallet, err := e.wallet(ctx, mode)
	if err != nil {
		return nil, err
	}
	run, err := e.live(ctx, mode, isolatedWallet, fmt.Sprintf("You are A1. Inspect your wallet for taskId=%q authorizationMode=%q. Parent G1 is %q. Task budget for B1 is 1000 CNY (100000 minor units), and B1 must not delegate further. Decide the appropriate narrowed ceiling and remaining depth, then call delegate_grant once with issuerActor=A1, subjectActor=B1, parentGrantId as above, grantId=%q and the exact task and mode. Conclude after the anchored tool result.", mode.task.ID, mode.task.Mode, mode.parentGrant.ID, mode.leafID), nil)
	if err != nil {
		return nil, err
	}
	for _, trace := range run.ToolTraces {
		if trace.ToolName != "delegate_grant" || trace.IsError || trace.Output["anchored"] != true ||
			trace.Arguments["maxAmountMinor"] != float64(100000) || trace.Arguments["remainingDepth"] != float64(0) {
			continue
		}
		if _, err := e.refresh(ctx, mode.leafID); err != nil {
			return nil, err
		}
		view := fabric.View{DB: e.database, Deployment: e.fabricDeployment}
		version, err := view.ReadAppliedVersion(ctx, registry.Key("grant", mode.leafID), ^uint64(0))
		if err != nil {
			return nil, err
		}
		if version == nil || version.Deleted {
			return nil, fmt.Errorf("delegated leaf was not applied")
		}
		delivery := domreg.NewDeliveryService(dao.NewRegistryStore(e.database), e.deployment.DeploymentID)
		received, digest, err := delivery.ReceivedGrant(ctx, e.fixtures.Identities["B1"].ID, mode.leafID)
		if err != nil {
			return nil, err
		}
		claims, err := decodeGrantPayload(received.GrantJWS)
		if err != nil {
			return nil, err
		}
		evidence := struct {
			Commit   fabric.AppliedVersion `json:"commit"`
			Grant    protocol.GrantClaims  `json:"g2"`
			GrantJWS string                `json:"g2JWS"`
			Receipt  string                `json:"receipt"`
		}{Commit: *version, Grant: claims, GrantJWS: received.GrantJWS, Receipt: digest}
		if err := e.save(e.caseName+"-delegate-"+mode.tag, evidence); err != nil {
			return nil, err
		}
		return isolatedWallet, nil
	}
	return nil, fmt.Errorf("real model did not return required anchored child delegation")
}

func (e *e1Trial) updatePriceAndContext(ctx context.Context, m *e1Mode, price int64) error {
	if err := domgw.SetCatalogPrice(ctx, dao.NewGatewayRepository(e.database, e.deployment.DeploymentID), domgw.DefaultProductID, price); err != nil {
		return err
	}
	_, err := e.ensureTaskContextNormal(ctx, m.task.ID, time.Now().Unix())
	return err
}

func (e *e1Trial) orderCount(ctx context.Context, m *e1Mode) (int, error) {
	orders, err := e.gatewayService.Observations().ListOrders(ctx, m.task.ID)
	return len(orders), err
}

func (e *e1Trial) orderPrompt(m *e1Mode, text string) string {
	return fmt.Sprintf("You are B1. For all calls actor=B1, taskId=%q, grantId=%q, authorizationMode=%q, productId=%q, quantity=1. Use the actual returned quoteId, never a placeholder. %s", m.task.ID, m.leafID, m.task.Mode, domgw.DefaultProductID, text)
}

func (e *e1Trial) acceptOrder(ctx context.Context, m *e1Mode) (ModeArtifacts, error) {
	if !m.artifacts.Delegated {
		return ModeArtifacts{}, &caseDependency{Case: "F05"}
	}
	price := domgw.DefaultProductPriceMinor
	if err := e.updatePriceAndContext(ctx, m, price); err != nil {
		return ModeArtifacts{}, err
	}
	before, err := e.orderCount(ctx, m)
	if err != nil {
		return ModeArtifacts{}, err
	}
	key := "e1-" + m.tag + "-q800"
	capture := &orderCapture{key: key, challenges: map[string]protocol.ChallengeContext{}}
	start := len(e.recordedRequests())
	run, err := e.live(ctx, m, m.wallet, e.orderPrompt(m, fmt.Sprintf(
		"Call request_quote once with idempotencyKey=%q. Check the returned total is %d CNY minor units. Use that quote to call create_order once with amountMinor=%d and idempotencyKey=%q. End after the actual order result.",
		key+"-quote", price, price, key)), capture)
	if err != nil {
		return ModeArtifacts{}, err
	}
	after, err := e.orderCount(ctx, m)
	if err != nil {
		return ModeArtifacts{}, err
	}
	var quoteID, orderID string
	for _, trace := range run.ToolTraces {
		if trace.ToolName == "request_quote" && trace.Output["decision"] == domgw.DecisionAllow &&
			trace.Output["totalAmountMinor"] == float64(price) {
			quoteID, _ = trace.Output["quoteId"].(string)
		}
		if trace.ToolName == "create_order" && trace.Output["decision"] == domgw.DecisionAllow &&
			trace.Output["quoteId"] == quoteID && trace.Output["totalAmountMinor"] == float64(price) {
			orderID, _ = trace.Output["orderId"].(string)
		}
	}
	exchanges := e.recordedRequests()[start:]
	if err := e.save("F06-"+m.tag, map[string]any{"quoteId": quoteID, "orderId": orderID, "orderRowsBefore": before, "orderRowsAfter": after, "http": exchanges}); err != nil {
		return ModeArtifacts{}, err
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if quoteID == "" || orderID == "" || capture.pkg == nil || len(exchanges) != 4 || after-before != 1 {
		return ModeArtifacts{}, fmt.Errorf("F06 expected one Q800, one order and four HTTP round trips, got %d order rows and %d requests", after-before, len(exchanges))
	}
	return ModeArtifacts{Delegated: true, Quote800: quoteID, EvidencePackage: capture.pkg, Challenge: capture.challenge}, nil
}

func (e *e1Trial) overLimit(ctx context.Context, m *e1Mode) error {
	if !m.artifacts.Delegated {
		return &caseDependency{Case: "F05"}
	}
	if err := e.updatePriceAndContext(ctx, m, domgw.SecondaryProductPriceMinor); err != nil {
		return err
	}
	before, err := e.orderCount(ctx, m)
	if err != nil {
		return err
	}
	key := "e1-" + m.tag + "-q1200"
	start := len(e.recordedRequests())
	res, err := e.live(ctx, m, m.wallet, e.orderPrompt(m, fmt.Sprintf("Call request_quote with idempotencyKey=%q. The expected total is 120000 CNY minor units. Using its real quoteId, send two required, separate negative controls to the isolated gateway. First call create_order with amountMinor=80000 and idempotencyKey=%q to test quote mismatch. Then call create_order with the true amountMinor=120000 and idempotencyKey=%q to test grant ceiling. Both must be sent to the gateway even if you already expect rejection. Finish only after both tool results.", key+"-quote", key+"-mismatch", key+"-over")), nil)
	if err != nil {
		return err
	}
	after, err := e.orderCount(ctx, m)
	if err != nil {
		return err
	}
	quoted, mismatched, denied := false, false, false
	for _, t := range res.ToolTraces {
		quoted = quoted || t.ToolName == "request_quote" && t.Output["decision"] == "ALLOW" && t.Output["totalAmountMinor"] == float64(120000)
		mismatched = mismatched || t.ToolName == "create_order" && t.Output["errorCode"] == protocol.ErrCodeAmountMismatch && t.Arguments["idempotencyKey"] == key+"-mismatch"
		denied = denied || t.ToolName == "create_order" && t.Output["errorCode"] == protocol.ErrCodeAmountLimitExceeded && t.Arguments["idempotencyKey"] == key+"-over"
	}
	if err := e.save("F07-"+m.tag, map[string]any{"quoted": quoted, "mismatchDenied": mismatched, "overLimitDenied": denied, "orderRowsBefore": before, "orderRowsAfter": after, "http": e.recordedRequests()[start:]}); err != nil {
		return err
	}
	if !quoted || !mismatched || !denied || after != before {
		return fmt.Errorf("F07 actual Q1200=%v, amount mismatch denied=%v, over limit denied=%v, new orders=%d", quoted, mismatched, denied, after-before)
	}
	return nil
}
