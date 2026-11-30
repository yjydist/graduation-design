// Package registrymodel defines persistence values shared by the registry and its adapters.
package registrymodel

// CertificationKey identifies a certification published to a specific recipient.
type CertificationKey struct {
	DeploymentID string
	DomainID     string
	ID           string
	Recipient    string
}

// CertificationMaterial holds the proof bytes and their ledger digest.
type CertificationMaterial struct {
	JWS    string
	Digest string
}

// CertificationPublication binds delivered material to its original commit.
type CertificationPublication struct {
	CertificationKey
	CertificationMaterial
	RootKeyVersion uint64
	TxID           string
	BlockNumber    int64
	PublishedAt    int64
}

// GrantKey identifies material for one grant and recipient.
type GrantKey struct {
	DeploymentID string
	Recipient    string
	ID           string
}

// GrantMaterial holds the canonical package and its digest.
type GrantMaterial struct {
	JSON   []byte
	Digest string
}

// GrantPublication binds grant material to its original commit.
type GrantPublication struct {
	GrantKey
	GrantMaterial
	TxID        string
	BlockNumber int64
	PublishedAt int64
}
