// Package procurement defines the catalog operations used by the demo.
package procurement

import "grad/internal/protocol"

const (
	QuoteRead           = "quote.read"
	OrderCreate         = "order.create"
	QuoteExpired        = "QUOTE_EXPIRED"
	AmountLimitExceeded = "AMOUNT_LIMIT_EXCEEDED"
)

type Attributes struct {
	Product  string `json:"productId,omitempty"`
	Quantity int64  `json:"quantity,omitempty"`
	QuoteID  string `json:"quoteId,omitempty"`
}

// ParseRequest validates the operation-specific fields before pricing or ordering.
func ParseRequest(req protocol.AccessRequest) (Attributes, error) {
	var a Attributes
	raw, err := protocol.MarshalCanonical(req.Attributes)
	if err != nil {
		return a, err
	}
	if err := protocol.Decode(raw, &a); err != nil {
		return a, err
	}
	switch req.Action {
	case QuoteRead:
		if a.Product != "" && a.Quantity > 0 && a.Quantity <= 10000 && a.QuoteID == "" && req.IdempotencyKey == "" {
			return a, nil
		}
	case OrderCreate:
		if a.Product == "" && a.Quantity == 0 && a.QuoteID != "" && req.IdempotencyKey != "" {
			return a, nil
		}
	}
	return a, protocol.Reject(protocol.InvalidSchema, req.TaskID)
}

type CatalogItem struct {
	ID         string `json:"productId"`
	Name       string `json:"name"`
	Resolution string `json:"resolution"`
	UnitPrice  int64  `json:"unitPriceCents"`
}

func CatalogItems() []CatalogItem {
	return []CatalogItem{
		{ID: "P1", Name: "标准显示器", Resolution: "1920x1080", UnitPrice: 80000},
		{ID: "P2", Name: "专业显示器", Resolution: "3840x2160", UnitPrice: 120000},
	}
}

func ProductPrice(id string) (int64, bool) {
	for _, item := range CatalogItems() {
		if item.ID == id {
			return item.UnitPrice, true
		}
	}
	return 0, false
}
