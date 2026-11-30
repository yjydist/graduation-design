package dao

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/internal/registrymodel"
	"grad/protocol"

	preg "grad/protocol/registry"
)

// RegistryStore persists management operations, identity challenges and delivery material.
type RegistryStore struct {
	pool *pgxpool.Pool
}

func NewRegistryStore(pool *pgxpool.Pool) *RegistryStore {
	return &RegistryStore{pool: pool}
}

func (s *RegistryStore) PublishedGrant(ctx context.Context, key registrymodel.GrantKey) (registrymodel.GrantMaterial, error) {
	return s.readGrant(ctx, "grant_outbox", key)
}

func (s *RegistryStore) ReceivedGrant(ctx context.Context, key registrymodel.GrantKey) (registrymodel.GrantMaterial, error) {
	return s.readGrant(ctx, "wallet_receipts", key)
}

func (s *RegistryStore) readGrant(ctx context.Context, table string, key registrymodel.GrantKey) (registrymodel.GrantMaterial, error) {
	var material registrymodel.GrantMaterial
	err := s.pool.QueryRow(ctx, `SELECT package_json, package_digest FROM `+table+
		` WHERE deployment_id=$1 AND recipient=$2 AND grant_id=$3`,
		key.DeploymentID, key.Recipient, key.ID).Scan(&material.JSON, &material.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return material, preg.NewError(preg.ErrCodeMaterialNotSynced, "grant material has not been delivered")
	}
	return material, err
}

func (s *RegistryStore) PublishCertification(ctx context.Context, c registrymodel.CertificationPublication) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO certification_outbox(
		deployment_id, domain_id, certification_id, recipient, cert_jws, cert_digest,
		root_key_version, tx_id, block_no, created_at
	) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
	ON CONFLICT(deployment_id, domain_id, certification_id, recipient) DO UPDATE SET
		cert_jws=EXCLUDED.cert_jws, cert_digest=EXCLUDED.cert_digest,
		root_key_version=EXCLUDED.root_key_version, tx_id=EXCLUDED.tx_id, block_no=EXCLUDED.block_no`,
		c.DeploymentID, c.DomainID, c.ID, c.Recipient, c.JWS, c.Digest, c.RootKeyVersion, c.TxID, c.BlockNumber, c.PublishedAt)
	return err
}

func (s *RegistryStore) PublishedCertification(ctx context.Context, key registrymodel.CertificationKey) (registrymodel.CertificationMaterial, error) {
	var out registrymodel.CertificationMaterial
	err := s.pool.QueryRow(ctx, `SELECT cert_jws, cert_digest FROM certification_outbox
		WHERE deployment_id=$1 AND domain_id=$2 AND certification_id=$3 AND recipient=$4`,
		key.DeploymentID, key.DomainID, key.ID, key.Recipient).Scan(&out.JWS, &out.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, preg.NewError(preg.ErrCodeMaterialNotSynced,
			fmt.Sprintf("certification %s for domain %s not synced in outbox for %s", key.ID, key.DomainID, key.Recipient))
	}
	return out, err
}

func (s *RegistryStore) ReceiveCertification(ctx context.Context, key registrymodel.CertificationKey, c registrymodel.CertificationMaterial, now int64) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO certification_receipts(
		deployment_id, domain_id, certification_id, recipient, cert_jws, cert_digest, received_at
	) VALUES($1,$2,$3,$4,$5,$6,$7)
	ON CONFLICT(deployment_id, domain_id, certification_id, recipient) DO UPDATE SET
		cert_jws=EXCLUDED.cert_jws, cert_digest=EXCLUDED.cert_digest, received_at=EXCLUDED.received_at`,
		key.DeploymentID, key.DomainID, key.ID, key.Recipient, c.JWS, c.Digest, now)
	return err
}

func (s *RegistryStore) HasCertification(ctx context.Context, deploymentID, domainID string) (bool, error) {
	var present bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM certification_receipts WHERE ($1='' OR deployment_id=$1) AND domain_id=$2 AND cert_jws<>''
		UNION ALL
		SELECT 1 FROM certification_outbox WHERE ($1='' OR deployment_id=$1) AND domain_id=$2 AND cert_jws<>''
	)`, deploymentID, domainID).Scan(&present)
	return present, err
}

func (s *RegistryStore) SyncedCertification(ctx context.Context, deploymentID, domainID, id, digest string) (string, error) {
	var jws string
	for _, table := range []string{"certification_receipts", "certification_outbox"} {
		err := s.pool.QueryRow(ctx, `SELECT cert_jws FROM `+table+`
			WHERE deployment_id=$1 AND domain_id=$2 AND certification_id=$3 AND cert_digest=$4 LIMIT 1`,
			deploymentID, domainID, id, digest).Scan(&jws)
		if !errors.Is(err, pgx.ErrNoRows) {
			return jws, err
		}
	}
	return "", preg.NewError(preg.ErrCodeMaterialNotSynced, fmt.Sprintf("domain %s certification %s JWS not synced", domainID, id))
}

// PublishGrant and ReceiveGrant preserve the first package for each key. A
// concurrent identical write is a no-op, while a different digest is rejected.
func (s *RegistryStore) PublishGrant(ctx context.Context, p registrymodel.GrantPublication) error {
	return s.writeGrant(ctx, "grant_outbox", p.GrantKey, p.GrantMaterial, func(tx Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO grant_outbox(
			deployment_id, recipient, grant_id, package_json, package_digest, tx_id, block_no, created_at
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`,
			p.DeploymentID, p.Recipient, p.ID, p.JSON, p.Digest, p.TxID, p.BlockNumber, p.PublishedAt)
		return err
	})
}

func (s *RegistryStore) ReceiveGrant(ctx context.Context, key registrymodel.GrantKey, material registrymodel.GrantMaterial, now int64) error {
	return s.writeGrant(ctx, "wallet_receipts", key, material, func(tx Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO wallet_receipts(
			deployment_id, recipient, grant_id, package_json, package_digest, received_at
		) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			key.DeploymentID, key.Recipient, key.ID, material.JSON, material.Digest, now)
		return err
	})
}

func (s *RegistryStore) writeGrant(ctx context.Context, table string, key registrymodel.GrantKey, material registrymodel.GrantMaterial, insert func(Tx) error) error {
	return RunInTx(ctx, s.pool, func(tx Tx) error {
		if err := insert(tx); err != nil {
			return err
		}
		var digest string
		if err := tx.QueryRow(ctx, `SELECT package_digest FROM `+table+
			` WHERE deployment_id=$1 AND recipient=$2 AND grant_id=$3`,
			key.DeploymentID, key.Recipient, key.ID).Scan(&digest); err != nil {
			return err
		}
		if digest != material.Digest {
			return preg.NewError(preg.ErrCodeDeliveryConflict, "grant key is already bound to a different package")
		}
		return nil
	})
}

// WriteOperation serializes changes to one operation without holding any
// connection during backend preflight or submission.
func (s *RegistryStore) WriteOperation(ctx context.Context, id string, write func(context.Context) error) error {
	return RunInTx(ctx, s.pool, func(tx Tx) error {
		if err := tx.AdvisoryXactLock(ctx, id); err != nil {
			return err
		}
		return write(TransactionContext(ctx, tx))
	})
}

func (s *RegistryStore) queryer(ctx context.Context) Querier {
	if tx, ok := Transaction(ctx); ok {
		return tx
	}
	return s.pool
}

const operationViewFields = `operation_id, operation_key, method, tx_id, stage, status, validation_code, failure_code,
	block_no, block_hash, transaction_index, observed_peer, delivered`

func (s *RegistryStore) OperationByKey(ctx context.Context, scope registrymodel.OperationScope) (*registrymodel.AcceptedOperation, error) {
	rows, err := s.queryer(ctx).Query(ctx, `SELECT `+operationViewFields+`, payload_hash
		FROM operations WHERE deployment_id=$1 AND caller_msp_id=$2 AND caller_fingerprint=$3 AND method=$4 AND operation_key=$5`,
		scope.DeploymentID, scope.Caller.MSPID, scope.Caller.CertificateSHA256, scope.Method, scope.Key)
	if err != nil {
		return nil, err
	}
	existing, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[registrymodel.AcceptedOperation])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &existing, err
}

func (s *RegistryStore) InsertOperation(ctx context.Context, req registrymodel.OperationRequest, txID string) error {
	_, err := s.queryer(ctx).Exec(ctx, `INSERT INTO operations(
		deployment_id, operation_key, operation_id, caller_msp_id, caller_fingerprint,
		method, tx_id, stage, status, payload_hash, request_json
	) VALUES($1,$2,$3,$4,$5,$6,$7,'ACCEPT','PENDING',$8,$9)`,
		req.DeploymentID, req.Key, req.ID, req.Caller.MSPID, req.Caller.CertificateSHA256, req.Method, txID, req.PayloadHash, req.Input)
	return err
}

func (s *RegistryStore) Operation(ctx context.Context, deploymentID, id string) (*registrymodel.OperationView, error) {
	rows, err := s.queryer(ctx).Query(ctx, `SELECT `+operationViewFields+` FROM operations WHERE deployment_id=$1 AND operation_id=$2`,
		deploymentID, id)
	if err != nil {
		return nil, err
	}
	view, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[registrymodel.OperationView])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, preg.NewError(preg.ErrCodeOperationUnknown, fmt.Sprintf("unknown operationId %q", id))
	}
	return &view, err
}

func (s *RegistryStore) OperationOwner(ctx context.Context, deploymentID, id string) (preg.Management, error) {
	var caller preg.Management
	err := s.pool.QueryRow(ctx, `SELECT caller_msp_id, caller_fingerprint FROM operations WHERE deployment_id=$1 AND operation_id=$2`,
		deploymentID, id).Scan(&caller.MSPID, &caller.CertificateSHA256)
	if errors.Is(err, pgx.ErrNoRows) {
		return preg.Management{}, preg.NewError(preg.ErrCodeOperationUnknown, fmt.Sprintf("unknown operationId %q", id))
	}
	return caller, err
}

func (s *RegistryStore) LockOperationStatus(ctx context.Context, deploymentID, id string) (string, error) {
	var current string
	err := s.queryer(ctx).QueryRow(ctx, `SELECT status FROM operations WHERE deployment_id=$1 AND operation_id=$2 FOR UPDATE`,
		deploymentID, id).Scan(&current)
	return current, err
}

func (s *RegistryStore) MarkOperationDelivered(ctx context.Context, deploymentID, id string) error {
	_, err := s.queryer(ctx).Exec(ctx, `UPDATE operations SET delivered=TRUE, updated_at=NOW() WHERE deployment_id=$1 AND operation_id=$2`,
		deploymentID, id)
	return err
}

func (s *RegistryStore) UpdateOperation(ctx context.Context, deploymentID string, view registrymodel.OperationView) error {
	_, err := s.queryer(ctx).Exec(ctx, `UPDATE operations SET
		stage=$3, status=$4, tx_id=CASE WHEN $5<>'' THEN $5 ELSE tx_id END,
		block_no=$6, block_hash=$7, validation_code=$8, failure_code=$9, delivered=delivered OR $10,
		transaction_index=$11, observed_peer=$12, updated_at=NOW()
		WHERE deployment_id=$1 AND operation_id=$2`,
		deploymentID, view.OperationID, view.Stage, view.Status, view.TxID, view.BlockNumber, view.BlockHash,
		view.ValidationCode, view.FailureCode, view.Delivered, view.TransactionIndex, view.ObservedPeer)
	return err
}

func (s *RegistryStore) PendingOperations(ctx context.Context, deploymentID string) ([]registrymodel.PendingOperation, error) {
	rows, err := s.pool.Query(ctx, `SELECT operation_key, operation_id, caller_msp_id, caller_fingerprint, method, request_json
		FROM operations WHERE deployment_id=$1 AND status='PENDING' AND request_json IS NOT NULL ORDER BY operation_key`, deploymentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByName[registrymodel.PendingOperation])
}

func (s *RegistryStore) LockRecoveryChallenge(ctx context.Context, depID, id string) (registrymodel.RecoveryChallenge, error) {
	rows, err := s.queryer(ctx).Query(ctx, `SELECT challenge_json, challenge_sha256, consumed, issued_at, expires_at,
		FLOOR(EXTRACT(EPOCH FROM clock_timestamp()))::bigint AS now_epoch
		FROM recovery_challenges WHERE deployment_id=$1 AND challenge_id=$2 FOR UPDATE`, depID, id)
	if err != nil {
		return registrymodel.RecoveryChallenge{}, err
	}
	challenge, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[registrymodel.RecoveryChallenge])
	if errors.Is(err, pgx.ErrNoRows) {
		return challenge, preg.NewError(preg.ErrCodeChallengeUnknown, "server-issued recovery challenge required")
	}
	return challenge, err
}

func (s *RegistryStore) ConsumeRecoveryChallenge(ctx context.Context, depID, id, operationID string, now int64) error {
	_, err := s.queryer(ctx).Exec(ctx, `UPDATE recovery_challenges SET consumed=TRUE, consumed_by_operation_id=$3, consumed_at=$4
		WHERE deployment_id=$1 AND challenge_id=$2`, depID, id, operationID, now)
	return err
}

func (s *RegistryStore) RecoveryApproval(ctx context.Context, scope registrymodel.OperationScope, id string) ([]byte, error) {
	var challenge []byte
	err := s.pool.QueryRow(ctx, `SELECT c.challenge_json
		FROM recovery_challenges c
		JOIN operations o ON o.deployment_id=c.deployment_id AND o.operation_id=c.consumed_by_operation_id
		WHERE c.deployment_id=$1 AND o.operation_id=$2 AND o.operation_key=$3
		  AND o.caller_msp_id=$4 AND o.caller_fingerprint=$5 AND c.consumed AND o.method='RecoverIdentity'`,
		scope.DeploymentID, id, scope.Key, scope.Caller.MSPID, scope.Caller.CertificateSHA256).Scan(&challenge)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, preg.NewError(preg.ErrCodeRecoveryProofInvalid, "durable recovery approval unavailable")
	}
	return challenge, err
}

func (s *RegistryStore) InsertRegistrationChallenge(ctx context.Context, c protocol.RegistrationChallenge, digest string, canonical []byte) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO registration_challenges(
		challenge_id, deployment_id, challenge_sha256, msp_id, certificate_sha256,
		domain_id, subject_id, app_key_id, nonce, challenge_json, issued_at, expires_at
	) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, c.ChallengeID, c.DeploymentID, digest,
		c.ManagementIdentity.MSPID, c.ManagementIdentity.CertificateSHA256,
		c.DomainID, c.SubjectID, c.AppKeyID, c.Nonce, canonical, c.IssuedAt, c.ExpiresAt)
	return err
}

func (s *RegistryStore) InsertRecoveryChallenge(ctx context.Context, c protocol.RecoveryChallenge, digest string, canonical []byte) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO recovery_challenges(
		challenge_id, deployment_id, challenge_sha256, domain_id, subject_id, account_commitment,
		old_msp_id, old_certificate_sha256, new_msp_id, new_certificate_sha256,
		expected_revision, expected_key_version, new_app_key_id, new_app_key_version,
		nonce, challenge_json, issued_at, expires_at
	) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		c.ChallengeID, c.DeploymentID, digest, c.DomainID, c.SubjectID, c.AccountCommitment,
		c.OldManagementIdentity.MSPID, c.OldManagementIdentity.CertificateSHA256, c.NewManagementIdentity.MSPID,
		c.NewManagementIdentity.CertificateSHA256, c.ExpectedRevision, c.ExpectedKeyVersion, c.NewAppKeyID,
		c.NewAppKeyVersion, c.Nonce, canonical, c.IssuedAt, c.ExpiresAt)
	return err
}

func (s *RegistryStore) LockRegistrationChallenge(ctx context.Context, id string) (registrymodel.RegistrationChallenge, error) {
	q := s.queryer(ctx)
	var challenge registrymodel.RegistrationChallenge
	err := q.QueryRow(ctx, `SELECT deployment_id, challenge_sha256, msp_id, certificate_sha256,
		domain_id, subject_id, app_key_id, nonce, issued_at, expires_at, consumed
		FROM registration_challenges WHERE challenge_id=$1 FOR UPDATE`, id).Scan(
		&challenge.DeploymentID, &challenge.ChallengeSHA256, &challenge.MSPID, &challenge.CertificateSHA256,
		&challenge.DomainID, &challenge.SubjectID, &challenge.AppKeyID, &challenge.Nonce,
		&challenge.IssuedAt, &challenge.ExpiresAt, &challenge.Consumed)
	if errors.Is(err, pgx.ErrNoRows) {
		return challenge, preg.NewError(preg.ErrCodeChallengeUnknown, "unknown registration challenge")
	}
	if err != nil {
		return challenge, err
	}
	// Read the reservation in a fresh statement after obtaining the row lock.
	err = q.QueryRow(ctx, `SELECT operation_id, payload_hash FROM registration_submission_leases WHERE challenge_id=$1`, id).
		Scan(&challenge.OperationID, &challenge.PayloadHash)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return challenge, err
}

func (s *RegistryStore) RegistrationRecorded(ctx context.Context, challengeID, operationID, digest string) (bool, error) {
	var recorded bool
	var existingHash string
	err := s.queryer(ctx).QueryRow(ctx, `SELECT o.payload_hash, o.status='CONFIRMED' AND EXISTS (
		SELECT 1 FROM registration_challenges c WHERE c.challenge_id=$2
		AND c.consumed AND c.consumed_by_operation_id=o.operation_id
	) FROM operations o WHERE o.operation_id=$1`, operationID, challengeID).Scan(&existingHash, &recorded)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	case existingHash != digest:
		return false, preg.NewError(preg.ErrCodeIdempotencyConflict, "registration key already used for another request")
	case !recorded:
		return false, preg.NewError(preg.ErrCodeStateUnavailable, "confirmed registration evidence unavailable")
	}
	return true, nil
}

// ClaimRegistration reserves the challenge for the exact operation across retry
// attempts. Only an expired claim with the same binding can be reclaimed.
func (s *RegistryStore) ClaimRegistration(ctx context.Context, challengeID string, req registrymodel.OperationRequest) (string, error) {
	var token string
	err := s.queryer(ctx).QueryRow(ctx, `INSERT INTO registration_submission_leases
		(challenge_id, operation_id, payload_hash, claim_token, expires_at)
		VALUES ($1,$2,$3,$4::uuid,clock_timestamp() + interval '1 minute')
		ON CONFLICT (challenge_id) DO UPDATE SET claim_token=EXCLUDED.claim_token, expires_at=EXCLUDED.expires_at
		WHERE registration_submission_leases.operation_id=EXCLUDED.operation_id
		  AND registration_submission_leases.payload_hash=EXCLUDED.payload_hash
		  AND registration_submission_leases.expires_at <= clock_timestamp()
		RETURNING claim_token::text`,
		challengeID, req.ID, req.PayloadHash, protocol.NewUUID()).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", preg.NewError(preg.ErrCodeStateUnavailable, "registration submission in progress")
	}
	return token, err
}

// FinishRegistration consumes the challenge and records the original commit as
// one write. The caller must hold the operation and challenge locks.
func (s *RegistryStore) FinishRegistration(ctx context.Context, challengeID string, req registrymodel.OperationRequest, token string, view registrymodel.OperationView, now int64) error {
	q := s.queryer(ctx)
	claimed, err := q.Exec(ctx, `DELETE FROM registration_submission_leases
		WHERE challenge_id=$1 AND operation_id=$2 AND payload_hash=$3 AND claim_token=$4::uuid AND expires_at > clock_timestamp()`,
		challengeID, req.ID, req.PayloadHash, token)
	if err != nil {
		return err
	}
	if claimed.RowsAffected() != 1 {
		return preg.NewError(preg.ErrCodeStateUnavailable, "registration claim expired")
	}
	if _, err := q.Exec(ctx, `UPDATE registration_challenges SET consumed=TRUE, consumed_by_operation_id=$2, consumed_at=$3
		WHERE challenge_id=$1`, challengeID, req.ID, now); err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO operations(
		deployment_id, operation_key, operation_id, caller_msp_id, caller_fingerprint,
		method, tx_id, block_no, block_hash, transaction_index, observed_peer, stage, status, validation_code, payload_hash
	) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'COMMIT','CONFIRMED','VALID',$12)`,
		req.DeploymentID, req.Key, req.ID, req.Caller.MSPID, req.Caller.CertificateSHA256, req.Method,
		view.TxID, view.BlockNumber, view.BlockHash, view.TransactionIndex, view.ObservedPeer, req.PayloadHash)
	return err
}

// ReleaseRegistration allows the original request to retry a submission that did
// not return confirmed evidence, retaining the immutable binding.
func (s *RegistryStore) ReleaseRegistration(ctx context.Context, challengeID, token string) error {
	_, err := s.pool.Exec(ctx, `UPDATE registration_submission_leases SET expires_at=clock_timestamp()
		WHERE challenge_id=$1 AND claim_token=$2::uuid`, challengeID, token)
	return err
}

type GrantStore struct {
	pool         *pgxpool.Pool
	deploymentID string
	domainID     string
}

func NewGrantStore(pool *pgxpool.Pool, deploymentID, domainID string) *GrantStore {
	return &GrantStore{pool: pool, deploymentID: deploymentID, domainID: domainID}
}

func (s *GrantStore) SaveIssuance(ctx context.Context, issue registrymodel.GrantIssuance) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO workbench_grant_issue
		(deployment_id, domain_id, grant_id, issuer_did, operation_key, request_digest, grant_jws)
		VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`,
		s.deploymentID, s.domainID, issue.ID, issue.Issuer, issue.Key, issue.RequestDigest, issue.JWS)
	return err
}

func (s *GrantStore) Issuance(ctx context.Context, id string) (*registrymodel.GrantIssuance, error) {
	issue := registrymodel.GrantIssuance{ID: id}
	err := s.pool.QueryRow(ctx, `SELECT issuer_did,operation_key,request_digest,grant_jws FROM workbench_grant_issue
		WHERE deployment_id=$1 AND domain_id=$2 AND grant_id=$3`, s.deploymentID, s.domainID, id).
		Scan(&issue.Issuer, &issue.Key, &issue.RequestDigest, &issue.JWS)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &issue, err
}
