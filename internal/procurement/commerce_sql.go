package procurement

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"grad/internal/framework"
	"grad/internal/protocol"
)

// Commerce attaches catalog storage to a domain gateway. Both share the transaction that commits access.
type Commerce struct {
	framework.Store
	gatewayManagement
	database commerceDatabase
}

type commerceDatabase interface {
	gatewayManagement
	WithTx(context.Context, func(*sql.Tx) error) error
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	WithBusiness(string, func(*sql.Tx) framework.BusinessHandler) framework.Store
	TaskDecisions(context.Context, string) ([]framework.Decision, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func NewCommerce(ctx context.Context, storage commerceDatabase) (*Commerce, error) {
	err := storage.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS quotes (id TEXT PRIMARY KEY, actor TEXT NOT NULL, task_id TEXT NOT NULL, product TEXT NOT NULL, quantity INTEGER NOT NULL, total INTEGER NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS orders (
  id TEXT PRIMARY KEY, actor TEXT NOT NULL, task_id TEXT NOT NULL, action TEXT NOT NULL,
  idem TEXT NOT NULL, request_hash TEXT NOT NULL, quote TEXT NOT NULL REFERENCES quotes(id),
  total INTEGER NOT NULL, created INTEGER NOT NULL, UNIQUE(actor, task_id, action, idem)
);
CREATE UNIQUE INDEX IF NOT EXISTS orders_by_quote ON orders(quote);`)
		return err
	})
	if err != nil {
		return nil, err
	}
	access := storage.WithBusiness(Normal, func(tx *sql.Tx) framework.BusinessHandler {
		return func(ctx context.Context, req protocol.AccessRequest, audit framework.Decision) (framework.Operation, error) {
			return preparePurchase(ctx, tx, req, audit)
		}
	})
	return &Commerce{Store: access, gatewayManagement: storage, database: storage}, nil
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

// TaskEvidence keeps each audit decision visible, but only attaches a receipt
// to the approval corroborated by the original quote and the buyer's request.
func (d *Commerce) TaskEvidence(ctx context.Context, task, buyer string) ([]Execution, error) {
	decisions, err := d.database.TaskDecisions(ctx, task)
	if err != nil {
		return nil, err
	}
	evidence := make([]Execution, len(decisions))
	approved := make(map[string]*Execution)
	for i, a := range decisions {
		evidence[i].Decision = a
		// Newest first. Idempotent retries must not multiply the receipt.
		if a.Allow && a.Code == "ALLOW" && a.Action == OrderCreate && a.Actor == buyer && a.TaskID == task && protocol.ValidDigest(a.RequestHash) {
			approved[a.RequestHash] = &evidence[i]
		}
	}
	if len(approved) == 0 {
		return evidence, nil
	}
	rows, err := d.database.QueryContext(ctx, `SELECT o.id,o.quote,o.idem,o.request_hash,o.total,o.created,q.product
        FROM orders o JOIN quotes q ON q.id=o.quote AND q.actor=o.actor AND q.task_id=o.task_id
        WHERE o.task_id=? AND o.actor=? AND o.action=? AND o.total=q.total AND q.quantity=1 AND o.created<q.expires
        ORDER BY o.rowid DESC LIMIT 200`, task, buyer, OrderCreate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		order := Order{Actor: buyer, TaskID: task}
		var key, product string
		if err := rows.Scan(&order.ID, &order.QuoteID, &key, &order.RequestHash, &order.Total, &order.CreatedAt, &product); err != nil {
			return nil, err
		}
		a := approved[order.RequestHash]
		price, known := ProductPrice(product)
		total := json.Number(strconv.FormatInt(order.Total, 10))
		if a == nil || !known || price != order.Total || len(a.Business) != 4 || a.Business["product"] != product || a.Business["quantity"] != json.Number("1") ||
			a.Business["amount"] != total || a.Business["total"] != total || protocol.ValidateNonce(order.ID) != nil || protocol.ValidateNonce(order.QuoteID) != nil {
			continue
		}
		request, err := orderRequest(buyer, task, order.QuoteID)
		if err != nil {
			return nil, err
		}
		hash, err := protocol.Digest(request)
		if err != nil {
			return nil, err
		}
		if key == request.IdempotencyKey && hash == order.RequestHash {
			a.Order = &order
		}
	}
	return evidence, rows.Err()
}

func (d *Commerce) OrderCount(ctx context.Context) (int, error) {
	var count int
	err := d.database.QueryRowContext(ctx, "SELECT COUNT(*) FROM orders").Scan(&count)
	return count, err
}

// OrdersForTask reads all committed orders, including those lacking a matching
// decision. On error the returned prefix can prove a leak, never its absence.
func (d *Commerce) OrdersForTask(ctx context.Context, task string) ([]Order, error) {
	if !protocol.ValidRecordID(task) {
		return nil, protocol.Reject(protocol.InvalidSchema, task)
	}
	rows, err := d.database.QueryContext(ctx, `SELECT id,actor,task_id,quote,request_hash,total,created
		FROM orders WHERE task_id=? ORDER BY rowid DESC`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	orders := []Order{}
	for rows.Next() {
		var o Order
		if err := rows.Scan(&o.ID, &o.Actor, &o.TaskID, &o.QuoteID, &o.RequestHash, &o.Total, &o.CreatedAt); err != nil {
			return orders, err
		}
		if !protocol.ValidRecordID(o.ID) || !protocol.ValidRecordID(o.Actor) || !protocol.ValidRecordID(o.QuoteID) ||
			!protocol.ValidDigest(o.RequestHash) || o.Total <= 0 || o.CreatedAt <= 0 {
			return orders, protocol.Reject(protocol.StateUnavailable, task)
		}
		orders = append(orders, o)
	}
	return orders, rows.Err()
}
