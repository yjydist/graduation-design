package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	frameworkdb "grad/framework/storage/postgres"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

// GrantControl retains the original ledger input and the exact settled response.
type GrantControl struct {
	Method   string
	Mutation registry.Mutation
	Run      *domain.Run
	Caller   *registry.Management `json:",omitempty"`
	Failure  string               `json:",omitempty"`
}

func (s *WorkflowStore) GrantControl(ctx context.Context, owner, runID, key string) (GrantControl, bool, error) {
	var control GrantControl
	err := s.db.QueryRow(ctx, `SELECT receipt FROM grant_controls
        WHERE deployment_id=$1 AND owner=$2 AND run_id=$3 AND request_key=$4`,
		s.deployment, owner, runID, key).Scan(&control)
	if errors.Is(err, pgx.ErrNoRows) {
		return GrantControl{}, false, nil
	}
	return control, err == nil, err
}

// ReserveGrantControl publishes one immutable ledger mutation per browser
// key. Concurrent attempts with the same key read the original reservation.
func (s *WorkflowStore) ReserveGrantControl(ctx context.Context, owner, runID, key string, proposed GrantControl) (GrantControl, error) {
	var original GrantControl
	err := frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO grant_controls (deployment_id,owner,run_id,request_key,receipt)
            VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
			s.deployment, owner, runID, key, proposed); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT receipt FROM grant_controls
            WHERE deployment_id=$1 AND owner=$2 AND run_id=$3 AND request_key=$4`,
			s.deployment, owner, runID, key).Scan(&original)
	})
	return original, err
}

type ReservedGrantControl struct {
	Owner, RunID, Key string
	Control           GrantControl
}

// PendingGrantControls returns bounded pages of admitted operations whose
// original journal result has not been projected onto the browser run.
func (s *WorkflowStore) PendingGrantControls(ctx context.Context, after ReservedGrantControl) ([]ReservedGrantControl, error) {
	rows, err := s.db.Query(ctx, `SELECT owner,run_id,request_key,receipt FROM grant_controls
		WHERE deployment_id=$1 AND receipt->>'Run' IS NULL AND receipt->>'Failure' IS NULL
		AND (owner,run_id,request_key)>($2,$3,$4) ORDER BY owner,run_id,request_key LIMIT 16`,
		s.deployment, after.Owner, after.RunID, after.Key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ReservedGrantControl, error) {
		var reservation ReservedGrantControl
		err := row.Scan(&reservation.Owner, &reservation.RunID, &reservation.Key, &reservation.Control)
		return reservation, err
	})
}

// FailGrantControl records a terminal journal rejection without changing the
// run projection. The same browser key continues to observe the rejection.
func (s *WorkflowStore) FailGrantControl(ctx context.Context, reservation ReservedGrantControl, code string) error {
	_, err := s.db.Exec(ctx, `UPDATE grant_controls SET receipt=jsonb_set(receipt,'{Failure}',to_jsonb($5::text))
		WHERE deployment_id=$1 AND owner=$2 AND run_id=$3 AND request_key=$4
		AND receipt->>'Run' IS NULL AND receipt->>'Failure' IS NULL`,
		s.deployment, reservation.Owner, reservation.RunID, reservation.Key, code)
	return err
}

// SettleGrantControl commits the grant projection and original HTTP response
// together. The current purchase status is read under the run row lock.
func (s *WorkflowStore) SettleGrantControl(ctx context.Context, owner, runID, key, txID string) (domain.Run, error) {
	var run domain.Run
	err := frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		var control GrantControl
		if err := tx.QueryRow(ctx, `SELECT receipt FROM grant_controls
            WHERE deployment_id=$1 AND owner=$2 AND run_id=$3 AND request_key=$4 FOR UPDATE`,
			s.deployment, owner, runID, key).Scan(&control); err != nil {
			return err
		}
		if control.Run != nil {
			run = *control.Run
			return nil
		}
		if err := tx.QueryRow(ctx, `SELECT details FROM runs
            WHERE deployment_id=$1 AND owner=$2 AND run_id=$3 FOR UPDATE`,
			s.deployment, owner, runID).Scan(&run); err != nil {
			return err
		}
		if run.GrantRevision != control.Mutation.ExpectedRevision {
			return registry.NewError(protocol.ErrCodeStateChanged, "run grant revision changed")
		}
		run.GrantRevision++
		switch control.Method {
		case "SuspendGrant":
			run.GrantStatus, run.AllowedActions = registry.Suspended, []string{"resume", "revoke"}
		case "ResumeGrant":
			run.GrantStatus, run.AllowedActions = registry.Active, []string{"suspend", "revoke"}
		case "RevokeGrant":
			run.GrantStatus, run.AllowedActions = registry.Revoked, []string{}
		default:
			return registry.Reject(protocol.ErrCodeInvalidSchema)
		}
		if run.Status == "EXPIRED" || run.Status == "GATEWAY_DENIED" {
			run.AllowedActions = []string{}
		}
		run.Steps = append(run.Steps, domain.RunStep{Stage: control.Method, Status: "CONFIRMED", TxID: txID, At: time.Now().Unix()})
		if _, err := tx.Exec(ctx, `UPDATE runs SET details=$4 WHERE deployment_id=$1 AND owner=$2 AND run_id=$3`,
			s.deployment, owner, runID, run); err != nil {
			return err
		}
		control.Run = &run
		_, err := tx.Exec(ctx, `UPDATE grant_controls SET receipt=$5
            WHERE deployment_id=$1 AND owner=$2 AND run_id=$3 AND request_key=$4`,
			s.deployment, owner, runID, key, control)
		return err
	})
	return run, err
}
