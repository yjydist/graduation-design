package procurement

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"grad/platform/core/domain/auth"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/ledger"
	"grad/protocol"
	preg "grad/protocol/registry"
)

// AuthorityRecords exposes the registry facts required for browser authorization.
// Methods inherit the enclosing read's context and return ledger.ErrRecordNotFound for absence.
type AuthorityRecords interface {
	Domain(string) (preg.Domain, error)
	Certification(string) (preg.Certification, error)
	Identity(string) (preg.Identity, error)
}

// AuthorityRegistry opens one registry read scope for an authorization check.
// The reader is confined to the callback's lifetime.
type AuthorityRegistry interface {
	Read(context.Context, func(AuthorityRecords) error) error
}

// RegistryAuthority verifies browser principals and PA eligibility against the
// authority rules and pinned bootstrap values for one deployment.
type RegistryAuthority struct {
	Registry           AuthorityRegistry
	DeploymentID       string
	TaskCreator        preg.TaskAuthority
	RootKeyVersion     uint64
	EligibleServiceIDs []string
}

var _ AuthorityReader = RegistryAuthority{}

func (a RegistryAuthority) VerifyPrincipal(ctx context.Context, principal auth.Principal) error {
	if !auth.ValidPrincipal(principal, principal.DomainID) {
		return principalForbidden()
	}
	return a.Registry.Read(ctx, func(records AuthorityRecords) error {
		return a.verifyPrincipal(records, principal)
	})
}

func (a RegistryAuthority) verifyPrincipal(records AuthorityRecords, principal auth.Principal) error {
	domain, err := records.Domain(principal.DomainID)
	if err != nil {
		return authorityReadError(err)
	}
	if domain.ID != principal.DomainID || domain.DeploymentID != a.DeploymentID ||
		domain.Status != preg.Active || domain.Certification == "" {
		return principalForbidden()
	}
	cert, err := records.Certification(domain.Certification)
	if err != nil {
		return authorityReadError(err)
	}
	if cert.DeploymentID != a.DeploymentID || cert.ID != domain.Certification || cert.Domain != domain.ID ||
		cert.Status != preg.Active || cert.RootKeyVersion != a.RootKeyVersion ||
		!cert.Interval.Current(time.Now(), preg.PeerTimeWindow+preg.ClockError) {
		return principalForbidden()
	}
	domainIdentity, err := records.Identity(domain.DID)
	if err != nil {
		return authorityReadError(err)
	}
	if !identityMatches(domainIdentity, a.DeploymentID, domain.ID, domain.DID, domain.Admin) || domainIdentity.Kind != preg.EntityDomain {
		return principalForbidden()
	}
	if principal.Role == auth.RoleAdmin || principal.Role == auth.RoleAuditor {
		if principal.SubjectID == domain.DID && principal.Management == domain.Admin {
			return nil
		}
		return principalForbidden()
	}
	id, err := records.Identity(principal.SubjectID)
	if err != nil {
		return authorityReadError(err)
	}
	if !identityMatches(id, a.DeploymentID, domain.ID, principal.SubjectID, principal.Management) {
		return principalForbidden()
	}
	buyer := a.TaskCreator
	if principal.Role == auth.RoleBuyer && id.Kind == preg.EntityUser && buyer.Domain == domain.ID && buyer.Subject == id.ID && buyer.Management == id.Management {
		return nil
	}
	return principalForbidden()
}

func identityMatches(id preg.Identity, deploymentID, domainID, subjectID string, management preg.Management) bool {
	return id.DeploymentID == deploymentID && id.Domain == domainID && id.ID == subjectID &&
		id.Management == management && id.Status == preg.Active && id.KeyVersion > 0
}

func authorityReadError(err error) error {
	if errors.Is(err, ledger.ErrRecordNotFound) {
		return principalForbidden()
	}
	return err
}

func principalForbidden() error {
	return preg.NewError(preg.ErrCodeIdentityManagementForbidden, "local principal inactive or does not match registry")
}

func (a RegistryAuthority) ReadPurchasingAuthority(ctx context.Context, principal auth.Principal) (PurchasingAuthority, error) {
	var view PurchasingAuthority
	err := a.Registry.Read(ctx, func(records AuthorityRecords) error {
		var err error
		view, err = a.readPurchasingAuthority(records, principal)
		return err
	})
	return view, err
}

func (a RegistryAuthority) readPurchasingAuthority(records AuthorityRecords, principal auth.Principal) (PurchasingAuthority, error) {
	var view PurchasingAuthority
	domain, err := records.Domain(principal.DomainID)
	if err != nil {
		return view, authorityReadError(err)
	}
	if principal.Role != auth.RoleAdmin || domain.ID != principal.DomainID || domain.DID != principal.SubjectID ||
		domain.DeploymentID != a.DeploymentID || domain.Status != preg.Active || domain.Admin != principal.Management {
		return view, principalForbidden()
	}
	view.DomainID = domain.ID
	view.ExpectedRevision = domain.Revision
	if domain.PurchasingAuthority != "" {
		view.PurchasingAuthority = &domain.PurchasingAuthority
	}
	candidates := append(slices.Clone(a.EligibleServiceIDs), domain.PurchasingAuthority)
	slices.Sort(candidates)
	view.EligibleServiceIDs = make([]string, 0, len(candidates))
	for _, candidate := range slices.Compact(candidates) {
		if candidate == "" {
			continue
		}
		if err := a.checkPurchasingAuthority(records, principal, candidate); err != nil {
			if preg.HasCode(err, preg.ErrCodePurchasingAuthorityInvalid) {
				continue
			}
			return view, err
		}
		view.EligibleServiceIDs = append(view.EligibleServiceIDs, candidate)
	}
	return view, nil
}

func (a RegistryAuthority) CheckPurchasingAuthority(ctx context.Context, principal auth.Principal, subject string) error {
	if principal.Role != auth.RoleAdmin {
		return principalForbidden()
	}
	return a.Registry.Read(ctx, func(records AuthorityRecords) error {
		return a.checkPurchasingAuthority(records, principal, subject)
	})
}

func (a RegistryAuthority) checkPurchasingAuthority(records AuthorityRecords, principal auth.Principal, subject string) error {
	id, err := records.Identity(subject)
	if err != nil && !errors.Is(err, ledger.ErrRecordNotFound) {
		return err
	}
	if !identityMatches(id, a.DeploymentID, principal.DomainID, subject, id.Management) || id.Kind != preg.EntityService ||
		!id.Management.Valid() || id.Management.MSPID != principal.DomainID+"Msp" {
		return preg.Reject(preg.ErrCodePurchasingAuthorityInvalid)
	}
	return nil
}

// AuthorityService coordinates purchasing authority reads, idempotent updates,
// and operation status lookups on top of an AuthorityReader and domreg.Service.
type AuthorityService struct {
	deploymentID string
	authority    AuthorityReader
	registry     *domreg.Service
}

// NewAuthorityService creates an AuthorityService for deploymentID.
func NewAuthorityService(deploymentID string, authority AuthorityReader, reg *domreg.Service) *AuthorityService {
	return &AuthorityService{
		deploymentID: deploymentID,
		authority:    authority,
		registry:     reg,
	}
}

// VerifyPrincipal validates that principal is active and authorized by the current registry.
func (s *AuthorityService) VerifyPrincipal(ctx context.Context, principal auth.Principal) error {
	if s == nil || s.authority == nil {
		return ErrUnavailable
	}
	return s.authority.VerifyPrincipal(ctx, principal)
}

// ReadPurchasingAuthority returns the domain's current purchasing authority configuration.
func (s *AuthorityService) ReadPurchasingAuthority(ctx context.Context, principal auth.Principal) (PurchasingAuthority, error) {
	if s == nil || s.authority == nil {
		return PurchasingAuthority{}, ErrUnavailable
	}
	if principal.Role != auth.RoleAdmin {
		return PurchasingAuthority{}, principalForbidden()
	}
	return s.authority.ReadPurchasingAuthority(ctx, principal)
}

// SetPurchasingAuthority validates and submits an idempotent SetPurchasingAuthority management operation.
func (s *AuthorityService) SetPurchasingAuthority(
	ctx context.Context,
	principal auth.Principal,
	idempotencyKey string,
	expectedRevision uint64,
	authority *string,
) (*domreg.OperationView, error) {
	if s == nil || s.authority == nil || s.registry == nil {
		return nil, ErrUnavailable
	}
	if principal.Role != auth.RoleAdmin {
		return nil, principalForbidden()
	}
	if expectedRevision == 0 || expectedRevision > uint64(protocol.MaxSafeInt) ||
		(authority != nil && (!strings.HasPrefix(*authority, "did:web:") || len(*authority) <= len("did:web:"))) {
		return nil, preg.NewError(preg.ErrCodeInvalidSchema, "positive expectedRevision and service DID or null required")
	}
	if idempotencyKey == "" {
		return nil, preg.NewError(preg.ErrCodeInvalidSchema, "idempotency key required")
	}
	update := preg.PurchasingAuthorityUpdate{
		Bound:            preg.Bound{DeploymentID: s.deploymentID},
		DomainID:         principal.DomainID,
		ExpectedRevision: expectedRevision,
	}
	if authority != nil {
		update.PurchasingAuthority = *authority
		// A replay already bound to the exact caller and key must return its original outcome,
		// even when the target service has since lost eligibility.
		opID := domreg.ManagementOperationID(s.deploymentID, principal.Management, SetPurchasingAuthorityMethod, idempotencyKey)
		_, err := s.registry.Operation(ctx, principal.Management, opID)
		switch preg.CodeOf(err) {
		case preg.ErrCodeOperationUnknown:
			if err := s.authority.CheckPurchasingAuthority(ctx, principal, *authority); err != nil {
				return nil, err
			}
		default:
			if err != nil {
				return nil, err
			}
		}
	}
	return s.registry.Submit(ctx, principal.Management, SetPurchasingAuthorityMethod, idempotencyKey, update)
}

// GetOperation returns an operation owned by principal's management identity, hiding foreign
// or unauthorized operations as OPERATION_UNKNOWN.
func (s *AuthorityService) GetOperation(ctx context.Context, principal auth.Principal, opID string) (*domreg.OperationView, error) {
	if s == nil || s.registry == nil {
		return nil, ErrUnavailable
	}
	view, err := s.registry.Operation(ctx, principal.Management, opID)
	if err != nil {
		if preg.HasCode(err, preg.ErrCodeIdentityManagementForbidden) || preg.HasCode(err, preg.ErrCodeOperationUnknown) {
			return nil, preg.NewError(preg.ErrCodeOperationUnknown, "unknown operation")
		}
		return nil, err
	}
	return view, nil
}
