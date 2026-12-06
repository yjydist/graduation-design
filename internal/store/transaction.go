package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"grad/internal/protocol"
	"grad/internal/service"
)

func (d *DB) Finalize(ctx context.Context, attempt service.Finalization, check func(service.DecisionFacts) error) (service.Execution, error) {
	start := time.Now()
	tx, err := d.conn.BeginTx(ctx, nil)
	if err != nil {
		return service.Execution{}, err
	}
	defer tx.Rollback()
	clock := attempt.Clock
	if clock == nil {
		clock = time.Now
	}
	now := clock().Unix()
	execution := service.Execution{Decision: attempt.Decision}
	execution.Decision.CreatedAt = now
	rejection := finalize(ctx, tx, &execution, attempt, now, check)
	var refusal *protocol.Error
	if rejection != nil && !errors.As(rejection, &refusal) {
		return service.Execution{}, rejection
	}
	execution.Decision.Code = protocol.CodeOf(rejection)
	execution.Decision.Allow = rejection == nil
	if refusal != nil {
		execution.Decision.FailedObject = refusal.Object
	}
	execution.Decision.TransactionMillis = float64(time.Since(start)) / float64(time.Millisecond)
	if err := putDecision(ctx, tx, execution.Decision); err != nil {
		return service.Execution{}, err
	}
	if err := tx.Commit(); err != nil {
		return service.Execution{}, err
	}
	return execution, rejection
}

func finalize(ctx context.Context, tx *sql.Tx, execution *service.Execution, a service.Finalization, now int64, check func(service.DecisionFacts) error) error {
	var stored []byte
	var used sql.NullInt64
	id := a.Challenge.ID
	err := tx.QueryRowContext(ctx, `SELECT challenge,consumed FROM challenges WHERE id=?`, id).Scan(&stored, &used)
	if err != nil {
		return missing(err, protocol.Unauthorized, id)
	}
	if used.Valid {
		return protocol.Reject(protocol.ChallengeReplay, id)
	}
	var challenge protocol.Challenge
	if err := protocol.Decode(stored, &challenge); err != nil || challenge != a.Challenge || !challenge.Window.Current(now) {
		return protocol.Reject(protocol.Unauthorized, id)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE challenges SET consumed=? WHERE id=?`, now, id); err != nil {
		return err
	}
	if now >= a.GrantExpires {
		return protocol.Reject(protocol.GrantExpired, a.Request.TaskID)
	}
	risk, err := riskOf(ctx, tx, a.Request.TaskID)
	if err != nil {
		return err
	}
	execution.Decision.Risk = risk
	switch a.Request.Action {
	case protocol.QuoteRead:
		if a.Quote == nil {
			return protocol.Reject(protocol.InvalidSchema, a.Request.Product)
		}
		quote := *a.Quote
		quote.Expires = now + 30
		execution.Decision.Amount = quote.Total
		if err := check(service.DecisionFacts{Now: now, Risk: risk, Quote: quote}); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO quotes VALUES(?,?,?,?,?,?,?)`,
			quote.ID, quote.Actor, quote.TaskID, quote.Product, quote.Quantity, quote.Total, quote.Expires)
		if err == nil {
			execution.Quote = &quote
		}
		return err
	case protocol.OrderCreate:
		return order(ctx, tx, execution, a.Request, now, risk, challenge.RequestHash, check)
	default:
		return protocol.Reject(protocol.InvalidSchema, "")
	}
}

func order(ctx context.Context, tx *sql.Tx, execution *service.Execution, req protocol.AccessRequest, now int64, risk, hash string, check func(service.DecisionFacts) error) error {
	var prior service.Order
	var priorHash string
	err := tx.QueryRowContext(ctx, `SELECT id,quote,total,created,request_hash FROM orders WHERE actor=? AND task_id=? AND action=? AND idem=?`,
		req.Actor, req.TaskID, req.Action, req.IdempotencyKey).Scan(&prior.ID, &prior.QuoteID, &prior.Total, &prior.CreatedAt, &priorHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if prior.ID != "" && priorHash != hash {
		return protocol.Reject(protocol.IdempotencyConflict, req.TaskID)
	}
	var quote service.Quote
	err = tx.QueryRowContext(ctx, `SELECT id,actor,task_id,product,quantity,total,expires FROM quotes WHERE id=?`, req.QuoteID).
		Scan(&quote.ID, &quote.Actor, &quote.TaskID, &quote.Product, &quote.Quantity, &quote.Total, &quote.Expires)
	if err != nil {
		return missing(err, protocol.Unauthorized, req.QuoteID)
	}
	if quote.Actor != req.Actor || quote.TaskID != req.TaskID {
		return protocol.Reject(protocol.Unauthorized, req.QuoteID)
	}
	execution.Decision.Amount = quote.Total
	if now >= quote.Expires {
		return protocol.Reject(protocol.QuoteExpired, req.QuoteID)
	}
	if err := check(service.DecisionFacts{Now: now, Risk: risk, Quote: quote}); err != nil {
		return err
	}
	if prior.ID != "" {
		prior.Actor, prior.TaskID = req.Actor, req.TaskID
		execution.Order = &prior
		return nil
	}
	created := service.Order{ID: protocol.GenerateNonce(), Actor: req.Actor, TaskID: req.TaskID, QuoteID: quote.ID, Total: quote.Total, CreatedAt: now}
	_, err = tx.ExecContext(ctx, `INSERT INTO orders VALUES(?,?,?,?,?,?,?,?,?)`,
		created.ID, created.Actor, created.TaskID, req.Action, req.IdempotencyKey, hash, quote.ID, quote.Total, now)
	if err == nil {
		execution.Order = &created
	}
	return err
}
