package gateway

import (
	"context"
	"strings"

	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
	"grad/protocol/registry"
)

// Shared challenge wire protocol DTOs from grad/protocol.
type (
	ChallengeRequest  = protocol.ChallengeRequest
	ChallengeResponse = protocol.ChallengeResponse
)

// CreateChallenge validates the request, mints a fresh cryptographic nonce and short-lived
// challenge row bound to actor, taskId, requestHash, and audience, and persists it.
func (s *Service) CreateChallenge(ctx context.Context, req ChallengeRequest) (*ChallengeResponse, error) {
	if strings.TrimSpace(req.Actor) == "" || strings.TrimSpace(req.TaskID) == "" || !hex64Re.MatchString(req.RequestHash) {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "actor, taskId, and lowercase 64-hex requestHash are required")
	}

	nonce, err := protocol.GenerateNonce()
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "generate challenge nonce", err)
	}
	issuedAt := s.now().Unix()
	expiresAt := issuedAt + ChallengeTTLSeconds
	challengeID := "urn:grad:challenge:" + protocol.NewUUID()

	challenge := gatewaymodel.Challenge{
		ChallengeContext: protocol.ChallengeContext{
			ChallengeID: challengeID, Nonce: nonce, Audience: s.cfg.Audience, IssuedAt: issuedAt, ExpiresAt: expiresAt,
		},
		Actor: req.Actor, TaskID: req.TaskID, RequestHash: req.RequestHash,
	}
	if err := s.store.InsertChallenge(ctx, challenge); err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "insert challenge", err)
	}

	return &ChallengeResponse{
		ChallengeID: challengeID,
		Nonce:       nonce,
		Audience:    s.cfg.Audience,
		IssuedAt:    issuedAt,
		ExpiresAt:   expiresAt,
	}, nil
}
