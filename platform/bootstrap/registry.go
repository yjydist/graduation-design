package bootstrap

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/ledger/fabric"
	"grad/platform/internal/workbenchmodel"
	"grad/protocol"
	preg "grad/protocol/registry"
)

type fabricManagement struct {
	journal         fabric.Journal
	roles           map[preg.Management]string
	certAuthorities domreg.CertAuthorityReader
}

func newFabricManagement(db *pgxpool.Pool, inst *fabric.Instance, dep *fabric.Deployment, roles []string) (*domreg.Service, error) {
	if db == nil || inst == nil || dep == nil {
		return nil, fmt.Errorf("registry: db, instance, and deployment are required")
	}
	backend := &fabricManagement{
		journal:         fabric.NewJournal(inst, db, dep.DeploymentID),
		roles:           make(map[preg.Management]string, len(roles)),
		certAuthorities: fabricCertAuthorities{instance: inst},
	}
	for _, role := range roles {
		caller, _, err := inst.Role(role)
		if err != nil {
			return nil, err
		}
		backend.roles[caller] = role
	}
	return domreg.NewService(dao.NewRegistryStore(db), dep.DeploymentID, dep.Bootstrap.Root.Management, backend), nil
}

// fabricCertAuthorities provides the trust anchors shipped in the pinned deployment.
type fabricCertAuthorities struct {
	instance *fabric.Instance
}

func (a fabricCertAuthorities) ManagementAuthorities(ctx context.Context, domainID string) ([]*x509.Certificate, error) {
	switch domainID {
	case "A", "B", "C":
	default:
		return nil, preg.NewError(preg.ErrCodeRecoveryProofInvalid, "unknown recovery domain")
	}
	paths, err := filepath.Glob(filepath.Join(a.instance.OrgDir(strings.ToLower(domainID)), "msp", "cacerts", "*.pem"))
	if err != nil {
		return nil, err
	}
	authorities := make([]*x509.Certificate, 0, len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		block, _ := pem.Decode(raw)
		if block == nil {
			return nil, fmt.Errorf("invalid MSP CA certificate %s", path)
		}
		ca, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		authorities = append(authorities, ca)
	}
	return authorities, nil
}

func (b *fabricManagement) ManagementForFingerprint(fp string) (preg.Management, bool) {
	for caller := range b.roles {
		if caller.CertificateSHA256 == fp {
			return caller, true
		}
	}
	return preg.Management{}, false
}

func (b *fabricManagement) CurrentRevision(ctx context.Context, kind, id string) (uint64, bool, error) {
	peer, err := b.journal.Instance.ReadPeer()
	if err != nil {
		return 0, false, err
	}
	defer peer.Close()
	version, err := fabric.ReadLedgerRecord[preg.Version](ctx, peer, kind, id)
	if fabric.IsMissingRecord(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return version.Revision, true, nil
}

func readRecoveryRecord[T any](ctx context.Context, peer *fabric.PeerClient, kind, id string) (T, error) {
	record, err := fabric.ReadLedgerRecord[T](ctx, peer, kind, id)
	if fabric.IsMissingRecord(err) {
		return record, preg.WrapError(preg.ErrCodeRecoveryProofInvalid, "missing recovery "+kind, err)
	}
	return record, err
}

func (b *fabricManagement) AuthorizeRecovery(ctx context.Context, caller preg.Management, bundle *protocol.RecoveryDualProofBundle) error {
	challenge := bundle.Challenge
	peer, err := b.journal.Instance.ReadPeer()
	if err != nil {
		return err
	}
	defer peer.Close()
	domain, err := readRecoveryRecord[preg.Domain](ctx, peer, "domain", challenge.DomainID)
	if err != nil {
		return err
	}
	identity, err := readRecoveryRecord[preg.Identity](ctx, peer, "identity", challenge.SubjectID)
	if err != nil {
		return err
	}
	certification, err := readRecoveryRecord[preg.Certification](ctx, peer, "certification", domain.Certification)
	if err != nil {
		return err
	}
	return domreg.ValidateRecoveryAuthority(ctx, caller, bundle, domain, identity, certification, b.certAuthorities, time.Now())
}

func (b *fabricManagement) SubmitAsync(ctx context.Context, _, opID string, caller preg.Management, method string, input json.RawMessage, update domreg.OutcomeHandler) {
	role, ok := b.roles[caller]
	if !ok {
		code := preg.ErrCodeIdentityManagementForbidden
		if err := update("ENDORSE", "FAILED", "", nil, &code, false); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "record missing management signer", "operationId", opID, "error", err)
		}
		return
	}
	op, err := b.journal.Prepare(ctx, opID, role, method, input)
	for err == nil && op != nil {
		if err := update(op.Stage, op.Status, op.TxID, op.Commit, op.FailureCode, false); err != nil || op.Status != "PENDING" {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
		op, err = b.journal.Recover(ctx, opID)
	}
	if err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "submit management operation", "operationId", opID, "error", err)
	}
}

// readWorkbenchRecord adapts the pinned peer to typed domain readers.
func readWorkbenchRecord[T any](inst *fabric.Instance, kind string) func(context.Context, string) (T, error) {
	return func(ctx context.Context, id string) (T, error) {
		var zero T
		peer, err := inst.ReadPeer()
		if err != nil {
			return zero, err
		}
		defer peer.Close()
		record, err := fabric.ReadLedgerRecord[T](ctx, peer, kind, id)
		if fabric.IsMissingRecord(err) {
			return zero, workbenchmodel.ErrNotFound
		}
		return record, err
	}
}

type supplierTaskReader struct {
	instance   *fabric.Instance
	db         *pgxpool.Pool
	deployment *fabric.Deployment
}

func (r supplierTaskReader) ReadTask(ctx context.Context, id string) (preg.Task, error) {
	return readWorkbenchRecord[preg.Task](r.instance, preg.KeyKindTask)(ctx, id)
}

func (r supplierTaskReader) ReadTaskRoot(ctx context.Context, taskID, rootID string) (domgw.ConfirmedRoot, error) {
	var pair domgw.ConfirmedRoot
	taskKey, rootKey := preg.Key(preg.KeyKindTask, taskID), preg.Key(preg.KeyKindGrant, rootID)
	view, err := fabric.ReadAppliedRegistry(ctx, r.db, r.deployment, []string{taskKey, rootKey})
	if err != nil {
		return pair, err
	}
	rawTask, rawRoot := view.Records[taskKey], view.Records[rootKey]
	if len(rawTask) == 0 || len(rawRoot) == 0 {
		return pair, workbenchmodel.ErrNotFound
	}
	if err := protocol.DecodeStrictJSON(rawTask, &pair.Task); err != nil {
		return pair, err
	}
	return pair, protocol.DecodeStrictJSON(rawRoot, &pair.Grant)
}
