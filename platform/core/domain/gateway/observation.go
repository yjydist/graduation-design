package gateway

import (
	"context"

	"grad/platform/internal/gatewaymodel"
)

type ChallengeObservation = gatewaymodel.ChallengeObservation
type BusinessKeyObservation = gatewaymodel.BusinessKeyObservation
type CatalogPrice = gatewaymodel.CatalogPrice
type TrustedContext = gatewaymodel.TrustedContext
type CommittedOrder = gatewaymodel.CommittedOrder
type TaskObservation = gatewaymodel.TaskObservation

// Observer exposes committed gateway facts for one deployment. An empty taskId
// lists all tasks. A task with no current risk observation returns nil, nil.
type Observer interface {
	ReadTask(ctx context.Context, taskID string) (TaskObservation, error)
	ListDecisions(ctx context.Context, taskID string) ([]DecisionRecord, error)
	ListChallenges(ctx context.Context, taskID string) ([]ChallengeObservation, error)
	ListQuotes(ctx context.Context, taskID string) ([]QuotePayload, error)
	ListOrders(ctx context.Context, taskID string) ([]OrderPayload, error)
	ListBusinessKeys(ctx context.Context, taskID string) ([]BusinessKeyObservation, error)
	ListCatalogPrices(ctx context.Context) ([]CatalogPrice, error)
	GetTrustedContext(ctx context.Context, taskID string) (*TrustedContext, error)
}

// Observations gives an operator or experiment read-only access to gateway facts.
func (s *Service) Observations() Observer {
	return s.store
}
