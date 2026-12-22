package framework

import (
	"context"

	"grad/internal/protocol"
)

// Node binds a local wallet to a read-only registry. Public grant material
// is checked against its committed anchor before entering the local wallet.
type Node struct {
	Domain   string
	Wallet   WalletStore
	Registry interface {
		Read(context.Context, string) ([]byte, error)
	}
}

func anchored[T any](ctx context.Context, n *Node, key string) (T, error) {
	return protocol.ReadRecord[T](func(key string) ([]byte, error) { return n.Registry.Read(ctx, key) }, key)
}

func (n *Node) ReceiveGrant(ctx context.Context, input protocol.GrantInput) error {
	id := input.Claims.ID
	if !protocol.ValidRecordID(id) {
		return protocol.Reject(protocol.InvalidSchema, id)
	}
	key := "grant/" + id
	grant, err := anchored[protocol.Grant](ctx, n, key)
	if err != nil {
		return err
	}
	incoming, err := protocol.Digest(input.Claims)
	if err != nil {
		return err
	}
	anchored, err := protocol.Digest(grant.GrantClaims)
	if err != nil {
		return err
	}
	if incoming != anchored || protocol.DigestBytes([]byte(input.Token)) != grant.Digest {
		return protocol.Reject(protocol.PathInvalid, id)
	}
	raw, err := protocol.MarshalCanonical(input)
	if err != nil {
		return err
	}
	return n.Wallet.PutMaterial(ctx, key, raw)
}

// Grants returns committed records for all grants delivered for this task.
// A missing or inconsistent anchor makes the entire observation inconclusive.
func (n *Node) Grants(ctx context.Context, task string) ([]protocol.Grant, error) {
	if !protocol.ValidRecordID(task) {
		return nil, protocol.Reject(protocol.InvalidSchema, task)
	}
	keys, err := n.Wallet.GrantKeys(ctx, task)
	if err != nil {
		return nil, err
	}
	grants := make([]protocol.Grant, 0, len(keys))
	for _, key := range keys {
		grant, err := anchored[protocol.Grant](ctx, n, key)
		if err != nil {
			return nil, err
		}
		if grant.TaskID != task || "grant/"+grant.ID != key {
			return nil, protocol.Reject(protocol.PathInvalid, key)
		}
		grants = append(grants, grant)
	}
	return grants, nil
}

// PublicMaterial contains the signed public portion of a certification or identity.
type PublicMaterial struct{ Kind, ID, Token string }

// ReceiveIdentityMaterial verifies the ledger anchor before storing the public token.
func (n *Node) ReceiveIdentityMaterial(ctx context.Context, m PublicMaterial) error {
	if !protocol.ValidRecordID(m.ID) {
		return protocol.Reject(protocol.InvalidSchema, m.ID)
	}
	switch m.Kind {
	case "certification":
		cert, err := anchored[protocol.Certification](ctx, n, "certification/"+m.ID)
		if err != nil {
			return err
		}
		if cert.Digest != protocol.DigestBytes([]byte(m.Token)) {
			return protocol.Reject(protocol.Unauthorized, m.ID)
		}
	case "presentation":
		cred, err := anchored[protocol.Credential](ctx, n, "credential/"+m.ID)
		if err != nil {
			return err
		}
		if cred.Digest != protocol.DigestBytes([]byte(protocol.IssuerJWT(m.Token))) {
			return protocol.Reject(protocol.Unauthorized, m.ID)
		}
		issuer, err := anchored[protocol.Identity](ctx, n, "identity/"+cred.Issuer)
		if err != nil {
			return err
		}
		pub, err := protocol.ParsePublicKey(issuer.PublicKey)
		if err != nil {
			return err
		}
		scope := protocol.IssuerScope{Issuer: issuer.DID, KeyVersion: issuer.KeyVersion, Claims: []string{"domain", "role"}}
		presentation, err := protocol.VerifyIdentity(m.Token, issuer.ApplicationKey, pub, scope, nil)
		if err != nil {
			return err
		}
		if presentation.Claims.ID != m.ID || presentation.BindingJWT != "" {
			return protocol.Reject(protocol.Unauthorized, m.ID)
		}
	default:
		return protocol.Reject(protocol.InvalidSchema, m.Kind)
	}
	raw, err := protocol.MarshalCanonical(m.Token)
	if err != nil {
		return err
	}
	return n.Wallet.PutMaterial(ctx, m.Kind+"/"+m.ID, raw)
}
