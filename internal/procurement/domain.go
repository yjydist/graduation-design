package procurement

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"strconv"
	"strings"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

type Ledger interface {
	Read(context.Context, string) ([]byte, error)
	Submit(context.Context, protocol.Management, string, any) ([]byte, error)
	Snapshot(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error)
}

// Domain has only its own wallet and management signers.
type Domain struct {
	Topology
	Access       Access
	Local        framework.Node
	Managers     map[string]protocol.Management
	Ledger       Ledger
	GatewayStore GatewayStore
	Clock        func() time.Time
}

type walletActor struct {
	Identity    protocol.Identity    `json:"identity"`
	DIDDocument protocol.DIDDocument `json:"didDocument"`
	Key         []byte               `json:"privateKey"`
}

type assignedPath struct {
	Grants []string `json:"grants"`
	Leaf   string   `json:"leaf"`
}

func (c *Domain) now() time.Time {
	if c.Clock != nil {
		return c.Clock()
	}
	return time.Now()
}

func getLedger[T any](ctx context.Context, c *Domain, key string) (T, error) {
	return protocol.ReadRecord[T](func(key string) ([]byte, error) {
		return c.Ledger.Read(ctx, key)
	}, key)
}

func loadMaterial[T any](ctx context.Context, store framework.WalletStore, key string) (T, error) {
	var material T
	raw, err := store.Material(ctx, key)
	if err != nil {
		return material, err
	}
	err = protocol.Decode(raw, &material)
	return material, err
}

func saveMaterial(ctx context.Context, store framework.WalletStore, key string, value any) error {
	raw, err := protocol.MarshalCanonical(value)
	if err != nil {
		return err
	}
	return store.PutMaterial(ctx, key, raw)
}

func (w walletActor) privateKey() (*ecdsa.PrivateKey, error) { return protocol.ParsePrivateKey(w.Key) }

func (c *Domain) checkActorKey(p actorProfile, actor walletActor) error {
	key, err := actor.privateKey()
	if err != nil {
		return fmt.Errorf("decode %s wallet key: %w", p.name, err)
	}
	public, err := protocol.EncodePublicKey(&key.PublicKey)
	digest, docErr := protocol.Digest(actor.DIDDocument)
	identity := actor.Identity
	if err != nil || docErr != nil || public != identity.PublicKey || digest != identity.DocumentDigest ||
		identity.DID != c.actorDID(p) || identity.Manager != c.Managers[p.name] || identity.Role != p.role || identity.Domain != p.domain {
		return protocol.Reject(protocol.StateConflict, p.name)
	}
	return nil
}

func (c *Domain) wallet(ctx context.Context, name string) (walletActor, error) {
	p, ok := c.actorProfileOf(name)
	if !ok || p.domain != c.Local.Domain {
		return walletActor{}, protocol.Reject(protocol.Unauthorized, name)
	}
	actor, err := loadMaterial[walletActor](ctx, c.Local.Wallet, "actor/"+name)
	if err != nil {
		return walletActor{}, err
	}
	return actor, c.checkActorKey(p, actor)
}

// A successful registration is authoritative even if a subsequent local write fails.
func (c *Domain) registeredActor(ctx context.Context, name string) (walletActor, error) {
	w, err := c.wallet(ctx, name)
	if err != nil {
		return walletActor{}, err
	}
	current, err := getLedger[protocol.Identity](ctx, c, "identity/"+w.Identity.DID)
	if err != nil {
		return walletActor{}, err
	}
	if current.ApplicationKey != w.Identity.ApplicationKey {
		return walletActor{}, protocol.Reject(protocol.KeyVersionStale, current.DID)
	}
	if current.Manager != w.Identity.Manager || current.AccountCommitment != w.Identity.AccountCommitment || current.Status != protocol.Active {
		return walletActor{}, protocol.Reject(protocol.Unauthorized, current.DID)
	}
	w.Identity = current
	return w, nil
}

// Prepare provisions a fresh wallet once. T's public document pins the chaincode root.
func (c *Domain) Prepare(ctx context.Context) (protocol.Root, []byte, error) {
	domain, wallet := c.Local.Domain, c.Local.Wallet
	if wallet == nil || len(c.Actors(domain)) == 0 || c.Ports[domain] == 0 {
		return protocol.Root{}, nil, fmt.Errorf("invalid domain or wallet %q", domain)
	}
	for _, p := range c.profiles() {
		if p.domain != domain {
			continue
		}
		id := "actor/" + p.name
		if _, err := wallet.Material(ctx, id); err == nil {
			return protocol.Root{}, nil, protocol.Reject(protocol.StateConflict, id)
		} else if !missingAnchor(err, id) {
			return protocol.Root{}, nil, err
		}
		commitment, err := wallet.AccountCommitment(ctx, domain, p.name)
		if err != nil {
			return protocol.Root{}, nil, err
		}
		actor, err := newWalletActor(p, c.Managers[p.name], c.actorDID(p), 1, commitment)
		if err != nil {
			return protocol.Root{}, nil, err
		}
		if err := saveMaterial(ctx, wallet, id, actor); err != nil {
			return protocol.Root{}, nil, err
		}
	}
	if domain != "T" {
		return protocol.Root{}, nil, nil
	}
	t, err := c.wallet(ctx, "T")
	if err != nil {
		return protocol.Root{}, nil, err
	}
	doc, err := protocol.MarshalCanonical(t.DIDDocument)
	return protocol.Root{ApplicationKey: t.Identity.ApplicationKey, Manager: t.Identity.Manager}, doc, err
}

func newWalletActor(profile actorProfile, manager protocol.Management, did string, version uint64, commitment string) (walletActor, error) {
	key, err := protocol.GenerateKey()
	if err != nil {
		return walletActor{}, err
	}
	kid := did + "#key-" + strconv.FormatUint(version, 10)
	doc, err := protocol.NewDIDDocument(did, kid, &key.PublicKey)
	if err != nil {
		return walletActor{}, err
	}
	digest, err := protocol.Digest(doc)
	if err != nil {
		return walletActor{}, err
	}
	public, err := protocol.EncodePublicKey(&key.PublicKey)
	if err != nil {
		return walletActor{}, err
	}
	private, err := protocol.EncodePrivateKey(key)
	if err != nil {
		return walletActor{}, err
	}
	if !manager.Valid() || !protocol.ValidDigest(commitment) {
		return walletActor{}, protocol.Reject(protocol.InvalidSchema, profile.name)
	}
	identity := protocol.Identity{ApplicationKey: protocol.ApplicationKey{DID: did, KeyID: kid, KeyVersion: version,
		DocumentDigest: digest, PublicKey: public}, Domain: profile.domain, Role: profile.role, Manager: manager, AccountCommitment: commitment}
	return walletActor{identity, doc, private}, nil
}

func (c *Domain) submit(ctx context.Context, name, method string, input any) error {
	manager, ok := c.Managers[name]
	p, known := c.actorProfileOf(name)
	if !ok || !known || p.domain != c.Local.Domain {
		return protocol.Reject(protocol.Unauthorized, name)
	}
	_, err := c.Ledger.Submit(ctx, manager, method, input)
	return err
}

// publicIdentity returns only the committed or locally provisioned public descriptor.
func (c *Domain) publicIdentity(ctx context.Context, name string) (protocol.Identity, error) {
	p, ok := c.actorProfileOf(name)
	if !ok {
		return protocol.Identity{}, protocol.Reject(protocol.InvalidSchema, name)
	}
	if c.Local.Domain == p.domain {
		w, err := c.wallet(ctx, name)
		return w.Identity, err
	}
	return getLedger[protocol.Identity](ctx, c, "identity/"+c.actorDID(p))
}

func (c *Domain) DIDDocument(ctx context.Context, domain, path string) ([]byte, error) {
	name := "I" + domain
	if domain == "T" {
		name = "T"
	}
	if path != "/.well-known/did.json" {
		prefix, ok := strings.CutPrefix(path, "/subjects/")
		if !ok {
			return nil, protocol.Reject(protocol.PathInvalid, "")
		}
		name, ok = strings.CutSuffix(prefix, "/did.json")
		if !ok {
			return nil, protocol.Reject(protocol.PathInvalid, "")
		}
	}
	profile, ok := c.actorProfileOf(name)
	if !ok || profile.domain != domain || path != "/.well-known/did.json" && (profile.role == "issuer" || profile.role == "root") {
		return nil, protocol.Reject(protocol.PathInvalid, "")
	}
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return nil, err
	}
	return protocol.MarshalCanonical(wallet.DIDDocument)
}
