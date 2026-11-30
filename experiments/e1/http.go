package e1

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"

	"grad/experiments/harness"
	"grad/platform/adapter/gatewayclient"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/policy"
	"grad/platform/core/domain/wallet"
	"grad/protocol"
)

func (e *e1Trial) ensureTaskContextNormal(ctx context.Context, taskID string, now int64) (int64, error) {
	current, err := e.gatewayService.Observations().GetTrustedContext(ctx, taskID)
	if err != nil {
		return 0, err
	}
	var version int64
	if current != nil {
		version = current.ContextVersion
	}
	updated, err := e.gatewayService.UpdateContext(ctx, taskID, domgw.ContextUpdateRequest{
		ExpectedContextVersion: version,
		SourceID:               domgw.DefaultContextSourceID,
		ObservedAt:             now - 1,
		RiskLevel:              policy.RiskNormal,
		AccessDeadline:         e.fixtures.RPTask.EXP,
	})
	if err != nil {
		return 0, err
	}
	return updated.ContextVersion, nil
}

func challengeContext(challenge protocol.ChallengeResponse) protocol.ChallengeContext {
	return protocol.ChallengeContext{
		ChallengeID: challenge.ChallengeID,
		Nonce:       challenge.Nonce, Audience: challenge.Audience,
		IssuedAt: challenge.IssuedAt, ExpiresAt: challenge.ExpiresAt,
	}
}

func (e *e1Trial) buildLeafExecutePackage(ctx context.Context, mode *e1Mode, handler http.Handler, req protocol.AccessRequest, spec protocol.TaskSpec,
	priv *ecdsa.PrivateKey, keyID, presentation string, anc []protocol.AncestorCredential, grants []string,
	paths []protocol.TrustPathEntry, now int64) (protocol.AccessEvidencePackage, domgw.ChallengeResponse, error) {
	hash, err := req.Hash(false)
	if err != nil {
		return protocol.AccessEvidencePackage{}, domgw.ChallengeResponse{}, err
	}
	ctx = harness.WithGatewayObservation(ctx, e.observation(mode))
	client := gatewayclient.New(gatewayclient.Config{Handler: harness.GatewayObserver(handler)})
	challenge, err := client.CreateChallenge(ctx, protocol.ChallengeRequest{Actor: req.Actor, TaskID: req.TaskID, RequestHash: hash})
	if err != nil {
		return protocol.AccessEvidencePackage{}, domgw.ChallengeResponse{}, err
	}
	pkg := protocol.AccessEvidencePackage{Request: req, TaskSpec: spec, ChallengeID: challenge.ChallengeID, AncestorCredentials: anc, Grants: grants, TrustPaths: paths}
	_, _, err = protocol.AssembleAccessEvidencePackage(&pkg, presentation, keyID, priv, challengeContext(*challenge), now, false)
	return pkg, *challenge, err
}

func (e *e1Trial) executePackage(ctx context.Context, mode *e1Mode, handler http.Handler, pkg protocol.AccessEvidencePackage) (int, string, *domgw.ExecuteResponse, error) {
	var observed harness.GatewayExchange
	record := e.observation(mode)
	ctx = harness.WithGatewayObservation(ctx, func(exchange harness.GatewayExchange) {
		observed = exchange
		record(exchange)
	})
	client := gatewayclient.New(gatewayclient.Config{Handler: harness.GatewayObserver(handler)})
	output, err := client.ExecuteAccess(ctx, pkg)
	if err != nil {
		var failure *wallet.GatewayFailure
		if errors.As(err, &failure) && observed.Code != "" && observed.Status >= 400 {
			return observed.Status, observed.Code, &domgw.ExecuteResponse{}, nil
		}
		return observed.Status, observed.Code, nil, fmt.Errorf("execute gateway request: %w", err)
	}
	return observed.Status, observed.Code, output, nil
}
