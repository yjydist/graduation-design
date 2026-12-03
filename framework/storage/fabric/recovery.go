package fabric

import (
	"context"
	"crypto/x509"
	"os"
	"path/filepath"
	"time"

	fabricidentity "github.com/hyperledger/fabric-gateway/pkg/identity"

	"grad/framework/identity"
	"grad/protocol"
	"grad/protocol/registry"
)

// AuthorizeRecovery checks the replacement enrollment against the registrar's
// configured MSP and the registry records before admitting the operation.
func (j Journal) AuthorizeRecovery(ctx context.Context, caller registry.Management, proof *protocol.RecoveryDualProofBundle) error {
	if proof == nil || proof.Challenge.DeploymentID != j.DeploymentID {
		return registry.Reject(protocol.ErrCodeRecoveryProofInvalid)
	}
	challenge := proof.Challenge
	peer, err := j.Instance.ReadPeer()
	if err != nil {
		return err
	}
	defer peer.Close()
	domain, err := ReadLedgerRecord[registry.Domain](ctx, peer, registry.KeyKindDomain, challenge.DomainID)
	if err != nil {
		return err
	}
	if caller != domain.Registrar {
		return registry.Reject(protocol.ErrCodeIdentityManagementForbidden)
	}
	subject, err := ReadLedgerRecord[registry.Identity](ctx, peer, registry.KeyKindIdentity, challenge.SubjectID)
	if err != nil {
		return err
	}
	cert, err := ReadLedgerRecord[registry.Certification](ctx, peer, registry.KeyKindCertification, domain.Certification)
	if err != nil {
		return err
	}
	role, ok := j.Instance.RoleForManagement(caller)
	if !ok {
		return registry.Reject(protocol.ErrCodeIdentityManagementForbidden)
	}
	_, msp, err := j.Instance.Role(role)
	if err != nil {
		return err
	}
	return identity.ValidateRecoveryAuthority(ctx, caller, proof, domain, subject, cert, recoveryMSP{msp}, time.Now())
}

type recoveryMSP struct{ dir string }

func (m recoveryMSP) ManagementAuthorities(_ context.Context, _ string) ([]*x509.Certificate, error) {
	roots, err := os.ReadDir(filepath.Join(m.dir, "cacerts"))
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "read management MSP roots", err)
	}
	var authorities []*x509.Certificate
	for _, root := range roots {
		if root.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(m.dir, "cacerts", root.Name()))
		if err != nil {
			return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "read management MSP root", err)
		}
		cert, err := fabricidentity.CertificateFromPEM(raw)
		if err != nil || !cert.IsCA {
			return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "invalid management MSP root", err)
		}
		authorities = append(authorities, cert)
	}
	return authorities, nil
}
