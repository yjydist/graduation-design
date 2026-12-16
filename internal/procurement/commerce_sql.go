package procurement

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"grad/internal/framework"
	"grad/internal/protocol"
)

// Commerce attaches catalog storage to a domain gateway. Both share the transaction that commits access.
type Commerce struct {
	framework.Store
	database commerceDatabase
}

type commerceDatabase interface {
	WithTx(context.Context, func(*sql.Tx) error) error
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	WithBusiness(func(*sql.Tx) framework.BusinessHandler) framework.Store
	DecisionHistory(context.Context, int64, int) ([]framework.Decision, int64, error)
}

func NewCommerce(ctx context.Context, storage commerceDatabase) (*Commerce, error) {
	err := storage.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS quotes (id TEXT PRIMARY KEY, actor TEXT NOT NULL, task_id TEXT NOT NULL, product TEXT NOT NULL, quantity INTEGER NOT NULL, total INTEGER NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS orders (
  id TEXT PRIMARY KEY, actor TEXT NOT NULL, task_id TEXT NOT NULL, action TEXT NOT NULL,
  idem TEXT NOT NULL, request_hash TEXT NOT NULL, quote TEXT NOT NULL REFERENCES quotes(id),
  total INTEGER NOT NULL, created INTEGER NOT NULL, UNIQUE(actor, task_id, action, idem)
);
CREATE UNIQUE INDEX IF NOT EXISTS orders_by_quote ON orders(quote);
CREATE INDEX IF NOT EXISTS orders_by_time ON orders(created);
CREATE INDEX IF NOT EXISTS orders_by_actor_time ON orders(actor,created);`)
		return err
	})
	if err != nil {
		return nil, err
	}
	access := storage.WithBusiness(func(tx *sql.Tx) framework.BusinessHandler {
		return func(ctx context.Context, req protocol.AccessRequest, audit framework.Decision) (framework.Operation, error) {
			return preparePurchase(ctx, tx, req, audit)
		}
	})
	return &Commerce{Store: access, database: storage}, nil
}

// preparePurchase reads the immutable quotation under the gateway write lock.
// The returned write is called only after policy and signed constraints pass.
func preparePurchase(ctx context.Context, tx *sql.Tx, req protocol.AccessRequest, audit framework.Decision) (framework.Operation, error) {
	attrs, err := ParseRequest(req)
	if err != nil {
		return framework.Operation{}, err
	}
	q := Quote{Actor: audit.Actor, TaskID: req.TaskID}
	var amount int64
	var apply func() (json.RawMessage, error)
	if req.Action == QuoteRead {
		price, ok := ProductPrice(attrs.Product)
		if !ok {
			return framework.Operation{}, protocol.Reject(protocol.InvalidSchema, req.TaskID)
		}
		q.ID, q.Product, q.Quantity, q.Total, q.Expires = protocol.GenerateNonce(), attrs.Product, attrs.Quantity, price*attrs.Quantity, audit.CreatedAt+30
		apply = func() (json.RawMessage, error) {
			_, err := tx.ExecContext(ctx, "INSERT INTO quotes VALUES(?,?,?,?,?,?,?)", q.ID, q.Actor, q.TaskID, q.Product, q.Quantity, q.Total, q.Expires)
			if err != nil {
				return nil, err
			}
			return json.Marshal(q)
		}
	} else {
		var used bool
		err := tx.QueryRowContext(ctx, `SELECT id,actor,task_id,product,quantity,total,expires,EXISTS(SELECT 1 FROM orders WHERE quote=quotes.id) FROM quotes WHERE id=?`, attrs.QuoteID).Scan(&q.ID, &q.Actor, &q.TaskID, &q.Product, &q.Quantity, &q.Total, &q.Expires, &used)
		if errors.Is(err, sql.ErrNoRows) {
			return framework.Operation{}, protocol.Reject(protocol.Unauthorized, attrs.QuoteID)
		}
		if err != nil {
			return framework.Operation{}, err
		}
		if q.Actor != audit.Actor || q.TaskID != req.TaskID {
			return framework.Operation{}, protocol.Reject(protocol.Unauthorized, q.ID)
		}
		if audit.CreatedAt >= q.Expires {
			return framework.Operation{}, protocol.Deny(QuoteExpired, q.ID)
		}
		amount = q.Total
		apply = func() (json.RawMessage, error) {
			if used {
				return nil, protocol.Reject(protocol.StateConflict, q.ID)
			}
			order := Order{
				ID: protocol.GenerateNonce(), Actor: q.Actor, TaskID: q.TaskID, QuoteID: q.ID,
				RequestHash: audit.RequestHash, Total: q.Total, CreatedAt: audit.CreatedAt,
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO orders VALUES(?,?,?,?,?,?,?,?,?)", order.ID, order.Actor, order.TaskID,
				req.Action, req.IdempotencyKey, order.RequestHash, order.QuoteID, order.Total, order.CreatedAt)
			if err != nil {
				return nil, err
			}
			return json.Marshal(order)
		}
	}
	return framework.Operation{Facts: protocol.Attributes{"amount": amount, "total": q.Total, "product": q.Product, "quantity": q.Quantity}, Apply: apply}, nil
}

func (d *Commerce) Orders(ctx context.Context, actor string) ([]Order, error) {
	const recent = "ORDER BY created DESC,rowid DESC LIMIT 200"
	if actor == "" {
		orders, _, err := d.readOrders(ctx, 200, recent)
		return orders, err
	}
	orders, _, err := d.readOrders(ctx, 200, "WHERE actor=? "+recent, actor)
	return orders, err
}

func (d *Commerce) DecisionHistory(ctx context.Context, before int64, limit int) ([]framework.Decision, int64, error) {
	return d.database.DecisionHistory(ctx, before, limit)
}

func (d *Commerce) OrderHistory(ctx context.Context, before int64, limit int) ([]Order, int64, error) {
	return d.readOrders(ctx, limit, `WHERE rowid<=? ORDER BY rowid DESC LIMIT ?`, before, limit+1)
}

func (d *Commerce) readOrders(ctx context.Context, limit int, clause string, args ...any) ([]Order, int64, error) {
	orders := make([]Order, 0)
	rows, err := d.database.QueryContext(ctx, `SELECT rowid,id,actor,task_id,quote,request_hash,total,created FROM orders `+clause, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	for rows.Next() {
		var rowID int64
		var order Order
		if err := rows.Scan(&rowID, &order.ID, &order.Actor, &order.TaskID, &order.QuoteID, &order.RequestHash, &order.Total, &order.CreatedAt); err != nil {
			return nil, 0, err
		}
		if len(orders) == limit {
			return orders, rowID, nil
		}
		orders = append(orders, order)
	}
	return orders, 0, rows.Err()
}
