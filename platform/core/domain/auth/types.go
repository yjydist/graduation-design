package auth

import (
	"time"

	"grad/platform/internal/authmodel"
	"grad/protocol/registry"
)

type Role = authmodel.Role
type Principal = authmodel.Principal

const (
	RoleAdmin   Role = "ADMIN"
	RoleBuyer   Role = "BUYER"
	RoleAuditor Role = "AUDITOR"

	SessionLifetime = 8 * time.Hour
)

var (
	ErrLoginFailed     = registry.NewError("LOGIN_FAILED", "invalid username or password")
	ErrSessionRequired = registry.NewError("SESSION_REQUIRED", "active local session required")
)

// AccountSeed supplies a credential and identity binding from local host configuration.
type AccountSeed struct {
	Principal
	Username string `json:"username"`
	Password string `json:"password"`
}

// SessionView is the authenticated browser session payload returned after login or session lookup.
type SessionView struct {
	DomainID  string   `json:"domainId"`
	SubjectID string   `json:"subjectId"`
	Role      Role     `json:"role"`
	Actions   []string `json:"actions"`
	CSRFToken string   `json:"csrfToken"`
}
