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
	ID        string `json:"productId"`
	UnitPrice int64  `json:"unitPriceCents"`
}

func CatalogItems() []CatalogItem { return []CatalogItem{{"P1", 80000}, {"P2", 120000}} }
