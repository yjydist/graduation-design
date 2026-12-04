package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/procurement/auth"
)

// TokenStore persists MCP token digests for one deployment and domain.
type TokenStore struct {
	pool         *pgxpool.Pool
	deploymentID string
	domainID     string
}

func NewTokenStore(pool *pgxpool.Pool, deploymentID, domainID string) *TokenStore {
	return &TokenStore{pool: pool, deploymentID: deploymentID, domainID: domainID}
}

func (s *TokenStore) InsertToken(ctx context.Context, record auth.TokenRecord, digest []byte, lifetime time.Duration) (auth.TokenInfo, error) {
	meta := record.Info
	issuer := record.Issuer
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Keep the issuing account revision locked until the token is written.
		// External verification was already completed before opening this transaction.
		var revision int64
		err := tx.QueryRow(ctx, `SELECT auth_revision FROM accounts
			WHERE deployment_id=$1 AND domain_id=$2 AND subject_id=$3 AND role=$4 AND auth_revision=$5
				AND management_msp_id=$6 AND management_fingerprint=$7 FOR SHARE`,
			s.deploymentID, s.domainID, issuer.SubjectID, issuer.Role, issuer.AccountRevision,
			issuer.Management.MSPID, issuer.Management.CertificateSHA256).Scan(&revision)
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.ErrSessionRequired
		}
		if err != nil {
			return err
		}

		if record.AssistantSessionDigest != nil {
			err := tx.QueryRow(ctx, `SELECT 1 FROM sessions AS s
				JOIN accounts AS a USING (deployment_id, domain_id, username)
				WHERE s.deployment_id=$1 AND s.domain_id=$2 AND s.session_digest=$3
					AND s.expires_at>clock_timestamp() AND a.auth_revision=$4 FOR SHARE OF s`,
				s.deploymentID, s.domainID, record.AssistantSessionDigest, revision).Scan(new(int))
			if errors.Is(err, pgx.ErrNoRows) {
				return auth.ErrSessionRequired
			}
			if err != nil {
				return err
			}
		}
		return tx.QueryRow(ctx, `INSERT INTO mcp_tokens(deployment_id, domain_id, token_id, token_digest,
			issuer_id, issuer_role, issuer_revision, subject_did, kind, scopes, assistant, assistant_session_digest, expires_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,clock_timestamp()+$13::bigint*interval '1 microsecond')
			RETURNING created_at, expires_at`,
			s.deploymentID, s.domainID, meta.ID, digest, issuer.SubjectID, issuer.Role, revision, meta.SubjectDID,
			meta.Kind, meta.Scopes, record.AssistantSessionDigest != nil, record.AssistantSessionDigest, lifetime.Microseconds()).Scan(&meta.CreatedAt, &meta.ExpiresAt)
	})
	return meta, err
}

func (s *TokenStore) ActiveToken(ctx context.Context, digest []byte) (auth.TokenRecord, error) {
	var record auth.TokenRecord
	meta, issuer := &record.Info, &record.Issuer
	err := s.pool.QueryRow(ctx, `SELECT t.token_id, t.subject_did, t.kind, t.scopes, t.created_at, t.expires_at,t.assistant_session_digest,
			a.domain_id, a.subject_id, a.role, a.management_msp_id, a.management_fingerprint, a.auth_revision
		FROM mcp_tokens AS t JOIN accounts AS a ON a.deployment_id=t.deployment_id AND a.domain_id=t.domain_id
			AND a.auth_revision=t.issuer_revision AND a.subject_id=t.issuer_id AND a.role=t.issuer_role
		WHERE t.deployment_id=$1 AND t.domain_id=$2 AND t.token_digest=$3 AND t.revoked_at IS NULL
			AND t.expires_at>clock_timestamp()
			AND (NOT t.assistant OR EXISTS (
				SELECT 1 FROM sessions AS s
				WHERE s.deployment_id=t.deployment_id AND s.domain_id=t.domain_id
					AND s.session_digest=t.assistant_session_digest AND s.username=a.username
					AND s.expires_at>clock_timestamp()))`,
		s.deploymentID, s.domainID, digest).Scan(&meta.ID, &meta.SubjectDID, &meta.Kind, &meta.Scopes, &meta.CreatedAt,
		&meta.ExpiresAt, &record.AssistantSessionDigest, &issuer.DomainID, &issuer.SubjectID, &issuer.Role,
		&issuer.Management.MSPID, &issuer.Management.CertificateSHA256, &issuer.AccountRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return auth.TokenRecord{}, nil
	}
	return record, err
}

func (s *TokenStore) ListTokens(ctx context.Context, issuer auth.Principal) ([]auth.TokenInfo, error) {
	rows, err := s.pool.Query(ctx, `SELECT token_id, subject_did, kind, scopes, created_at, expires_at, revoked_at
		FROM mcp_tokens WHERE deployment_id=$1 AND domain_id=$2 AND issuer_id=$3 AND issuer_role=$4 AND NOT assistant
			AND EXISTS (SELECT 1 FROM accounts WHERE deployment_id=$1 AND domain_id=$2 AND subject_id=$3 AND role=$4 AND auth_revision=$5)
		ORDER BY created_at DESC, token_id`, s.deploymentID, s.domainID, issuer.SubjectID, issuer.Role, issuer.AccountRevision)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (auth.TokenInfo, error) {
		var meta auth.TokenInfo
		err := row.Scan(&meta.ID, &meta.SubjectDID, &meta.Kind, &meta.Scopes, &meta.CreatedAt, &meta.ExpiresAt, &meta.RevokedAt)
		return meta, err
	})
}

func (s *TokenStore) RevokeToken(ctx context.Context, issuer auth.Principal, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE mcp_tokens SET revoked_at=clock_timestamp()
		WHERE deployment_id=$1 AND domain_id=$2 AND issuer_id=$3 AND issuer_role=$4 AND token_id=$5
			AND revoked_at IS NULL AND NOT assistant
			AND EXISTS (SELECT 1 FROM accounts WHERE deployment_id=$1 AND domain_id=$2 AND subject_id=$3 AND role=$4 AND auth_revision=$6)`,
		s.deploymentID, s.domainID, issuer.SubjectID, issuer.Role, id, issuer.AccountRevision)
	return err
}

func (s *TokenStore) RetireAssistantToken(ctx context.Context, issuer auth.Principal, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE mcp_tokens SET revoked_at=clock_timestamp()
		WHERE deployment_id=$1 AND domain_id=$2 AND issuer_id=$3 AND issuer_role=$4 AND token_id=$5
			AND issuer_revision=$6 AND assistant AND revoked_at IS NULL`,
		s.deploymentID, s.domainID, issuer.SubjectID, issuer.Role, id, issuer.AccountRevision)
	return err
}
