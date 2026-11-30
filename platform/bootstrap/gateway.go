package bootstrap

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/core/dao"
	"grad/platform/core/domain/gateway"
)

// PrepareGatewayDatabase migrates the shared database and seeds default prices for a deployment.
func PrepareGatewayDatabase(ctx context.Context, db *pgxpool.Pool, deploymentID, supplierID string) error {
	if db == nil {
		return errors.New("gateway database pool is required")
	}
	if err := dao.Up(ctx, db); err != nil {
		return err
	}
	if deploymentID == "" {
		return nil
	}
	return gateway.EnsureCatalogPrices(ctx, dao.NewGatewayRepository(db, deploymentID), supplierID)
}
