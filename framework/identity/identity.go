package identity

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"grad/framework/ledger"
	"grad/protocol"
	preg "grad/protocol/registry"
)

// IssueChallengeRequest defines parameters for issuing a single-use registration challenge.
type IssueChallengeRequest struct {
	ChallengeID       string
	DomainID          string
	SubjectID         string
	AppKeyID          string
	AppKeyVersion     uint64
	AppPublicKey      string
	DIDDocumentDigest string
	AccountCommitment string
	MSPID             string
	CertificateSHA256 string
	IssuedAt          int64
	TTLSeconds        int64
}

// RegistrationCoordinator manages identity registration and recovery challenges
// and dual-proof verification in PostgreSQL.
type RegistrationCoordinator struct {
	store ChallengeStore
}

func NewRegistrationCoordinator(store ChallengeStore) *RegistrationCoordinator {
	return &RegistrationCoordinator{store: store}
}

// IssueRegistrationChallenge creates and persists a fresh single-use registration challenge
// in registration_challenges.
func (rc *RegistrationCoordinator) IssueRegistrationChallenge(
	ctx context.Context,
	dep protocol.DeploymentBinding,
	req IssueChallengeRequest,
) (*protocol.RegistrationChallenge, string, error) {
	if rc == nil || rc.store == nil {
		return nil, "", preg.NewError(preg.ErrCodeStateUnavailable, "registration store not configured")
	}
	depID, err := protocol.ComputeDeploymentID(dep)
	if err != nil {
		return nil, "", err
	}
	nonce, err := protocol.GenerateNonce()
	if err != nil {
		return nil, "", err
	}
	chalID := req.ChallengeID
	if chalID == "" {
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			return nil, "", err
		}
		chalID = "urn:grad:reg-challenge:" + hex.EncodeToString(raw)
	}
	ttl := req.TTLSeconds
	if ttl <= 0 {
		ttl = 60
	}
	keyVer := req.AppKeyVersion
	if keyVer == 0 {
		keyVer = 1
	}
	chal := &protocol.RegistrationChallenge{
		AccountCommitment: req.AccountCommitment,
		AppKeyID:          req.AppKeyID,
		AppKeyVersion:     keyVer,
		AppPublicKey:      req.AppPublicKey,
		ChallengeID:       chalID,
		DeploymentID:      depID,
		DIDDocumentDigest: req.DIDDocumentDigest,
		DomainID:          req.DomainID,
		ExpiresAt:         req.IssuedAt + ttl,
		IssuedAt:          req.IssuedAt,
		ManagementIdentity: protocol.ManagementIdentity{
			MSPID:             req.MSPID,
			CertificateSHA256: req.CertificateSHA256,
		},
		Nonce:     nonce,
		Purpose:   protocol.RegistrationChallengePurpose,
		SubjectID: req.SubjectID,
	}
	jcsBytes, err := protocol.MarshalJCS(chal)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(jcsBytes)
	chalSHA256 := hex.EncodeToString(sum[:])

	err = rc.store.InsertRegistrationChallenge(ctx, *chal, chalSHA256, jcsBytes)
	if err != nil {
		return nil, "", err
	}
	return chal, chalSHA256, nil
}

// AcceptRegistrationBundle validates a submitted ManagementDualProofBundle against the persisted
// registration challenge, optional authorized MSP certificates, and optional DID document before
// atomically consuming the challenge and persisting the operations record.
func (rc *RegistrationCoordinator) AcceptRegistrationBundle(
	ctx context.Context,
	operationKey string,
	caller preg.Management,
	bundle *protocol.ManagementDualProofBundle,
	expectedMSPID string,
	authorizedCerts []*x509.Certificate,
	didDocBytes []byte,
	now int64,
	submitFn func(context.Context, string) (*ledger.OperationReceipt, error),
) error {
	if rc == nil || rc.store == nil {
		return preg.NewError(preg.ErrCodeStateUnavailable, "registration store not configured")
	}
	if !caller.Valid() {
		return preg.Reject(preg.ErrCodeIdentityManagementForbidden)
	}
	if bundle == nil {
		return preg.NewError(preg.ErrCodeInvalidSchema, "nil ManagementDualProofBundle")
	}
	if bundle.ManagementSignatureDER == "" || bundle.ManagementCertificateDER == "" ||
		bundle.AppJWSProtected == "" || bundle.AppJWSSignature == "" {
		return preg.NewError(preg.ErrCodeRegistrationProofInvalid, "missing management or DID proof")
	}

	const method = "RegisterIdentity"
	operationID := ManagementOperationID(bundle.DeploymentID, caller, method, operationKey)
	payloadHash, err := protocol.DigestValueJCS(bundle)
	if err != nil {
		return err
	}

	req := OperationRequest{
		OperationScope: OperationScope{DeploymentID: bundle.DeploymentID, Caller: caller, Method: method, Key: operationKey},
		ID:             operationID, PayloadHash: payloadHash,
	}
	challengeID := bundle.Challenge.ChallengeID
	var token string
	err = rc.store.WriteOperation(ctx, operationID, func(writeCtx context.Context) error {
		recorded, err := rc.store.RegistrationRecorded(writeCtx, challengeID, operationID, payloadHash)
		if recorded || err != nil {
			return err
		}
		stored, err := rc.store.LockRegistrationChallenge(writeCtx, challengeID)
		if err != nil {
			return err
		}
		if stored.OperationID != "" {
			if stored.OperationID != operationID {
				return preg.NewError(preg.ErrCodeChallengeReplay, "registration challenge already reserved")
			}
			if stored.PayloadHash != payloadHash {
				return preg.NewError(preg.ErrCodeIdempotencyConflict, "registration key already used for another request")
			}
		}
		if err := validateRegistrationProof(bundle, stored, expectedMSPID, authorizedCerts, didDocBytes, now); err != nil {
			return err
		}
		if submitFn == nil {
			return preg.NewError(preg.ErrCodeStateUnavailable, "registration submission unavailable")
		}
		token, err = rc.store.ClaimRegistration(writeCtx, challengeID, req)
		return err
	})
	if err != nil || token == "" {
		return err
	}

	attempt, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	res, err := submitFn(attempt, operationID)
	if err == nil && (!res.Confirmed() || res.Key != operationID || !hasValidCommit(res.TxID, res.Commit)) {
		err = preg.NewError(preg.ErrCodeStateUnavailable, "confirmed registration transaction evidence required")
	}
	if err != nil {
		return rc.releaseRegistration(ctx, challengeID, token, err)
	}

	view := OperationView{
		TxID:             res.TxID,
		BlockNumber:      int64(res.Commit.Number),
		BlockHash:        res.Commit.Hash,
		TransactionIndex: &res.Commit.Index,
		ObservedPeer:     &res.Commit.ObservedPeer,
	}
	err = rc.store.WriteOperation(ctx, operationID, func(writeCtx context.Context) error {
		if _, err := rc.store.LockRegistrationChallenge(writeCtx, challengeID); err != nil {
			return err
		}
		return rc.store.FinishRegistration(writeCtx, challengeID, req, token, view, now)
	})
	if err != nil {
		return rc.releaseRegistration(ctx, challengeID, token, err)
	}
	return nil
}

func (rc *RegistrationCoordinator) releaseRegistration(ctx context.Context, challengeID, token string, submissionErr error) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return errors.Join(submissionErr, rc.store.ReleaseRegistration(cleanup, challengeID, token))
}

func validateRegistrationProof(bundle *protocol.ManagementDualProofBundle, stored RegistrationChallenge,
	expectedMSPID string, authorizedCerts []*x509.Certificate, didDocBytes []byte, now int64) error {
	if stored.Consumed {
		return preg.NewError(preg.ErrCodeChallengeReplay, "registration challenge already consumed")
	}
	if expectedMSPID != "" && expectedMSPID != stored.MSPID {
		return preg.NewError(preg.ErrCodeRegistrationProofInvalid, "caller MSP mismatch")
	}
	// The same admitted request can recover its original transaction after
	// expiry. A new request must still prove possession within the challenge window.
	if stored.OperationID == "" && (now < stored.IssuedAt || now >= stored.ExpiresAt) {
		return preg.NewError(preg.ErrCodeChallengeExpired, "registration challenge expired")
	}

	if bundle.DeploymentID != stored.DeploymentID ||
		bundle.Challenge.DeploymentID != stored.DeploymentID ||
		bundle.ChallengeSha256 != stored.ChallengeSHA256 ||
		bundle.Challenge.Nonce != stored.Nonce ||
		bundle.Challenge.DomainID != stored.DomainID ||
		bundle.Challenge.SubjectID != stored.SubjectID ||
		bundle.Challenge.AppKeyID != stored.AppKeyID ||
		bundle.Challenge.ManagementIdentity.MSPID != stored.MSPID ||
		bundle.Challenge.ManagementIdentity.CertificateSHA256 != stored.CertificateSHA256 {
		return preg.NewError(preg.ErrCodeChallengeMismatch, "registration bundle does not match issued challenge")
	}

	if err := bundle.Verify(); err != nil {
		return preg.WrapError(preg.ErrCodeRegistrationProofInvalid, "dual proof verification failed", err)
	}

	certDER, err := protocol.DecodeStrictBase64URL(bundle.ManagementCertificateDER)
	if err != nil {
		return preg.WrapError(preg.ErrCodeRegistrationProofInvalid, "decode management certificate", err)
	}
	leafCert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return preg.WrapError(preg.ErrCodeRegistrationProofInvalid, "parse management certificate", err)
	}
	if len(authorizedCerts) > 0 {
		if err := verifyAuthorizedMgmtCert(leafCert, authorizedCerts, time.Unix(now, 0)); err != nil {
			return err
		}
	}

	if len(didDocBytes) > 0 {
		doc, dig, err := protocol.ParseDIDDocument(didDocBytes)
		if err != nil {
			return preg.WrapError(preg.ErrCodeRegistrationProofInvalid, "parse DID document", err)
		}
		if dig != bundle.Challenge.DIDDocumentDigest {
			return preg.NewError(preg.ErrCodeDIDDocumentMismatch, "DID document digest mismatches challenge")
		}
		pub, err := doc.ResolveKey(bundle.Challenge.AppKeyID, protocol.KeyPurposeAuthentication)
		if err != nil {
			return preg.WrapError(preg.ErrCodeDIDDocumentMismatch, "DID key mismatch", err)
		}
		pubHex, err := protocol.FormatAppPublicKey(pub)
		if err != nil || pubHex != bundle.Challenge.AppPublicKey {
			return preg.NewError(preg.ErrCodeDIDDocumentMismatch, "DID public key mismatches challenge appPublicKey")
		}
	}

	return nil
}

// IssueRecoveryChallengeRequest defines parameters for issuing an identity-recovery challenge.
type IssueRecoveryChallengeRequest struct {
	ChallengeID           string
	DomainID              string
	SubjectID             string
	AccountCommitment     string
	OldManagementIdentity protocol.ManagementIdentity
	NewManagementIdentity protocol.ManagementIdentity
	ExpectedRevision      uint64
	ExpectedKeyVersion    uint64
	NewAppKeyID           string
	NewAppPublicKey       string
	DIDDocumentDigest     string
	IssuedAt              int64
	TTLSeconds            int64
}

// IssueRecoveryChallenge creates and persists a single-use recovery challenge (TTL <= 300s)
// in recovery_challenges.
func (rc *RegistrationCoordinator) IssueRecoveryChallenge(
	ctx context.Context,
	dep protocol.DeploymentBinding,
	req IssueRecoveryChallengeRequest,
) (*protocol.RecoveryChallenge, string, error) {
	if rc == nil || rc.store == nil {
		return nil, "", preg.NewError(preg.ErrCodeStateUnavailable, "recovery store not configured")
	}
	depID, err := protocol.ComputeDeploymentID(dep)
	if err != nil {
		return nil, "", err
	}
	ttl := req.TTLSeconds
	if ttl <= 0 {
		ttl = 300
	}
	if ttl > 300 {
		return nil, "", preg.NewError(preg.ErrCodeRecoveryProofInvalid, "recovery challenge TTL cannot exceed 300 seconds")
	}
	nonce, err := protocol.GenerateNonce()
	if err != nil {
		return nil, "", err
	}
	chalID := req.ChallengeID
	if chalID == "" {
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			return nil, "", err
		}
		chalID = "urn:grad:rec-challenge:" + hex.EncodeToString(raw)
	}
	chal := &protocol.RecoveryChallenge{
		AccountCommitment:     req.AccountCommitment,
		ChallengeID:           chalID,
		DeploymentID:          depID,
		DIDDocumentDigest:     req.DIDDocumentDigest,
		DomainID:              req.DomainID,
		ExpectedKeyVersion:    req.ExpectedKeyVersion,
		ExpectedRevision:      req.ExpectedRevision,
		ExpiresAt:             req.IssuedAt + ttl,
		IssuedAt:              req.IssuedAt,
		NewAppKeyID:           req.NewAppKeyID,
		NewAppKeyVersion:      req.ExpectedKeyVersion + 1,
		NewAppPublicKey:       req.NewAppPublicKey,
		NewManagementIdentity: req.NewManagementIdentity,
		Nonce:                 nonce,
		OldManagementIdentity: req.OldManagementIdentity,
		Purpose:               protocol.RecoveryChallengePurpose,
		SubjectID:             req.SubjectID,
	}
	jcsBytes, err := protocol.MarshalJCS(chal)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(jcsBytes)
	chalSHA256 := hex.EncodeToString(sum[:])

	err = rc.store.InsertRecoveryChallenge(ctx, *chal, chalSHA256, jcsBytes)
	if err != nil {
		return nil, "", err
	}
	return chal, chalSHA256, nil
}

func verifyAuthorizedMgmtCert(leaf *x509.Certificate, authorized []*x509.Certificate, now time.Time) error {
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return preg.NewError(preg.ErrCodeSignatureInvalid, "management certificate is outside its validity interval")
	}
	var leafAllowed []*x509.Certificate
	roots := x509.NewCertPool()
	hasCA := false
	for _, c := range authorized {
		if c.IsCA {
			roots.AddCert(c)
			hasCA = true
		} else {
			leafAllowed = append(leafAllowed, c)
		}
	}
	if len(leafAllowed) > 0 {
		matched := false
		for _, allowed := range leafAllowed {
			if bytes.Equal(leaf.Raw, allowed.Raw) {
				matched = true
				break
			}
		}
		if !matched {
			return preg.NewError(preg.ErrCodeSignatureInvalid, "management certificate does not match authorized account certificate in MSP")
		}
	}
	if hasCA {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
			return preg.WrapError(preg.ErrCodeSignatureInvalid, "management certificate not issued by MSP CA", err)
		}
	}
	return nil
}

type recoveryAuthorizer interface {
	AuthorizeRecovery(context.Context, preg.Management, *protocol.RecoveryDualProofBundle) error
}

func recoveryMutation(c protocol.RecoveryChallenge) preg.RecoverIdentityInput {
	return preg.RecoverIdentityInput{
		Bound:              preg.Bound{DeploymentID: c.DeploymentID},
		ID:                 c.SubjectID,
		ExpectedRevision:   c.ExpectedRevision,
		ExpectedKeyVersion: c.ExpectedKeyVersion,
		AccountCommitment:  c.AccountCommitment,
		OldManagement:      c.OldManagementIdentity,
		NewManagement:      c.NewManagementIdentity,
		DocumentDigest:     c.DIDDocumentDigest,
		KeyID:              c.NewAppKeyID,
		PublicKey:          c.NewAppPublicKey,
	}
}

func (s *Service) parseRecoveryRequest(raw json.RawMessage) (*protocol.RecoveryDualProofBundle, json.RawMessage, error) {
	var bundle protocol.RecoveryDualProofBundle
	if err := protocol.DecodeStrictJSON(raw, &bundle); err != nil {
		return nil, nil, preg.WrapError(preg.ErrCodeRecoveryProofInvalid, "complete recovery proof bundle required", err)
	}
	if err := bundle.Verify(); err != nil {
		return nil, nil, preg.WrapError(preg.ErrCodeRecoveryProofInvalid, "invalid recovery dual proof", err)
	}
	if bundle.DeploymentID != s.deploymentID {
		return nil, nil, preg.NewError(preg.ErrCodeRecoveryProofInvalid, "recovery deployment mismatch")
	}
	input, err := protocol.MarshalJCS(recoveryMutation(bundle.Challenge))
	if err != nil {
		return nil, nil, preg.WrapError(preg.ErrCodeRecoveryProofInvalid, "encode recovery mutation", err)
	}
	return &bundle, input, nil
}

// consumeRecoveryChallenge verifies and consumes the approval in the same short
// transaction that writes the immutable operation request.
func (s *Service) consumeRecoveryChallenge(ctx context.Context, opID string, bundle *protocol.RecoveryDualProofBundle) error {
	row, err := s.store.LockRecoveryChallenge(ctx, s.deploymentID, bundle.Challenge.ChallengeID)
	if err != nil {
		return err
	}
	if row.Consumed {
		return preg.NewError(preg.ErrCodeChallengeReplay, "recovery challenge already consumed")
	}
	issued, err := protocol.CanonicalizeJSON(row.JSON)
	if err != nil {
		return err
	}
	provided, err := protocol.MarshalJCS(bundle.Challenge)
	if err != nil {
		return err
	}
	if row.Digest != bundle.ChallengeSha256 || !bytes.Equal(issued, provided) {
		return preg.NewError(preg.ErrCodeChallengeMismatch, "recovery challenge differs from server approval")
	}
	if row.Now < row.IssuedAt || row.Now >= row.Expires {
		return preg.NewError(preg.ErrCodeChallengeExpired, "recovery challenge expired")
	}
	return s.store.ConsumeRecoveryChallenge(ctx, s.deploymentID, bundle.Challenge.ChallengeID, opID, row.Now)
}

// verifyRecoveryAdmission re-checks the durable recovery approval on every dispatch and crash recovery.
// Unapproved or modified durable requests fail closed.
func (s *Service) verifyRecoveryAdmission(ctx context.Context, key, opID string, caller preg.Management, input json.RawMessage) error {
	scope := OperationScope{DeploymentID: s.deploymentID, Caller: caller, Key: key}
	approval, err := s.store.RecoveryApproval(ctx, scope, opID)
	if err != nil {
		return err
	}
	var challenge protocol.RecoveryChallenge
	if err := json.Unmarshal(approval, &challenge); err != nil {
		return err
	}
	want, err := protocol.MarshalJCS(recoveryMutation(challenge))
	if err != nil {
		return err
	}
	actual, err := protocol.CanonicalizeJSON(input)
	if err != nil || !bytes.Equal(want, actual) {
		return preg.NewError(preg.ErrCodeRecoveryProofInvalid, "pending recovery differs from approved challenge")
	}
	return nil
}

// ValidateRecoveryAuthority ties the approved replacement identity to the
// active registrar, account and domain qualification before reading its MSP CA.
func ValidateRecoveryAuthority(ctx context.Context, caller preg.Management, bundle *protocol.RecoveryDualProofBundle,
	domain preg.Domain, subject preg.Identity, cert preg.Certification, authorities CertAuthorityReader, now time.Time) error {
	c := bundle.Challenge
	if caller != domain.Registrar || c.NewManagementIdentity.MSPID != domain.Admin.MSPID {
		return preg.NewError(preg.ErrCodeIdentityManagementForbidden, "current domain registrar required")
	}
	if c.DomainID != domain.ID || c.SubjectID != subject.ID || c.DeploymentID != subject.DeploymentID ||
		subject.DeploymentID != domain.DeploymentID || subject.Domain != domain.ID || !preg.IsOrdinaryEntityKind(subject.Kind) ||
		(subject.Status != preg.Active && subject.Status != preg.Suspended) || subject.Management != c.OldManagementIdentity ||
		subject.AccountCommitment != c.AccountCommitment || subject.KeyVersion != c.ExpectedKeyVersion || subject.Revision != c.ExpectedRevision ||
		!subject.ValidNextAppKey(c.NewAppKeyID, c.NewAppPublicKey) {
		return preg.NewError(preg.ErrCodeRecoveryProofInvalid, "recovery approval does not match current ordinary identity")
	}
	if domain.Status != preg.Active || cert.Status != preg.Active || cert.ID != domain.Certification ||
		cert.Domain != domain.ID || cert.DeploymentID != domain.DeploymentID || !cert.Interval.Current(now, preg.PeerTimeWindow+preg.ClockError) {
		return preg.NewError(preg.ErrCodeRecoveryProofInvalid, "domain qualification inactive")
	}
	trusted, err := authorities.ManagementAuthorities(ctx, domain.ID)
	if err != nil {
		return err
	}
	if len(trusted) == 0 {
		return preg.NewError(preg.ErrCodeStateUnavailable, "recovery MSP CA unavailable")
	}
	der, err := protocol.DecodeStrictBase64URL(bundle.NewManagementCertificateDER)
	if err != nil {
		return preg.WrapError(preg.ErrCodeRecoveryProofInvalid, "decode new management certificate", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return preg.WrapError(preg.ErrCodeRecoveryProofInvalid, "parse new management certificate", err)
	}
	return verifyAuthorizedMgmtCert(leaf, trusted, now)
}
