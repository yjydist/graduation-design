package fabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hyperledger/fabric-gateway/pkg/client"
	gw "github.com/hyperledger/fabric-protos-go-apiv2/gateway"
	msp "github.com/hyperledger/fabric-protos-go-apiv2/msp"
	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"grad/framework/ledger"
	"grad/framework/storage/postgres"
	"grad/protocol/registry"
)

// Outcome records the block coordinate, transaction index, and peer validation code
// of an original committed Fabric transaction.
type Outcome = ledger.CommitEvidence

// Operation records the durable original-txID journal state stored in fabric_operation.
type Operation struct {
	DeploymentID string              `json:"deploymentId"`
	Key          string              `json:"operationKey"`
	InputDigest  string              `json:"inputSha256"`
	Role         string              `json:"role"`
	Caller       registry.Management `json:"caller"`
	Channel      string              `json:"channelId"`
	Chaincode    string              `json:"chaincode"`
	Method       string              `json:"method"`
	TxID         string              `json:"txId"`
	Proposal     []byte              `json:"signedProposal"`
	Signed       []byte              `json:"signedTransaction,omitempty"`
	Status       string              `json:"status"`
	Stage        string              `json:"stage"`
	FailureCode  *string             `json:"failureCode"`
	Observation  string              `json:"observation,omitempty"`
	Commit       *Outcome            `json:"commit,omitempty"`
	AcceptedAt   time.Time           `json:"acceptedAt"`
	SignedAt     *time.Time          `json:"signedAt,omitempty"`
	BroadcastAt  *time.Time          `json:"firstBroadcastAt,omitempty"`
	ObservedAt   *time.Time          `json:"firstObservedAt,omitempty"`
}

// Receipt projects a durable operation onto the fields needed by callers that
// check its original ledger outcome. A missing operation has no receipt.
func (op *Operation) Receipt() *ledger.OperationReceipt {
	if op == nil {
		return nil
	}
	return &ledger.OperationReceipt{
		Key: op.Key, TxID: op.TxID, Stage: op.Stage, Status: op.Status,
		FailureCode: op.FailureCode, Commit: op.Commit,
	}
}

// Journal persists and recovers idempotent Fabric operations strictly in the fabric_operation table,
// preserving the original signed proposal and transaction bytes across retries and DUPLICATE_TXID replays.
// Underlying Fabric SDK types and raw PostgreSQL pool connections are kept unexported.
type Journal struct {
	Instance     *Instance
	DeploymentID string
	DB           *pgxpool.Pool
}

// NewJournal constructs a Journal bound to inst, db, and deploymentID.
func NewJournal(inst *Instance, db *pgxpool.Pool, deploymentID string) Journal {
	return Journal{Instance: inst, DB: db, DeploymentID: deploymentID}
}

var _ ledger.RegistryWriter = Journal{}

// CurrentRevision reads a record revision from the deployment's pinned peer.
// Missing records are normal during operation admission.
func (j Journal) CurrentRevision(ctx context.Context, kind, id string) (uint64, bool, error) {
	peer, err := j.Instance.ReadPeer()
	if err != nil {
		return 0, false, err
	}
	defer peer.Close()
	version, err := ReadLedgerRecord[registry.Version](ctx, peer, kind, id)
	if IsMissingRecord(err) {
		return 0, false, nil
	}
	return version.Revision, err == nil, err
}

// SubmitAsync runs the original operation until it reaches a durable outcome
// or the worker context is cancelled. It uses the admitted operation ID as the
// journal key and hands each recorded stage to the caller's persistence hook.
func (j Journal) SubmitAsync(ctx context.Context, _ string, operationID string, caller registry.Management, method string, input json.RawMessage, update ledger.OperationUpdate) {
	role, ok := j.Instance.RoleForManagement(caller)
	if !ok {
		code := registry.ErrCodeIdentityManagementForbidden
		if err := update("ENDORSE", "FAILED", "", nil, &code, false); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "record missing management signer", "operationId", operationID)
		}
		return
	}
	op, err := j.Prepare(ctx, operationID, role, method, input)
	for err == nil && op != nil {
		if err := update(op.Stage, op.Status, op.TxID, op.Commit, op.FailureCode, false); err != nil || op.Status != "PENDING" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		op, err = j.Recover(ctx, operationID)
	}
	if err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "submit management operation", "operationId", operationID)
	}
}

// RejectedBeforeSigning reports whether op failed during endorsement before any signed transaction
// was created, broadcast, or committed.
func (op *Operation) RejectedBeforeSigning() bool {
	return op != nil && op.Status == "FAILED" && op.Stage == "ENDORSE" &&
		op.FailureCode != nil && *op.FailureCode != "" && op.Observation != "" &&
		registry.IsDigest(op.TxID) && len(op.Proposal) > 0 &&
		len(op.Signed) == 0 && op.SignedAt == nil && op.BroadcastAt == nil && op.Commit == nil
}

func (op *Operation) confirmAt(commit *Outcome, observedAt time.Time) {
	op.Commit, op.Stage = commit, "COMMIT"
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	}
	op.ObservedAt = &observedAt
	switch commit.Code {
	case "VALID":
		op.Status = "CONFIRMED"
	case "MVCC_READ_CONFLICT":
		code := registry.ErrCodeStateChanged
		op.Status, op.FailureCode = "FAILED", &code
	default:
		code := registry.ErrCodeCommitInvalid
		op.Status, op.FailureCode = "FAILED", &code
	}
}

func validateOperationKey(key string) error {
	if key == "" || len(key) > 180 || strings.ContainsRune(key, 0) {
		return fmt.Errorf("invalid operation key")
	}
	return nil
}

const journalLeaseDuration = 2 * time.Minute

// WithWorkflowLease serializes provisioning or seeding for the same key across
// processes. The lease is renewed while run honors its context and owns no pool
// connection between lease updates. Loss of the claim cancels the workflow.
func (j Journal) WithWorkflowLease(ctx context.Context, key string, run func(context.Context) error) error {
	return j.withLease(ctx, key, func(ctx context.Context, lease *postgres.FabricOperationLease) (err error) {
		workflow, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		renewal, stop := context.WithCancel(workflow)
		done := make(chan struct{})
		go func() {
			defer close(done)
			ticker := time.NewTicker(journalLeaseDuration / 4)
			defer ticker.Stop()
			for {
				select {
				case <-renewal.Done():
					return
				case <-ticker.C:
					attempt, finish := context.WithTimeout(renewal, 10*time.Second)
					err := lease.Renew(attempt, journalLeaseDuration)
					finish()
					if err != nil && renewal.Err() == nil {
						cancel(fmt.Errorf("renew Fabric workflow %q: %w", key, err))
						return
					}
				}
			}
		}()
		defer func() {
			stop()
			<-done
			err = errors.Join(err, context.Cause(workflow))
		}()
		return run(workflow)
	})
}

// withOperationLease keeps the original proposal and transaction single-writer
// across processes, releasing the connection before any peer or filesystem I/O.
func (j Journal) withOperationLease(ctx context.Context, key string, run func(context.Context, *postgres.FabricOperationLease) error) error {
	return j.withLease(ctx, key, func(ctx context.Context, lease *postgres.FabricOperationLease) error {
		attempt, cancel := context.WithTimeout(ctx, journalLeaseDuration-15*time.Second)
		defer cancel()
		return run(attempt, lease)
	})
}

func (j Journal) withLease(ctx context.Context, key string, run func(context.Context, *postgres.FabricOperationLease) error) (err error) {
	if err := validateOperationKey(key); err != nil {
		return err
	}
	if j.DB == nil {
		return fmt.Errorf("Fabric operation journal requires a database")
	}
	retry := time.NewTicker(100 * time.Millisecond)
	defer retry.Stop()
	for {
		lease, claimErr := postgres.ClaimFabricOperation(ctx, j.DB, j.DeploymentID, key, journalLeaseDuration)
		if claimErr != nil {
			return claimErr
		}
		if lease != nil {
			defer func() {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				defer cancel()
				err = errors.Join(err, lease.Release(cleanup))
			}()
			return run(ctx, lease)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retry.C:
		}
	}
}

// Load retrieves a journaled Operation from fabric_operation, returning (nil, nil) if absent.
func (j Journal) Load(ctx context.Context, key string) (*Operation, error) {
	var raw []byte
	err := j.DB.QueryRow(ctx, "SELECT data FROM fabric_operation WHERE deployment=$1 AND operation_key=$2",
		j.DeploymentID, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var op Operation
	if err := json.Unmarshal(raw, &op); err != nil {
		return nil, err
	}
	if op.DeploymentID != j.DeploymentID || op.Key != key || op.Channel != j.Instance.ChannelID() || op.Chaincode != registry.Registry {
		return nil, fmt.Errorf("operation journal deployment mismatch")
	}
	return &op, nil
}

func (j Journal) save(ctx context.Context, lease *postgres.FabricOperationLease, op *Operation) error {
	raw, err := json.Marshal(op)
	if err != nil {
		return err
	}
	return lease.Save(ctx, raw)
}

// MatchInput verifies that role, method, and input match stored's persisted input digest.
func (j Journal) MatchInput(stored *Operation, role, method string, input []byte) (registry.Management, string, error) {
	caller, _, err := j.Instance.Role(role)
	if err != nil {
		return registry.Management{}, "", err
	}
	hash := journalInputDigest(j.DeploymentID, caller, j.Instance.ChannelID(), registry.Registry, method, input)
	if stored != nil && stored.InputDigest != hash {
		return registry.Management{}, "", fmt.Errorf("OPERATION_KEY_CONFLICT: %s", stored.Key)
	}
	return caller, hash, nil
}

// VerifyInput checks a loaded operation against its admitted caller, method,
// and bytes without requiring the original management signing key to exist.
func (op *Operation) VerifyInput(caller registry.Management, method string, input []byte) error {
	if caller != op.Caller || method != op.Method ||
		op.InputDigest != journalInputDigest(op.DeploymentID, caller, op.Channel, op.Chaincode, method, input) {
		return registry.NewError(registry.ErrCodeIdempotencyConflict, "original journal input differs")
	}
	return nil
}

func journalInputDigest(deployment string, caller registry.Management, channel, chaincode, method string, input []byte) string {
	// A slice of strings always has a JSON representation.
	material, _ := json.Marshal([]string{deployment, caller.String(), channel, chaincode, method, string(input)})
	return registry.Digest(material)
}

// Prepare durably persists an original signed proposal (if new) and collects endorsements without broadcasting.
func (j Journal) Prepare(ctx context.Context, key, role, method string, input []byte, orgs ...string) (*Operation, error) {
	var out *Operation
	err := j.withOperationLease(ctx, key, func(attempt context.Context, lease *postgres.FabricOperationLease) error {
		op, err := j.Load(attempt, key)
		if err != nil {
			return err
		}
		caller, hash, err := j.MatchInput(op, role, method, input)
		if err != nil {
			return err
		}
		if op != nil && (op.Status != "PENDING" || len(op.Signed) > 0 || op.BroadcastAt != nil) {
			out = op
			return nil
		}
		p, err := j.Instance.Peer(j.Instance.clientOrg, role)
		if err != nil {
			out = op
			return err
		}
		defer p.Close()
		var proposal *client.Proposal
		if op == nil {
			p0, raw, err := p.proposal(method, input, orgs)
			if err != nil {
				return err
			}
			proposal = p0
			op = &Operation{
				DeploymentID: j.DeploymentID,
				Key:          key,
				InputDigest:  hash,
				Role:         role,
				Caller:       caller,
				Channel:      j.Instance.ChannelID(),
				Chaincode:    registry.Registry,
				Method:       method,
				TxID:         proposal.TransactionID(),
				Proposal:     raw,
				Status:       "PENDING",
				Stage:        "ENDORSE",
				AcceptedAt:   time.Now().UTC(),
			}
			if err := j.save(attempt, lease, op); err != nil {
				return err
			}
		} else {
			proposal, err = p.gateway.NewProposal(op.Proposal)
			if err != nil {
				out = op
				return err
			}
		}
		out, err = j.endorse(attempt, lease, p, proposal, op)
		return err
	})
	return out, err
}

func (j Journal) endorse(ctx context.Context, lease *postgres.FabricOperationLease, p *PeerClient, proposal *client.Proposal, op *Operation) (*Operation, error) {
	endorseCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	tx, err := proposal.EndorseWithContext(endorseCtx)
	cancel()
	if err != nil {
		op.Observation = err.Error()
		if code := ParseEndorsementFailure(err); code != "" {
			op.Status, op.FailureCode = "FAILED", &code
		}
		return op, j.save(ctx, lease, op)
	}
	if tx.TransactionID() != op.TxID {
		return op, fmt.Errorf("endorsed transaction ID mismatch")
	}
	_, op.Signed, err = p.signTransaction(tx)
	if err != nil {
		return op, err
	}
	now := time.Now().UTC()
	op.SignedAt, op.Stage, op.Observation = &now, "SUBMIT", ""
	return op, j.save(ctx, lease, op)
}

type endorseErrorDetails interface {
	Details() []*gw.ErrorDetail
}

var _ endorseErrorDetails = (*client.EndorseError)(nil)

// ParseEndorsementFailure extracts a canonical registry.ErrCode* from a deterministic Fabric endorsement error,
// or returns "" for transient transport/availability errors that must remain PENDING.
func ParseEndorsementFailure(err error) string {
	switch status.Code(err) {
	case codes.Aborted, codes.PermissionDenied, codes.InvalidArgument:
	default:
		return ""
	}
	var e endorseErrorDetails
	reason := ""
	if errors.As(err, &e) {
		for _, d := range e.Details() {
			if code := extractChaincodeErrorCode(d.Message); code != "" {
				if reason != "" && reason != code {
					return registry.ErrCodeEndorsementRejected
				}
				reason = code
			}
		}
	}
	if reason != "" {
		return reason
	}
	// ABORTED also covers endorsement layouts with insufficient reachable peers.
	if status.Code(err) == codes.Aborted && !strings.Contains(err.Error(), "chaincode response") &&
		!strings.Contains(err.Error(), "proposal time") && !strings.Contains(err.Error(), "incorrect timestamp") && !strings.Contains(err.Error(), "access denied") {
		return ""
	}
	return registry.ErrCodeEndorsementRejected
}

func extractChaincodeErrorCode(msg string) string {
	if !strings.Contains(msg, "chaincode response") {
		return ""
	}
	_, after, ok := strings.Cut(msg, "chaincode response")
	if !ok {
		return ""
	}
	_, payload, ok := strings.Cut(after, ",")
	if !ok {
		return ""
	}
	payload = strings.TrimSpace(payload)
	if registry.IsProposalCode(payload) {
		return payload
	}
	if prefix, _, ok := strings.Cut(payload, ":"); ok {
		prefix = strings.TrimSpace(prefix)
		if registry.IsProposalCode(prefix) {
			return prefix
		}
	}
	return ""
}

// Write prepares, endorses, broadcasts, and observes the original commit outcome for (key, role, method, input).
func (j Journal) Write(ctx context.Context, key, role, method string, input []byte) (*Operation, error) {
	op, err := j.Prepare(ctx, key, role, method, input)
	if err != nil || op.Status != "PENDING" || len(op.Signed) == 0 {
		return op, err
	}
	return j.Recover(ctx, key)
}

// SubmitOrResume verifies any existing journal record for key against (role, method, input),
// returns already-settled operations immediately, validates the configured ReadPeer against dep,
// and submits or resumes the durable original-txID operation.
func (j Journal) SubmitOrResume(ctx context.Context, dep *Deployment, key, role, method string, input []byte) (*Operation, error) {
	stored, err := j.Load(ctx, key)
	if err != nil {
		return nil, err
	}
	if stored != nil {
		if _, _, err := j.MatchInput(stored, role, method, input); err != nil {
			return nil, err
		}
		if stored.Status != "PENDING" {
			return stored, nil
		}
	}
	p, err := j.Instance.ReadPeer()
	if err != nil {
		return nil, err
	}
	defer p.Close()
	if err := dep.ValidatePeer(ctx, p); err != nil {
		if stored != nil {
			return stored, nil
		}
		return nil, err
	}
	return j.Write(ctx, key, role, method, input)
}

// QueryOrRecover loads an existing durable operation by key, returns settled operations immediately,
// and attempts original-txID recovery for PENDING operations when the configured ReadPeer validates against dep.
func (j Journal) QueryOrRecover(ctx context.Context, dep *Deployment, key string) (*Operation, error) {
	stored, err := j.Load(ctx, key)
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, fmt.Errorf("unknown operation %q", key)
	}
	if stored.Status != "PENDING" {
		return stored, nil
	}
	p, err := j.Instance.ReadPeer()
	if err != nil {
		return nil, err
	}
	defer p.Close()
	if err := dep.ValidatePeer(ctx, p); err != nil {
		return stored, nil
	}
	return j.Recover(ctx, key)
}

// Recover resumes a PENDING journaled operation strictly using its original proposal/signed transaction bytes.
func (j Journal) Recover(ctx context.Context, key string) (*Operation, error) {
	return j.recoverWithSubmit(ctx, key, nil)
}

func (j Journal) recoverWithSubmit(ctx context.Context, key string, submitOverride func(context.Context, *client.Transaction) error) (*Operation, error) {
	var out *Operation
	err := j.withOperationLease(ctx, key, func(attempt context.Context, lease *postgres.FabricOperationLease) error {
		op, err := j.Load(attempt, key)
		if err != nil {
			out = op
			return err
		}
		if op == nil {
			return fmt.Errorf("unknown operation %q", key)
		}
		if op.Status != "PENDING" {
			out = op
			return nil
		}
		p, err := j.Instance.Peer(j.Instance.clientOrg, op.Role)
		if err != nil {
			out = op
			return err
		}
		defer p.Close()
		if p.role != op.Caller {
			out = op
			return fmt.Errorf("operation signer binding changed")
		}
		if len(op.Signed) == 0 {
			proposal, err := p.gateway.NewProposal(op.Proposal)
			if err != nil {
				out = op
				return err
			}
			op, err = j.endorse(attempt, lease, p, proposal, op)
			if err != nil || op.Status != "PENDING" || len(op.Signed) == 0 {
				out = op
				return err
			}
		}
		prepared, err := decodeProto(op.Signed, &gw.PreparedTransaction{})
		if err != nil {
			out = op
			return err
		}
		if err := validateOriginal(prepared, op); err != nil {
			out = op
			return err
		}
		if op.BroadcastAt != nil {
			commit, observedAt, err := p.originalObserved(attempt, op, prepared)
			if err == nil {
				op.confirmAt(commit, observedAt)
				out = op
				return j.save(attempt, lease, op)
			}
		} else {
			now := time.Now().UTC()
			op.BroadcastAt = &now
			op.Stage = "COMMIT"
			if err := j.save(attempt, lease, op); err != nil {
				out = op
				return err
			}
		}
		tx, err := p.gateway.NewTransaction(op.Signed)
		if err != nil {
			out = op
			return err
		}
		submitCtx, cancel := context.WithTimeout(attempt, 4*time.Second)
		if submitOverride != nil {
			err = submitOverride(submitCtx, tx)
		} else {
			_, err = tx.SubmitWithContext(submitCtx)
		}
		cancel()
		if err != nil {
			op.Observation = err.Error()
			out = op
			// A rejected or lost submission response is not a commit result.
			return j.save(attempt, lease, op)
		}
		op.Observation = "broadcast acknowledged"
		commit, observedAt, err := p.originalObserved(attempt, op, prepared)
		if err != nil {
			op.Observation += "; " + err.Error()
		} else {
			op.confirmAt(commit, observedAt)
		}
		out = op
		return j.save(attempt, lease, op)
	})
	return out, err
}

// VerifyOriginalCommit validates op's signed transaction bytes and resolves its original
// committed Outcome from peer without exposing Fabric protobuf types.
func (j Journal) VerifyOriginalCommit(ctx context.Context, peer *PeerClient, op *Operation) (*Outcome, error) {
	if op == nil {
		return nil, fmt.Errorf("operation is nil")
	}
	prepared, err := decodeProto(op.Signed, &gw.PreparedTransaction{})
	if err != nil {
		return nil, err
	}
	if err := validateOriginal(prepared, op); err != nil {
		return nil, err
	}
	commit, _, err := peer.originalObserved(ctx, op, prepared)
	return commit, err
}

func validateOriginal(prepared *gw.PreparedTransaction, op *Operation) error {
	pl, ch, err := envelopeHeader(prepared.Envelope)
	if err != nil || ch.ChannelId != op.Channel || ch.TxId != op.TxID || prepared.TransactionId != op.TxID ||
		len(prepared.GetEnvelope().GetSignature()) == 0 {
		return fmt.Errorf("signed transaction header mismatch")
	}
	creator, cc, err := transactionIdentity(pl, ch)
	if err != nil || cc != op.Chaincode || creator != op.Caller {
		return fmt.Errorf("signed transaction creator or chaincode mismatch")
	}
	return nil
}

// ExpectOperation asserts that op reached the expected terminal or pending state.
func ExpectOperation(op *Operation, expected string) error {
	if op == nil {
		return fmt.Errorf("expected operation %s", expected)
	}
	switch expected {
	case "VALID":
		if op.Status == "CONFIRMED" && op.Commit != nil && op.Commit.Code == "VALID" {
			return nil
		}
	case "PENDING":
		if op.Status == "PENDING" && op.Commit == nil {
			return nil
		}
	default:
		if op.Status == "FAILED" && ((op.Commit != nil && op.Commit.Code == expected) ||
			(op.Commit == nil && op.FailureCode != nil && *op.FailureCode == expected)) {
			return nil
		}
	}
	failure := ""
	if op.FailureCode != nil {
		failure = *op.FailureCode
	}
	return fmt.Errorf("%s: expected %s, got %s at %s (failure=%s, commit=%+v, %s)",
		op.Key, expected, op.Status, op.Stage, failure, op.Commit, op.Observation)
}

func (p *PeerClient) proposal(method string, input []byte, orgs []string) (*client.Proposal, []byte, error) {
	options := []client.ProposalOption{client.WithBytesArguments(input)}
	if len(orgs) > 0 {
		options = append(options, client.WithEndorsingOrganizations(orgs...))
	}
	proposal, err := p.contract(registry.Registry).NewProposal(method, options...)
	if err != nil {
		return nil, nil, err
	}
	b, err := proposal.Bytes()
	if err != nil {
		return nil, nil, err
	}
	sig, err := p.signer(proposal.Digest())
	if err != nil {
		return nil, nil, err
	}
	proposal, err = p.gateway.NewSignedProposal(b, sig)
	if err != nil {
		return nil, nil, err
	}
	raw, err := proposal.Bytes()
	return proposal, raw, err
}

func (p *PeerClient) signTransaction(tx *client.Transaction) (*client.Transaction, []byte, error) {
	b, err := tx.Bytes()
	if err != nil {
		return nil, nil, err
	}
	sig, err := p.signer(tx.Digest())
	if err != nil {
		return nil, nil, err
	}
	tx, err = p.gateway.NewSignedTransaction(b, sig)
	if err != nil {
		return nil, nil, err
	}
	signed, err := tx.Bytes()
	return tx, signed, err
}

func (p *PeerClient) commitStatus(ctx context.Context, txID string) (*gw.CommitStatusResponse, error) {
	id := p.gateway.Identity()
	creator, err := proto.Marshal(&msp.SerializedIdentity{Mspid: id.MspID(), IdBytes: id.Credentials()})
	if err != nil {
		return nil, err
	}
	raw, err := proto.Marshal(&gw.CommitStatusRequest{ChannelId: p.channel, TransactionId: txID, Identity: creator})
	if err != nil {
		return nil, err
	}
	sig, err := p.signer(digestBytes(raw))
	if err != nil {
		return nil, err
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return gw.NewGatewayClient(p.conn).CommitStatus(c, &gw.SignedCommitStatusRequest{Request: raw, Signature: sig})
}

func (p *PeerClient) originalObserved(ctx context.Context, op *Operation, prepared *gw.PreparedTransaction) (*Outcome, time.Time, error) {
	seen, seenErr := p.commitStatus(ctx, op.TxID)
	observedAt := time.Now().UTC()
	b, err := p.QueryBlock(ctx, "GetBlockByTxID", op.TxID)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("original transaction is not available: %w", err)
	}
	match := func(b *Block) *Outcome {
		for _, t := range b.Transactions {
			if t.ID == op.TxID && t.code != pb.TxValidationCode_DUPLICATE_TXID && proto.Equal(t.envelope, prepared.Envelope) {
				return &Outcome{ObservedPeer: p.name, Point: b.Point, Index: t.Index, Code: t.code.String()}
			}
		}
		return nil
	}
	if found := match(b); found != nil && (seenErr != nil || seen.Result == pb.TxValidationCode_DUPLICATE_TXID ||
		(seen.BlockNumber == found.Number && seen.Result.String() == found.Code)) {
		return found, observedAt, nil
	}
	// Some indexes can report a replay. Search earlier blocks for the original signed envelope.
	for n := uint64(0); n < b.Number; n++ {
		old, err := p.GetBlock(ctx, n)
		if err != nil {
			return nil, time.Time{}, err
		}
		if found := match(old); found != nil && (seenErr != nil || seen.Result == pb.TxValidationCode_DUPLICATE_TXID ||
			(seen.BlockNumber == found.Number && seen.Result.String() == found.Code)) {
			return found, observedAt, nil
		}
	}
	return nil, time.Time{}, fmt.Errorf("could not bind original signed transaction to the Peer validation result")
}
