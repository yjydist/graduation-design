package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	frameworkdb "grad/framework/storage/postgres"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

type ActionStore struct {
	db         *pgxpool.Pool
	deployment string
}

var _ domain.ActionStore = (*ActionStore)(nil)

func NewActionStore(db *pgxpool.Pool, deployment string) *ActionStore {
	return &ActionStore{db: db, deployment: deployment}
}

func (s *ActionStore) SeedCatalog(ctx context.Context) error {
	return frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		for _, product := range domain.Catalog() {
			if _, err := tx.Exec(ctx, `INSERT INTO catalog (deployment_id,product_id,unit_price_minor)
				VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, s.deployment, product.ID, product.UnitPriceMinor); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *ActionStore) Price(ctx context.Context, product string) (int64, error) {
	var reader queries = s.db
	lock := ""
	if tx, ok := frameworkdb.Transaction(ctx); ok {
		reader, lock = tx, " FOR SHARE"
	}
	var price int64
	err := reader.QueryRow(ctx, `SELECT unit_price_minor FROM catalog WHERE deployment_id=$1 AND product_id=$2`+lock, s.deployment, product).Scan(&price)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, registry.NewError(domain.CodePrice, "catalog price unavailable")
	}
	return price, err
}

func (s *ActionStore) LockQuote(ctx context.Context, id string) (domain.Quote, error) {
	tx, err := actionTransaction(ctx)
	if err != nil {
		return domain.Quote{}, err
	}
	return fetchQuote(ctx, tx, s.deployment, id, " FOR SHARE")
}

func fetchQuote(ctx context.Context, q queries, deployment, id, lock string) (domain.Quote, error) {
	var raw []byte
	err := q.QueryRow(ctx, `SELECT payload FROM quotes WHERE deployment_id=$1 AND quote_id=$2`+lock, deployment, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Quote{}, domain.ErrQuoteMissing
	}
	if err != nil {
		return domain.Quote{}, err
	}
	var quote domain.Quote
	if err := json.Unmarshal(raw, &quote); err != nil {
		return domain.Quote{}, err
	}
	return quote, nil
}

func (s *ActionStore) Quote(ctx context.Context, id string) (domain.Quote, error) {
	return fetchQuote(ctx, s.db, s.deployment, id, "")
}

func (s *ActionStore) InsertQuote(ctx context.Context, quote domain.Quote, decision string) error {
	tx, err := actionTransaction(ctx)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO quotes (deployment_id,quote_id,actor,task_id,decision_id,payload)
		VALUES ($1,$2,$3,$4,$5,$6)`, s.deployment, quote.QuoteID, quote.Actor, quote.TaskID, decision, quote)
	return err
}

// BindInteractiveTask declares an owner-confirmed run as a one-order task
// and reports any already committed order while holding the admission lock.
func (s *ActionStore) BindInteractiveTask(ctx context.Context, task string) (bool, error) {
	var ordered bool
	err := frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		if err := s.lockTaskOrders(ctx, tx, task); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO interactive_tasks (deployment_id, task_id)
			VALUES ($1,$2) ON CONFLICT DO NOTHING`, s.deployment, task); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM orders WHERE deployment_id=$1 AND task_id=$2)`,
			s.deployment, task).Scan(&ordered)
	})
	return ordered, err
}

// CheckOrderAdmission serializes new task orders against enablement and
// other task orders. A same-key result already committed is replayed by the
// gateway without calling the application handler.
func (s *ActionStore) CheckOrderAdmission(ctx context.Context, task string) error {
	tx, err := actionTransaction(ctx)
	if err != nil {
		return err
	}
	if err := s.lockTaskOrders(ctx, tx, task); err != nil {
		return err
	}
	var fulfilled bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM interactive_tasks i JOIN orders o USING (deployment_id,task_id)
		WHERE i.deployment_id=$1 AND i.task_id=$2)`, s.deployment, task).Scan(&fulfilled)
	if err == nil && fulfilled {
		return registry.NewError(protocol.ErrCodeIdempotencyConflict, "interactive task already has an order")
	}
	return err
}

func (s *ActionStore) lockTaskOrders(ctx context.Context, tx frameworkdb.Tx, task string) error {
	return tx.AdvisoryXactLock(ctx, s.deployment+"/interactive-orders/"+task)
}

func (s *ActionStore) InsertOrder(ctx context.Context, order domain.Order, decision string) error {
	tx, err := actionTransaction(ctx)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO orders (deployment_id,order_id,quote_id,actor,task_id,idempotency_key,decision_id,payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		s.deployment, order.OrderID, order.QuoteID, order.Actor, order.TaskID, order.IdempotencyKey, decision, order)
	return err
}

func actionTransaction(ctx context.Context) (frameworkdb.Tx, error) {
	tx, ok := frameworkdb.Transaction(ctx)
	if !ok {
		return frameworkdb.Tx{}, errors.New("procurement action requires an active gateway transaction")
	}
	return tx, nil
}

// SetCatalogPrice changes future prices while preserving all issued quotes.
func (s *ActionStore) SetCatalogPrice(ctx context.Context, productID string, unitPriceMinor int64) error {
	if unitPriceMinor <= 0 || unitPriceMinor > protocol.MaxSafeInt {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "invalid catalog price")
	}
	result, err := s.db.Exec(ctx, `UPDATE catalog SET unit_price_minor=$3 WHERE deployment_id=$1 AND product_id=$2`,
		s.deployment, productID, unitPriceMinor)
	return changed(err, result.RowsAffected())
}

type InteractiveOrderState struct {
	Admitted bool
	Ordered  bool
}

// InteractiveOrderState observes only tasks already admitted through the
// buyer's authenticated workflow. Evidence history is independent.
func (s *ActionStore) InteractiveOrderState(ctx context.Context, taskID string) (InteractiveOrderState, error) {
	var state InteractiveOrderState
	const query = `SELECT EXISTS (SELECT 1 FROM interactive_tasks WHERE deployment_id=$1 AND task_id=$2),
		EXISTS (SELECT 1 FROM orders WHERE deployment_id=$1 AND task_id=$2)`
	err := s.db.QueryRow(ctx, query, s.deployment, taskID).Scan(&state.Admitted, &state.Ordered)
	return state, err
}

type OrderObservation struct {
	Order      domain.Order
	DecisionID string
}

// Orders reads immutable orders and their creation decision for a task.
func (s *ActionStore) Orders(ctx context.Context, taskID string) ([]OrderObservation, error) {
	return s.OrderPage(ctx, taskID, 0, nil)
}

// OrderPage returns a bounded slice of the immutable task order history.
func (s *ActionStore) OrderPage(ctx context.Context, taskID string, offset int, limit *int) ([]OrderObservation, error) {
	rows, err := s.db.Query(ctx, `SELECT payload,decision_id FROM orders WHERE deployment_id=$1 AND task_id=$2
		ORDER BY order_id OFFSET $3 LIMIT $4`, s.deployment, taskID, offset, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrderObservation, error) {
		var observation OrderObservation
		err := row.Scan(&observation.Order, &observation.DecisionID)
		return observation, err
	})
}

func (s *ActionStore) Quotes(ctx context.Context, taskID string) ([]domain.Quote, error) {
	return s.QuotePage(ctx, taskID, 0, nil)
}

// QuotePage returns a bounded slice of the issued task quotes.
func (s *ActionStore) QuotePage(ctx context.Context, taskID string, offset int, limit *int) ([]domain.Quote, error) {
	rows, err := s.db.Query(ctx, `SELECT payload FROM quotes WHERE deployment_id=$1 AND task_id=$2
		ORDER BY quote_id OFFSET $3 LIMIT $4`, s.deployment, taskID, offset, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[domain.Quote])
}
