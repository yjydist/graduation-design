package exp

import (
	"context"
	"errors"
	"fmt"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

type orderSource interface {
	OrdersForTask(context.Context, string) ([]procurement.Order, error)
}

// A partial read can prove an order exists, never that one is absent.
func taskOrders(ctx context.Context, source orderSource, task string) ([]procurement.Order, error) {
	orders, err := source.OrdersForTask(ctx, task)
	if orders == nil && err == nil {
		err = protocol.Reject(protocol.InvalidSchema, task)
	}
	for i, order := range orders {
		if order.TaskID != task || !protocol.ValidRecordID(order.ID) || !protocol.ValidRecordID(order.QuoteID) {
			return orders[:i], errors.Join(err, protocol.Reject(protocol.InvalidSchema, task))
		}
	}
	return orders, err
}

func checkDeniedOrders(ctx context.Context, source orderSource, task string, denied map[string]bool) error {
	orders, err := taskOrders(ctx, source, task)
	for _, order := range orders {
		if denied[order.QuoteID] {
			return errors.Join(fmt.Errorf("order committed for denied quote %s in task %s", order.QuoteID, task), err)
		}
	}
	return err
}
