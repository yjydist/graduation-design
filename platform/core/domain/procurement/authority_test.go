package procurement

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/platform/core/domain/auth"
	"grad/platform/core/ledger"
	preg "grad/protocol/registry"
)

type authorityFixture struct {
	domain        preg.Domain
	certification preg.Certification
	identities    map[string]preg.Identity
	readError     error
}

func (r authorityFixture) Read(_ context.Context, use func(AuthorityRecords) error) error {
	return use(r)
}

func (r authorityFixture) Domain(string) (preg.Domain, error) {
	return r.domain, r.readError
}

func (r authorityFixture) Certification(string) (preg.Certification, error) {
	return r.certification, nil
}

func (r authorityFixture) Identity(id string) (preg.Identity, error) {
	record, ok := r.identities[id]
	if !ok {
		return preg.Identity{}, ledger.ErrRecordNotFound
	}
	return record, nil
}

func TestRegistryAuthorityUsesPinnedFacts(t *testing.T) {
	const (
		domainID = "A"
		owner    = "did:web:a.local"
		buyer    = "did:web:a.local:buyer"
		pa       = "did:web:a.local:pa"
	)
	bound := preg.Bound{DeploymentID: "test-deployment"}
	active := preg.Version{Status: preg.Active, Revision: 1}
	management := preg.Management{MSPID: "AMsp", CertificateSHA256: preg.Digest([]byte("test-certificate"))}
	now := time.Now()
	fixture := authorityFixture{
		domain: preg.Domain{Bound: bound, ID: domainID, DID: owner, Admin: management, Certification: "cert", Version: active},
		certification: preg.Certification{
			Bound: bound, ID: "cert", Domain: domainID, RootKeyVersion: 1, Version: active,
			Interval: preg.Interval{NBF: now.Add(-time.Hour).Unix(), EXP: now.Add(time.Hour).Unix()},
		},
		identities: map[string]preg.Identity{
			owner: {Bound: bound, ID: owner, Domain: domainID, Management: management, Kind: preg.EntityDomain, KeyVersion: 1, Version: active},
			buyer: {Bound: bound, ID: buyer, Domain: domainID, Management: management, Kind: preg.EntityUser, KeyVersion: 1, Version: active},
			pa:    {Bound: bound, ID: pa, Domain: domainID, Management: management, Kind: preg.EntityService, KeyVersion: 1, Version: active},
		},
	}
	authority := RegistryAuthority{
		Registry: fixture, DeploymentID: bound.DeploymentID, RootKeyVersion: 1,
		TaskCreator:        preg.TaskAuthority{Domain: domainID, Subject: buyer, Management: management},
		EligibleServiceIDs: []string{"did:web:a.local:missing", pa},
	}
	buyerPrincipal := auth.Principal{SubjectID: buyer, DomainID: domainID, Management: management, Role: auth.RoleBuyer}
	adminPrincipal := auth.Principal{SubjectID: owner, DomainID: domainID, Management: management, Role: auth.RoleAdmin}
	require.NoError(t, authority.VerifyPrincipal(t.Context(), buyerPrincipal))
	view, err := authority.ReadPurchasingAuthority(t.Context(), adminPrincipal)
	require.NoError(t, err)
	require.Equal(t, []string{pa}, view.EligibleServiceIDs)

	authority.RootKeyVersion = 2
	require.Equal(t, preg.ErrCodeIdentityManagementForbidden, preg.CodeOf(authority.VerifyPrincipal(t.Context(), buyerPrincipal)))
	authority.RootKeyVersion = 1
	fixture.readError = ledger.ErrRecordNotFound
	authority.Registry = fixture
	require.Equal(t, preg.ErrCodeIdentityManagementForbidden, preg.CodeOf(authority.VerifyPrincipal(t.Context(), buyerPrincipal)))

	failure := errors.New("peer unreachable")
	fixture.readError = failure
	authority.Registry = fixture
	require.ErrorIs(t, authority.VerifyPrincipal(t.Context(), buyerPrincipal), failure)
}
