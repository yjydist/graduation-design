package gateway

import (
	"context"

	"grad/protocol"
	"grad/protocol/registry"
)

// HasOrderOutcomeCase reports whether a registered order_outcome_cases row matches
// the exact (deployment_id, case_id, actor, task_id, request_hash) binding.
func (s *Service) HasOrderOutcomeCase(ctx context.Context, caseID, actor, taskID, requestHash string) (bool, error) {
	if s == nil || s.store == nil {
		return false, registry.NewError(protocol.ErrCodeStateUnavailable, "gateway store unavailable")
	}
	exists, err := s.store.HasOutcomeCase(ctx, caseID, actor, taskID, requestHash)
	if err != nil {
		return false, registry.WrapError(protocol.ErrCodeStateUnavailable, "query order_outcome_cases", err)
	}
	return exists, nil
}
