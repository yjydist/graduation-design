// Package auth binds browser sessions and MCP bearer tokens to trusted local identities.
package auth

import (
	"bytes"
	"time"

	"grad/protocol/registry"
)

type Role string

const (
	RoleAdmin   Role = "ADMIN"
	RoleBuyer   Role = "BUYER"
	RoleAuditor Role = "AUDITOR"

	SessionLifetime = 8 * time.Hour
)

var (
	ErrLoginFailed       = registry.NewError("LOGIN_FAILED", "invalid username or password")
	ErrPrincipalInactive = registry.NewError(registry.ErrCodeIdentityInactive, "local account authorization is inactive")
	ErrSessionRequired   = registry.NewError("SESSION_REQUIRED", "active local session required")
)

// Principal identifies a local browser account and its registered management binding.
type Principal struct {
	DomainID        string              `json:"domainId"`
	SubjectID       string              `json:"subjectId"`
	Role            Role                `json:"role"`
	Management      registry.Management `json:"-"`
	AccountRevision int64               `json:"-"`
}

// Account is the local credential snapshot checked before issuing a session.
type Account struct {
	Username     string
	Principal    Principal
	PasswordHash []byte
}

func (a Account) Equal(b Account) bool {
	return a.Username == b.Username && a.Principal == b.Principal && bytes.Equal(a.PasswordHash, b.PasswordHash)
}

func (p Principal) SameBinding(other Principal) bool {
	p.AccountRevision, other.AccountRevision = 0, 0
	return p == other
}

type AccountSeed struct {
	Principal
	Username string
	Password string
}

type SessionView struct {
	DomainID  string   `json:"domainId"`
	SubjectID string   `json:"subjectId"`
	Role      Role     `json:"role"`
	Actions   []string `json:"actions"`
	CSRFToken string   `json:"csrfToken"`
}
