package gateway

import (
	"context"
	"fmt"
	"strings"
)

// CatalogStore persists catalog prices for the deployment.
type CatalogStore interface {
	PutCatalogPrice(context.Context, CatalogPrice) error
	SetCatalogPrice(context.Context, string, int64) (bool, error)
}

// DefaultCatalogPrices describes the products and indicative prices provisioned for a new catalog.
func DefaultCatalogPrices(supplierID string) []CatalogPrice {
	if strings.TrimSpace(supplierID) == "" {
		supplierID = DefaultSupplierID
	}
	return []CatalogPrice{
		{ProductID: DefaultProductID, SupplierID: supplierID, Currency: DefaultCurrency, UnitPriceMinor: DefaultProductPriceMinor},
		{ProductID: SecondaryProductID, SupplierID: supplierID, Currency: DefaultCurrency, UnitPriceMinor: SecondaryProductPriceMinor},
	}
}

// EnsureCatalogPrices provisions missing default prices without changing existing items.
func EnsureCatalogPrices(ctx context.Context, store CatalogStore, supplierID string) error {
	for _, price := range DefaultCatalogPrices(supplierID) {
		if err := store.PutCatalogPrice(ctx, price); err != nil {
			return fmt.Errorf("seed catalog price %s: %w", price.ProductID, err)
		}
	}
	return nil
}

// SetCatalogPrice updates an existing product without affecting issued quotes.
func SetCatalogPrice(ctx context.Context, store CatalogStore, productID string, price int64) error {
	if price <= 0 {
		return fmt.Errorf("catalog unit price must be positive")
	}
	updated, err := store.SetCatalogPrice(ctx, productID, price)
	if err != nil {
		return fmt.Errorf("set catalog price for %s: %w", productID, err)
	}
	if !updated {
		return fmt.Errorf("catalog product %s not found", productID)
	}
	return nil
}
