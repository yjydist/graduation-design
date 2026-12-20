package procurement

import (
	"context"

	"grad/internal/protocol"
)

// The active key and its pending successor share a wallet row. Old rows decode with no pending key.
type walletKeys struct {
	walletActor
	Pending *walletActor `json:"pending,omitempty"`
}

func (c *Scene) localKeys(ctx context.Context, name string) (walletKeys, error) {
	profile, ok := c.actorProfileOf(name)
	if !ok || c.Local.Domain != profile.domain {
		return walletKeys{}, protocol.Reject(protocol.Unauthorized, name)
	}
	return loadMaterial[walletKeys](ctx, c.Local.Wallet, "actor/"+name)
}

func (c *Scene) replaceKeys(ctx context.Context, name string, before, after walletKeys) error {
	expected, err := protocol.MarshalCanonical(before)
	if err != nil {
		return err
	}
	replacement, err := protocol.MarshalCanonical(after)
	if err != nil {
		return err
	}
	return c.Local.Wallet.ReplaceMaterial(ctx, "actor/"+name, expected, replacement)
}

// registered selects the key and document anchored by the peer. Read-only
// checks must be able to see a committed rotation without activating it.
func (keys *walletKeys) registered(current protocol.Identity) (*walletActor, error) {
	if current.ApplicationKey == keys.Identity.ApplicationKey {
		return &keys.walletActor, nil
	}
	if keys.Pending != nil && current.ApplicationKey == keys.Pending.Identity.ApplicationKey {
		return keys.Pending, nil
	}
	return nil, protocol.Reject(protocol.StateConflict, current.DID)
}

func (c *Scene) wallet(ctx context.Context, name string) (walletActor, error) {
	keys, err := c.localKeys(ctx, name)
	if err != nil || keys.Pending == nil {
		return keys.walletActor, err
	}
	current, err := getLedger[protocol.Identity](ctx, c, "identity/"+keys.Identity.DID)
	if err != nil {
		// Prepare treats a missing wallet as first use. A staged wallet already exists.
		if protocol.CodeOf(err) == protocol.PathInvalid {
			return walletActor{}, protocol.Reject(protocol.StateConflict, keys.Identity.DID)
		}
		return walletActor{}, err
	}
	actor, err := keys.registered(current)
	if err != nil {
		return walletActor{}, err
	}
	if actor == keys.Pending {
		err = c.replaceKeys(ctx, name, keys, walletKeys{walletActor: *actor})
	}
	return *actor, err
}

// Rotate persists the candidate before submission so retries and restarted nodes can recover it.
func (c *Scene) Rotate(ctx context.Context, name string) error {
	profile, ok := c.actorProfileOf(name)
	if !ok {
		return protocol.Reject(protocol.InvalidSchema, name)
	}
	if c.Local.Domain != profile.domain {
		return c.Peers.post(ctx, profile.domain, "/scene/rotate", name, nil)
	}
	keys, err := c.localKeys(ctx, name)
	if err != nil {
		return err
	}
	current, err := getLedger[protocol.Identity](ctx, c, "identity/"+keys.Identity.DID)
	if err != nil {
		return err
	}
	if keys.Pending != nil && current.ApplicationKey == keys.Pending.Identity.ApplicationKey {
		return c.replaceKeys(ctx, name, keys, walletKeys{walletActor: *keys.Pending})
	}
	if current.ApplicationKey != keys.Identity.ApplicationKey {
		return protocol.Reject(protocol.StateConflict, current.DID)
	}
	if keys.Pending == nil {
		next, err := newWalletActor(profile, current.Manager, current.DID, current.KeyVersion+1, current.AccountCommitment)
		if err != nil {
			return err
		}
		staged := walletKeys{walletActor: keys.walletActor, Pending: &next}
		if err := c.replaceKeys(ctx, name, keys, staged); err != nil {
			return err
		}
		keys = staged
	}
	next := *keys.Pending
	_, err = c.Ledger.Submit(ctx, keys.Identity.Manager, "RotateKey", protocol.RotateInput{
		Mutation: protocol.Mutation{ID: current.DID, ExpectedRevision: current.Revision}, Key: next.Identity.ApplicationKey,
	})
	if err != nil {
		// A lost acknowledgement can follow a successful commit. Keep the staged key on uncertainty.
		observed, readErr := getLedger[protocol.Identity](ctx, c, "identity/"+current.DID)
		if readErr != nil || observed.ApplicationKey != next.Identity.ApplicationKey {
			return err
		}
	}
	return c.replaceKeys(ctx, name, keys, walletKeys{walletActor: next})
}
