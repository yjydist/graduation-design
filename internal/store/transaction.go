package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

// WithBusiness binds each new access to a handler using the very same SQLite transaction.
func (d *DB) WithBusiness(defaultRisk string, bind func(*sql.Tx) framework.BusinessHandler) framework.Store {
	return accessStore{DB: d, defaultRisk: defaultRisk, bind: bind}
}

type accessStore struct {
	*DB
	defaultRisk string
	bind        func(*sql.Tx) framework.BusinessHandler
}

func (d accessStore) CommitAccess(ctx context.Context, submitted protocol.Challenge, expires int64, decision framework.Decision, clock func() time.Time, key string, execute framework.AuthorizedWrite) (framework.Outcome, error) {
	start := time.Now()
	var refusal error
	var receipt json.RawMessage
	err := d.WithTx(ctx, func(tx *sql.Tx) error {
		if clock == nil {
			clock = time.Now
		}
		decision.CreatedAt = clock().Unix()
		refusal = d.commitAccess(ctx, tx, submitted, expires, &decision, func() error {
			var err error
			receipt, err = applyOnce(ctx, tx, key, &decision, func() (json.RawMessage, error) {
				return execute(d.bind(tx), &decision)
			})
			if err != nil {
				return err
			}
			// Freeze the exact success fields while both the write and any new
			// idempotency row are still covered by the business savepoint.
			decision.Allow, decision.Code = true, "ALLOW"
			decision.BoundAuditFields()
			decision.TransactionMillis = time.Since(start).Seconds() * 1000
			if len(receipt) > protocol.MaxJSONBytes {
				return invalidReceipt(decision.ID)
			}
			if _, err := protocol.MarshalCanonical(framework.Outcome{Decision: decision, Receipt: receipt}); err != nil {
				return invalidReceipt(decision.ID)
			}
			return nil
		})
		if refusal != nil {
			var rejection *protocol.Error
			if !errors.As(refusal, &rejection) {
				return refusal
			}
			receipt = nil
			decision.Allow, decision.Code = false, rejection.Code
			decision.FailedObject, decision.Reason = rejection.Object, rejection.Reason
			decision.BoundAuditFields()
			decision.TransactionMillis = time.Since(start).Seconds() * 1000
			// Unencodable or oversized extension facts must not undo a denial
			// and its challenge consumption. Preserve them whenever they fit.
			if len(decision.Business) != 0 {
				if _, err := protocol.MarshalCanonical(framework.Outcome{Decision: decision}); err != nil {
					decision.Business = nil
				}
			}
		}
		return putDecision(ctx, tx, decision)
	})
	if err != nil {
		return framework.Outcome{}, err
	}
	return framework.Outcome{
		Decision: decision, Receipt: receipt,
		CommittedTransactionMillis: time.Since(start).Seconds() * 1000,
	}, refusal
}

func invalidReceipt(id string) error {
	return &protocol.Error{Code: protocol.StateUnavailable, Object: id, Reason: "INVALID_RECEIPT"}
}

func (d accessStore) commitAccess(ctx context.Context, tx *sql.Tx, submitted protocol.Challenge, expires int64, decision *framework.Decision, execute func() error) error {
	now := decision.CreatedAt
	var stored []byte
	var used sql.NullInt64
	id := submitted.ID
	err := tx.QueryRowContext(ctx, `SELECT challenge,consumed FROM challenges WHERE id=?`, id).Scan(&stored, &used)
	if err != nil {
		return missing(err, protocol.Unauthorized, id)
	}
	if used.Valid {
		return protocol.Reject(protocol.ChallengeReplay, id)
	}
	var challenge protocol.Challenge
	if err := protocol.Decode(stored, &challenge); err != nil || challenge != submitted || !challenge.Window.Current(now) {
		return protocol.Reject(protocol.Unauthorized, id)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE challenges SET consumed=?,challenge=X'' WHERE id=?`, now, id); err != nil {
		return err
	}
	if now >= expires {
		return protocol.Reject(protocol.GrantExpired, challenge.TaskID)
	}
	risk, err := riskOf(ctx, tx, challenge.TaskID)
	if err != nil {
		return err
	}
	decision.Risk = cmp.Or(risk, d.defaultRisk)
	// Denials are audited and consume the challenge. Roll back any partial
	// business writes independently before committing that audit.
	if _, err := tx.ExecContext(ctx, "SAVEPOINT business"); err != nil {
		return err
	}
	if err := execute(); err != nil {
		if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO business"); rollbackErr != nil {
			return rollbackErr
		}
		return err
	}
	_, err = tx.ExecContext(ctx, "RELEASE business")
	return err
}

// Only receipts previously committed by the gateway can skip a fresh policy decision.
func applyOnce(ctx context.Context, tx *sql.Tx, key string, audit *framework.Decision, execute func() (json.RawMessage, error)) (json.RawMessage, error) {
	if key == "" {
		return execute()
	}
	var hash string
	var receipt, facts []byte
	err := tx.QueryRowContext(ctx, "SELECT request_hash,receipt,facts FROM access_receipts WHERE actor=? AND task=? AND action=? AND idem=?", audit.Actor, audit.TaskID, audit.Action, key).Scan(&hash, &receipt, &facts)
	if err == nil {
		if hash != audit.RequestHash {
			return nil, protocol.Reject(protocol.IdempotencyConflict, audit.TaskID)
		}
		if err := protocol.Decode(facts, &audit.Business); err != nil {
			audit.Business = nil
			return nil, invalidReceipt(audit.ID)
		}
		return receipt, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	receipt, err = execute()
	if err != nil {
		return nil, err
	}
	facts, err = json.Marshal(audit.Business)
	if err != nil || len(facts) > protocol.MaxJSONBytes || len(receipt) > protocol.MaxJSONBytes {
		return nil, invalidReceipt(audit.ID)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO access_receipts(actor,task,action,idem,request_hash,receipt,facts) VALUES(?,?,?,?,?,?,?)", audit.Actor, audit.TaskID, audit.Action, key, audit.RequestHash, receipt, facts)
	return receipt, err
}
