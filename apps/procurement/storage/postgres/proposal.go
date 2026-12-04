package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	frameworkdb "grad/framework/storage/postgres"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

// ProposalStore scopes proposal cards and admission receipts to a deployment
// and domain. Operations run after the short admission transaction commits.
type ProposalStore struct {
	pool                 *pgxpool.Pool
	deployment, domainID string
}

var _ domain.ProposalRepository = (*ProposalStore)(nil)

func NewProposalStore(pool *pgxpool.Pool, deployment, domainID string) *ProposalStore {
	return &ProposalStore{pool: pool, deployment: deployment, domainID: domainID}
}

func (s *ProposalStore) CreateProposal(ctx context.Context, scope domain.ProposalScope, tokenID string, terms domain.ProposalTerms, lifetime time.Duration) (domain.OperationProposal, error) {
	if scope.Principal.DomainID != s.domainID {
		return domain.OperationProposal{}, registry.Reject(protocol.ErrCodePolicyDenied)
	}
	card := domain.OperationProposal{ID: protocol.NewUUID(), Terms: terms}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockProposalSession(ctx, tx, s.scopeArgs(scope, card.ID)[:6]); err != nil {
			return err
		}
		var eligible string
		err := tx.QueryRow(ctx, `SELECT token_id FROM mcp_tokens WHERE deployment_id=$1 AND domain_id=$2
			AND issuer_id=$3 AND issuer_role=$4 AND issuer_revision=$5 AND assistant_session_digest=$6
			AND token_id=$7 AND kind='USER' AND assistant AND revoked_at IS NULL
			AND expires_at>clock_timestamp() FOR SHARE`, append(s.scopeArgs(scope, card.ID)[:6], tokenID)...).Scan(&eligible)
		if err != nil {
			return missing(err, "active assistant request not found")
		}
		return tx.QueryRow(ctx, `INSERT INTO operation_proposals
		(deployment_id,domain_id,owner,owner_role,account_revision,session_digest,proposal_id,request_token_id,terms,request_key,expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,clock_timestamp()+$11::bigint*interval '1 microsecond')
		RETURNING version,expires_at`, s.deployment, s.domainID, scope.Principal.SubjectID, scope.Principal.Role,
			scope.Principal.AccountRevision, scope.Session[:], card.ID, tokenID, terms, "proposal/"+card.ID, lifetime.Microseconds()).
			Scan(&card.Version, &card.ExpiresAt)
	})
	return card, err
}

// ProposalsForRequest publishes the cards from a successful chat for its
// browser session. Prepared cards remain ineligible for editing or admission
// until published. Model output supplies neither the card ID nor its terms.
func (s *ProposalStore) ProposalsForRequest(ctx context.Context, scope domain.ProposalScope, id string) ([]domain.OperationProposal, error) {
	if scope.Principal.DomainID != s.domainID {
		return nil, registry.Reject(protocol.ErrCodePolicyDenied)
	}
	rows, err := s.pool.Query(ctx, `WITH exposed AS (
		UPDATE operation_proposals SET presented_at=COALESCE(presented_at,clock_timestamp())
		WHERE deployment_id=$1 AND domain_id=$2 AND owner=$3 AND owner_role=$4 AND account_revision=$5
		AND session_digest=$6 AND request_token_id=$7 RETURNING proposal_id,version,terms,expires_at
	) SELECT proposal_id,version,terms,expires_at FROM exposed ORDER BY expires_at,proposal_id`, s.scopeArgs(scope, id)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.OperationProposal, error) {
		var card domain.OperationProposal
		err := row.Scan(&card.ID, &card.Version, &card.Terms, &card.ExpiresAt)
		return card, err
	})
}

func (s *ProposalStore) PresentedProposals(ctx context.Context, scope domain.ProposalScope) ([]domain.PresentedProposal, error) {
	if scope.Principal.DomainID != s.domainID {
		return nil, registry.Reject(protocol.ErrCodePolicyDenied)
	}
	rows, err := s.pool.Query(ctx, `SELECT proposal_id,version,terms,expires_at,receipt FROM operation_proposals
		WHERE deployment_id=$1 AND domain_id=$2 AND owner=$3 AND owner_role=$4 AND account_revision=$5
		AND session_digest=$6 AND presented_at IS NOT NULL ORDER BY presented_at DESC,proposal_id LIMIT 16`,
		s.scopeArgs(scope, "")[:6]...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.PresentedProposal, error) {
		var card domain.PresentedProposal
		err := row.Scan(&card.ID, &card.Version, &card.Terms, &card.ExpiresAt, &card.Receipt)
		return card, err
	})
}

// EditPurchaseProposal advances the visible card and its underlying draft
// version atomically. save must use only the local workflow repository.
func (s *ProposalStore) EditPurchaseProposal(ctx context.Context, scope domain.ProposalScope, ref domain.ProposalRef,
	save func(context.Context, domain.Draft) (domain.Draft, error)) (domain.OperationProposal, error) {
	if scope.Principal.DomainID != s.domainID {
		return domain.OperationProposal{}, registry.Reject(protocol.ErrCodePolicyDenied)
	}
	args := s.scopeArgs(scope, ref.ID)
	card := domain.OperationProposal{ID: ref.ID}
	err := frameworkdb.RunInTx(ctx, s.pool, func(tx frameworkdb.Tx) error {
		if err := lockProposalSession(ctx, tx, args[:6]); err != nil {
			return err
		}
		var admitted bool
		err := tx.QueryRow(ctx, `SELECT version,terms,expires_at,admitted_at IS NOT NULL
			FROM operation_proposals WHERE `+proposalScope+` AND presented_at IS NOT NULL FOR UPDATE`, args...).
			Scan(&card.Version, &card.Terms, &card.ExpiresAt, &admitted)
		if err != nil {
			return missing(err, "proposal not found")
		}
		if admitted || card.Version != ref.Version || card.Terms.Kind != domain.ProposePurchase || card.Terms.Draft == nil {
			return domain.ErrProposalVersion
		}
		now, err := tx.ClockTimestamp(ctx)
		if err != nil {
			return err
		}
		if !now.Before(card.ExpiresAt) {
			return domain.ErrProposalExpired
		}
		draft, err := save(frameworkdb.TransactionContext(ctx, tx), *card.Terms.Draft)
		if err != nil {
			return err
		}
		card.Terms.Draft = &draft
		return tx.QueryRow(ctx, `UPDATE operation_proposals SET version=version+1,terms=$8 WHERE `+proposalScope+` RETURNING version`,
			append(args, card.Terms)...).Scan(&card.Version)
	})
	return card, err
}

const proposalScope = `deployment_id=$1 AND domain_id=$2 AND owner=$3 AND owner_role=$4 AND account_revision=$5 AND session_digest=$6 AND proposal_id=$7`

func (s *ProposalStore) scopeArgs(scope domain.ProposalScope, id string) []any {
	return []any{s.deployment, scope.Principal.DomainID, scope.Principal.SubjectID, scope.Principal.Role,
		scope.Principal.AccountRevision, scope.Session[:], id}
}

// Lock the session before the proposal so logout and account rotation can
// invalidate subsequent admissions without changing their persisted receipts.
func lockProposalSession(ctx context.Context, tx pgx.Tx, args []any) error {
	var present int
	err := tx.QueryRow(ctx, `SELECT 1 FROM sessions AS s JOIN accounts AS a USING (deployment_id,domain_id,username)
		WHERE s.deployment_id=$1 AND s.domain_id=$2 AND a.subject_id=$3 AND a.role=$4 AND a.auth_revision=$5
		AND s.session_digest=$6 AND s.expires_at>clock_timestamp() FOR SHARE OF s`, args...).Scan(&present)
	return missing(err, "proposal not found")
}

// ClaimProposal admits the current published version or resumes a previously
// admitted operation with its original key, including during a rolling upgrade.
func (s *ProposalStore) ClaimProposal(ctx context.Context, scope domain.ProposalScope, ref domain.ProposalRef, lifetime time.Duration) (domain.ProposalClaim, error) {
	if scope.Principal.DomainID != s.domainID {
		return domain.ProposalClaim{}, registry.NewError("NOT_FOUND", "proposal not found")
	}
	args := s.scopeArgs(scope, ref.ID)
	claim := domain.ProposalClaim{Proposal: domain.OperationProposal{ID: ref.ID}}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockProposalSession(ctx, tx, args[:6]); err != nil {
			return err
		}
		var admittedAt, leasedUntil *time.Time
		err := tx.QueryRow(ctx, `SELECT version,terms,expires_at,request_key,admitted_at,leased_until,receipt
			FROM operation_proposals WHERE `+proposalScope+` AND (presented_at IS NOT NULL OR admitted_at IS NOT NULL)
			FOR UPDATE`, args...).Scan(&claim.Proposal.Version, &claim.Proposal.Terms, &claim.Proposal.ExpiresAt,
			&claim.Key, &admittedAt, &leasedUntil, &claim.Receipt)
		if err != nil {
			return missing(err, "proposal not found")
		}
		if claim.Proposal.Version != ref.Version {
			return domain.ErrProposalVersion
		}
		if claim.Receipt != nil {
			return nil
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		if admittedAt == nil && !now.Before(claim.Proposal.ExpiresAt) {
			return domain.ErrProposalExpired
		}
		if leasedUntil != nil && now.Before(*leasedUntil) {
			return nil
		}
		claim.LeaseID = protocol.NewUUID()
		_, err = tx.Exec(ctx, `UPDATE operation_proposals
			SET admitted_at=COALESCE(admitted_at,$8),lease_id=$9,leased_until=$10 WHERE `+proposalScope,
			append(args, now, claim.LeaseID, now.Add(lifetime))...)
		return err
	})
	return claim, err
}

func (s *ProposalStore) FinishProposal(ctx context.Context, scope domain.ProposalScope, claim domain.ProposalClaim, receipt *domain.OperationReceipt) error {
	if scope.Principal.DomainID != s.domainID || claim.LeaseID == "" {
		return registry.Reject(protocol.ErrCodeStateChanged)
	}
	var q frameworkdb.Querier = s.pool
	if tx, ok := frameworkdb.Transaction(ctx); ok {
		q = tx
	}
	tag, err := q.Exec(ctx, `UPDATE operation_proposals SET receipt=$10,lease_id=NULL,leased_until=NULL
		WHERE `+proposalScope+` AND version=$8 AND ((lease_id=$9 AND leased_until>clock_timestamp()) OR receipt=$10)`,
		append(s.scopeArgs(scope, claim.Proposal.ID), claim.Proposal.Version, claim.LeaseID, receipt)...)
	return changed(err, tag.RowsAffected())
}
