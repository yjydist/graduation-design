// Package password implements workbench password hashing with bcrypt.
package password

import "golang.org/x/crypto/bcrypt"

// Bcrypt provides the hashing and verification of workbench credentials.
type Bcrypt struct{}

func (Bcrypt) Hash(password string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
}

func (Bcrypt) Matches(hash []byte, password string) bool {
	if len(hash) == 0 {
		// Treat an unknown user like a registered one for timing.
		const dummyHash = "$2a$10$7EqJtq98hPqEX7fNZaFWoO5LNbknSZEZ.pNsnTP/062rQUpH5r3Eq"
		_ = bcrypt.CompareHashAndPassword([]byte(dummyHash), []byte(password))
		return false
	}
	return bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil
}
