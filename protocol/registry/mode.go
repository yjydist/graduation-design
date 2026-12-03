package registry

import (
	"regexp"
	"slices"
)

const (
	ModeResourcePreauth = "RESOURCE_PREAUTH"
	ModeDomainAuthority = "DOMAIN_AUTHORITY"

	IssuerResourceOwner    = "RESOURCE_OWNER"
	IssuerDomainAuthority  = "DOMAIN_AUTHORITY"
	IssuerTaskCreator      = "TASK_CREATOR"
	IssuerRegisteredIssuer = "REGISTERED_ISSUER"
)

var (
	modeIdentifier  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	scopeIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

// AuthModeRule defines which active identity may issue a root grant. Domain
// authority rules name a scope in the task principal's domain. Registered
// issuer rules pin a specific ordinary identity in the approved deployment.
// RequireSameDomain restricts the issuer to the task principal's domain.
type AuthModeRule struct {
	ModeID                 string   `json:"modeId"`
	IssuerRule             string   `json:"issuerRule"`
	RequiredAuthorityScope string   `json:"requiredAuthorityScope,omitempty"`
	AllowedIssuerKinds     []string `json:"allowedIssuerKinds"`
	RequireSameDomain      bool     `json:"requireSameDomain"`
	IssuerSubject          string   `json:"issuerSubject,omitempty"`
}

// ValidModeID reports whether id can be a mode identifier and public ledger key suffix.
func ValidModeID(id string) bool { return modeIdentifier.MatchString(id) }

// ValidAuthorityScope reports whether scope can be used as a domain authority key.
func ValidAuthorityScope(scope string) bool { return scopeIdentifier.MatchString(scope) }

// Valid reports whether the rule describes one unambiguous root authorization
// policy. Only humans and services can be granted root signing authority.
func (r AuthModeRule) Valid() bool {
	if !ValidModeID(r.ModeID) || ValidateStringSet(r.AllowedIssuerKinds, 2, true) != nil ||
		(r.ModeID == ModeResourcePreauth && r.IssuerRule != IssuerResourceOwner) ||
		(r.ModeID == ModeDomainAuthority && r.IssuerRule != IssuerDomainAuthority) {
		return false
	}
	for _, kind := range r.AllowedIssuerKinds {
		if kind != EntityUser && kind != EntityService {
			return false
		}
	}
	switch r.IssuerRule {
	case IssuerResourceOwner:
		return r.RequiredAuthorityScope == "" && r.IssuerSubject == ""
	case IssuerDomainAuthority:
		return ValidAuthorityScope(r.RequiredAuthorityScope) && r.IssuerSubject == ""
	case IssuerTaskCreator:
		return r.RequiredAuthorityScope == "" && r.IssuerSubject == "" &&
			slices.Equal(r.AllowedIssuerKinds, []string{EntityUser})
	case IssuerRegisteredIssuer:
		return r.RequiredAuthorityScope == "" && validDIDWebID(r.IssuerSubject)
	default:
		return false
	}
}

// StandardAuthModeRules returns the two standard modes. authorityScope is the
// domain scope selected by the deployment for the DOMAIN_AUTHORITY mode.
func StandardAuthModeRules(authorityScope string) []AuthModeRule {
	return []AuthModeRule{
		{ModeID: ModeResourcePreauth, IssuerRule: IssuerResourceOwner, AllowedIssuerKinds: []string{EntityService}},
		{ModeID: ModeDomainAuthority, IssuerRule: IssuerDomainAuthority, AllowedIssuerKinds: []string{EntityService},
			RequiredAuthorityScope: authorityScope, RequireSameDomain: true},
	}
}

// AllowsRoot evaluates an approved mode against identities and the task from
// one state view. Callers verify credentials, deployment and time separately.
// Non-creator modes grant to the task creator. A creator mode grants directly
// to an agent in the task domain.
func (r AuthModeRule) AllowsRoot(task Task, issuer, grantee Identity, principal Domain, resourceOwner string) bool {
	if !r.Valid() || task.Mode != r.ModeID || issuer.ID == "" || grantee.ID == "" || issuer.ID == grantee.ID ||
		issuer.Status != Active || grantee.Status != Active || !slices.Contains(r.AllowedIssuerKinds, issuer.Kind) ||
		(r.RequireSameDomain && issuer.Domain != task.Domain) {
		return false
	}
	if r.IssuerRule == IssuerTaskCreator {
		return issuer.ID == task.Creator && issuer.Domain == task.Domain &&
			grantee.Kind == EntityAgent && grantee.Domain == task.Domain
	}
	if grantee.ID != task.Creator || grantee.Domain != task.Domain || grantee.Kind != EntityUser {
		return false
	}
	switch r.IssuerRule {
	case IssuerResourceOwner:
		return issuer.ID == resourceOwner
	case IssuerDomainAuthority:
		return principal.ID == task.Domain && principal.Status == Active &&
			issuer.Domain == principal.ID && issuer.ID == principal.Authorities[r.RequiredAuthorityScope]
	case IssuerRegisteredIssuer:
		return issuer.ID == r.IssuerSubject
	default:
		return false
	}
}
