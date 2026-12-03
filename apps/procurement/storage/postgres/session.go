package postgres

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/procurement/auth"
)

// SessionStore persists accounts and session digests within one local domain.
type SessionStore struct {
	pool         *pgxpool.Pool
	deploymentID string
	domainID     string
}

func NewSessionStore(pool *pgxpool.Pool, deploymentID, domainID string) *SessionStore {
	return &SessionStore{pool: pool, deploymentID: deploymentID, domainID: domainID}
}

func (s *SessionStore) Account(ctx context.Context, username string) (*auth.Account, error) {
	return s.account(ctx, s.pool, username, false)
}

func (s *SessionStore) account(ctx context.Context, q queries, username string, lock bool) (*auth.Account, error) {
	query := `SELECT domain_id, subject_id, role, management_msp_id, management_fingerprint, password_hash, auth_revision
		FROM accounts WHERE deployment_id=$1 AND domain_id=$2 AND username=$3`
	if lock {
		query += " FOR SHARE"
	}
	account := auth.Account{Username: username}
	p := &account.Principal
	err := q.QueryRow(ctx, query, s.deploymentID, s.domainID, username).Scan(&p.DomainID, &p.SubjectID,
		&p.Role, &p.Management.MSPID, &p.Management.CertificateSHA256, &account.PasswordHash, &p.AccountRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &account, err
}

func (s *SessionStore) Accounts(ctx context.Context) ([]auth.Account, error) {
	return s.accounts(ctx, s.pool)
}

func (s *SessionStore) accounts(ctx context.Context, q queries) ([]auth.Account, error) {
	rows, err := q.Query(ctx, `SELECT username, domain_id, subject_id, role, management_msp_id, management_fingerprint, password_hash, auth_revision
		FROM accounts WHERE deployment_id=$1 AND domain_id=$2 ORDER BY username`, s.deploymentID, s.domainID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (auth.Account, error) {
		var account auth.Account
		p := &account.Principal
		err := row.Scan(&account.Username, &p.DomainID, &p.SubjectID, &p.Role, &p.Management.MSPID, &p.Management.CertificateSHA256, &account.PasswordHash, &p.AccountRevision)
		return account, err
	})
}

// ReplaceAccounts applies a host account snapshot atomically if the inspected
// credentials are still current. Changed or removed accounts lose their sessions.
func (s *SessionStore) ReplaceAccounts(ctx context.Context, prior, desired []auth.Account) (bool, error) {
	applied := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "accounts/"+s.deploymentID+"/"+s.domainID); err != nil {
			return err
		}
		current, err := s.accounts(ctx, tx)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(prior, current, auth.Account.Equal) {
			return nil
		}
		old := make(map[string]auth.Account, len(current))
		for _, account := range current {
			old[account.Username] = account
		}
		usernames := make([]string, 0, len(desired))
		for _, account := range desired {
			usernames = append(usernames, account.Username)
			if account.Equal(old[account.Username]) {
				continue
			}
			p := account.Principal
			_, err := tx.Exec(ctx, `INSERT INTO accounts(domain_id, deployment_id, username, subject_id, role,
				management_msp_id, management_fingerprint, password_hash) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
				ON CONFLICT (deployment_id, domain_id, username) DO UPDATE SET subject_id=excluded.subject_id, role=excluded.role,
				management_msp_id=excluded.management_msp_id, management_fingerprint=excluded.management_fingerprint, password_hash=excluded.password_hash,
				auth_revision=nextval('account_revision_seq')`,
				s.domainID, s.deploymentID, account.Username, p.SubjectID, p.Role, p.Management.MSPID, p.Management.CertificateSHA256, account.PasswordHash)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE deployment_id=$1 AND domain_id=$2 AND username=$3`,
				s.deploymentID, s.domainID, account.Username); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `DELETE FROM accounts WHERE deployment_id=$1 AND domain_id=$2 AND NOT (username = ANY($3))`,
			s.deploymentID, s.domainID, usernames)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE mcp_tokens AS t SET revoked_at=clock_timestamp()
			WHERE t.deployment_id=$1 AND t.domain_id=$2 AND t.revoked_at IS NULL
				AND NOT EXISTS (SELECT 1 FROM accounts AS a WHERE a.auth_revision=t.issuer_revision)`,
			s.deploymentID, s.domainID)
		applied = err == nil
		return err
	})
	return applied && err == nil, err
}

// CreateSession accepts only the account snapshot that passed credential and
// authority verification. A zero deadline means the account changed meanwhile.
func (s *SessionStore) CreateSession(ctx context.Context, expected auth.Account, digest, previous []byte, lifetime time.Duration) (time.Time, error) {
	var expires time.Time
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		account, err := s.account(ctx, tx, expected.Username, true)
		if err != nil || account == nil || !account.Equal(expected) {
			return err
		}
		if previous != nil {
			if err := s.revokeSession(ctx, tx, previous); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE deployment_id=$1 AND domain_id=$2 AND username=$3 AND expires_at<=now()`,
			s.deploymentID, s.domainID, account.Username); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO sessions(deployment_id, domain_id, username, session_digest, expires_at)
			VALUES ($1,$2,$3,$4,now()+$5::bigint*interval '1 second') RETURNING expires_at`,
			s.deploymentID, s.domainID, account.Username, digest, int64(lifetime/time.Second)).Scan(&expires)
	})
	return expires, err
}

func (s *SessionStore) SessionPrincipal(ctx context.Context, digest []byte) (auth.Principal, error) {
	var principal auth.Principal
	err := s.pool.QueryRow(ctx, `SELECT a.domain_id, a.subject_id, a.role, a.management_msp_id, a.management_fingerprint, a.auth_revision
		FROM sessions AS s JOIN accounts AS a USING (deployment_id, domain_id, username)
		WHERE s.deployment_id=$1 AND s.domain_id=$2 AND s.session_digest=$3 AND s.expires_at>now()`,
		s.deploymentID, s.domainID, digest).Scan(&principal.DomainID, &principal.SubjectID,
		&principal.Role, &principal.Management.MSPID, &principal.Management.CertificateSHA256, &principal.AccountRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return principal, err
}

func (s *SessionStore) RevokeSession(ctx context.Context, digest []byte) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return s.revokeSession(ctx, tx, digest)
	})
}

func (s *SessionStore) revokeSession(ctx context.Context, tx pgx.Tx, digest []byte) error {
	// Delete first to interlock with assistant issuance, which holds a
	// shared session row lock. The next statement sees any intervening insert.
	if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE deployment_id=$1 AND domain_id=$2 AND session_digest=$3`,
		s.deploymentID, s.domainID, digest); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE mcp_tokens SET revoked_at=clock_timestamp()
		WHERE deployment_id=$1 AND domain_id=$2 AND assistant_session_digest=$3 AND revoked_at IS NULL`,
		s.deploymentID, s.domainID, digest)
	return err
}
