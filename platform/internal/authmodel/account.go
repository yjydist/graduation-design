// Package authmodel contains shared identity values for browser authentication.
package authmodel

import (
	"bytes"

	"grad/protocol/registry"
)

type Role string

type Principal struct {
	DomainID   string              `json:"domainId"`
	SubjectID  string              `json:"subjectId"`
	Role       Role                `json:"role"`
	Management registry.Management `json:"management"`
}

// Account is a snapshot of the local credential and its registry identity binding.
type Account struct {
	Username     string
	Principal    Principal
	PasswordHash []byte
}

func (a Account) Equal(b Account) bool {
	return a.Username == b.Username && a.Principal == b.Principal && bytes.Equal(a.PasswordHash, b.PasswordHash)
}
