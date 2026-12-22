package procurement

import (
	"context"

	"grad/internal/protocol"
)

// Rotate changes only the holder key. Existing credentials and grants remain
// bound to the old version. A new credential requires an explicit issuance.
func (c *Client) Rotate(ctx context.Context, name string) error {
	p, ok := c.actorProfileOf(name)
	if !ok || p.role == "root" || p.role == "issuer" {
		return protocol.Reject(protocol.InvalidSchema, name)
	}
	return c.nodes[p.domain].rotate(ctx, p)
}

func (c *Domain) rotate(ctx context.Context, p actorProfile) error {
	actor, err := c.registeredActor(ctx, p.name)
	if err != nil {
		return err
	}
	current := actor.Identity
	next, err := newWalletActor(p, current.Manager, current.DID, current.KeyVersion+1, current.AccountCommitment)
	if err != nil {
		return err
	}
	if err := c.submit(ctx, p.name, "RotateKey", protocol.RotateInput{
		Mutation: protocol.Mutation{ID: current.DID, ExpectedRevision: current.Revision}, Key: next.Identity.ApplicationKey,
	}); err != nil {
		return err
	}
	return saveMaterial(ctx, c.Local.Wallet, "actor/"+p.name, next)
}
