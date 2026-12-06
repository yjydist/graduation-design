package service

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"grad/internal/protocol"
)

type Ledger interface {
	Read(context.Context, string) ([]byte, error)
	Submit(context.Context, protocol.Management, string, any) ([]byte, error)
}

type Access interface {
	Challenge(context.Context, protocol.ChallengeRequest) (protocol.Challenge, error)
	Execute(context.Context, protocol.AccessEvidence) (Execution, error)
}

type GrantDelivery interface {
	DeliverGrant(context.Context, string, protocol.GrantInput) error
}

type Cluster struct {
	Delivery     GrantDelivery
	Stores       map[string]WalletStore
	GatewayStore GatewayStore
	Ports        map[string]int
	Managers     map[string]protocol.Management
	Ledger       Ledger
	Access       Access
	Logger       *slog.Logger
	Clock        func() time.Time
}

type actorProfile struct {
	name   string
	domain string
	role   string
}

var profiles = []actorProfile{
	{"T", "T", "root"}, {"IA", "A", "issuer"}, {"IB", "B", "issuer"}, {"IC", "C", "issuer"},
	{"A0", "A", "owner"}, {"A1", "A", "delegate"}, {"B0", "B", "broker"},
	{"B1", "B", "buyer"}, {"B2", "B", "buyer"}, {"C0", "C", "owner"},
}

const (
	Catalog       = "urn:grad:resource:procurement:catalog"
	PurchaseScope = "procurement"
	ResourceTask  = "procurement-resource"
	AuthorityTask = "procurement-authority"
)

type walletActor struct {
	Identity    protocol.Identity    `json:"identity"`
	DIDDocument protocol.DIDDocument `json:"didDocument"`
	Key         []byte               `json:"privateKey"`
}

type assignedPath struct {
	Grants []string `json:"grants"`
	Leaf   string   `json:"leaf"`
}

type WalletView struct {
	Actor string `json:"actor"`
	DID   string `json:"did"`
	Role  string `json:"role"`
}

func (c *Cluster) now() time.Time {
	if c.Clock != nil {
		return c.Clock()
	}
	return time.Now()
}

func actorProfileOf(name string) (actorProfile, bool) {
	for _, profile := range profiles {
		if profile.name == name {
			return profile, true
		}
	}
	return actorProfile{}, false
}

func (c *Cluster) read(ctx context.Context, key string) ([]byte, error) {
	return c.Ledger.Read(ctx, key)
}

func getLedger[T any](ctx context.Context, c *Cluster, key string) (T, error) {
	return protocol.ReadRecord[T](func(key string) ([]byte, error) {
		return c.read(ctx, key)
	}, key)
}

func loadMaterial[T any](ctx context.Context, store WalletStore, key string) (T, error) {
	var material T
	raw, err := store.Material(ctx, key)
	if err != nil {
		return material, err
	}
	err = protocol.Decode(raw, &material)
	return material, err
}

func saveMaterial(ctx context.Context, store WalletStore, key string, value any) error {
	raw, err := protocol.MarshalCanonical(value)
	if err != nil {
		return err
	}
	return store.PutMaterial(ctx, key, raw)
}

func (c *Cluster) wallet(ctx context.Context, name string) (walletActor, error) {
	profile, ok := actorProfileOf(name)
	if !ok {
		return walletActor{}, protocol.Reject(protocol.Unauthorized, name)
	}
	return loadMaterial[walletActor](ctx, c.Stores[profile.domain], "actor/"+name)
}

func (w walletActor) privateKey() (*ecdsa.PrivateKey, error) { return protocol.ParsePrivateKey(w.Key) }

// Prepare provisions domain-local keys once and returns the public T anchor
// and document needed for CCaaS startup and offline trust verification.
func (c *Cluster) Prepare(ctx context.Context) (protocol.Root, []byte, error) {
	for _, profile := range profiles {
		if _, err := c.wallet(ctx, profile.name); err == nil {
			continue
		} else if protocol.CodeOf(err) != protocol.PathInvalid {
			return protocol.Root{}, nil, err
		}
		manager := c.Managers[profile.name]
		if !manager.Valid() || c.Ports[profile.domain] == 0 {
			return protocol.Root{}, nil, fmt.Errorf("missing manager or HTTP port for %s", profile.name)
		}
		actor, err := newWalletActor(profile, manager, c.actorDID(profile), 1, "")
		if err != nil {
			return protocol.Root{}, nil, err
		}
		if err := saveMaterial(ctx, c.Stores[profile.domain], "actor/"+profile.name, actor); err != nil {
			return protocol.Root{}, nil, err
		}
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
	if commitment == "" {
		commitment, err = protocol.AccountCommitment(profile.domain, profile.name, []byte(protocol.GenerateNonce()))
		if err != nil {
			return walletActor{}, err
		}
	}
	identity := protocol.Identity{ApplicationKey: protocol.ApplicationKey{DID: did, KeyID: kid, KeyVersion: version,
		DocumentDigest: digest, PublicKey: public}, Domain: profile.domain, Role: profile.role, Manager: manager, AccountCommitment: commitment}
	return walletActor{identity, doc, private}, nil
}

func (c *Cluster) actorDID(profile actorProfile) string {
	did := c.did(profile.domain)
	if profile.role != "issuer" && profile.role != "root" {
		did += ":subjects:" + profile.name
	}
	return did
}

func (c *Cluster) did(domain string) string {
	return "did:web:127.0.0.1%3A" + strconv.Itoa(c.Ports[domain])
}

func (c *Cluster) submit(ctx context.Context, name, method string, input any) error {
	actor, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	_, err = c.Ledger.Submit(ctx, actor.Identity.Manager, method, input)
	return err
}

func (c *Cluster) ensure(ctx context.Context, key, actor, method string, input any) error {
	_, err := c.read(ctx, key)
	if err == nil {
		return nil
	}
	if protocol.CodeOf(err) != protocol.PathInvalid {
		return err
	}
	return c.submit(ctx, actor, method, input)
}

// Bootstrap registers the common root and A/B/C, then issues credentials and
// two fixed procurement tasks. Existing ledger objects retain their state.
func (c *Cluster) Bootstrap(ctx context.Context) error {
	if err := c.ensure(ctx, protocol.RootKey, "T", "Initialize", nil); err != nil {
		return err
	}
	window := protocol.Window{NotBefore: c.now().Unix() - 5, Expires: c.now().Add(24 * time.Hour).Unix()}
	for _, domain := range []string{"A", "B", "C"} {
		issuer := "I" + domain
		admin := c.Managers[issuer]
		record := protocol.Domain{ID: domain, DID: c.did(domain), Admin: admin, Registrar: admin}
		if err := c.ensure(ctx, "domain/"+domain, "T", "RegisterDomain", record); err != nil {
			return err
		}
		for _, profile := range profiles {
			if profile.domain != domain {
				continue
			}
			wallet, err := c.wallet(ctx, profile.name)
			if err != nil {
				return err
			}
			if err := c.ensure(ctx, "identity/"+wallet.Identity.DID, issuer, "RegisterIdentity", wallet.Identity); err != nil {
				return err
			}
		}
		current, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
		if err != nil {
			return err
		}
		if current.Certification == "" {
			if err := c.Certify(ctx, domain, "domain-"+domain, window, []string{"domain", "role", "department"}); err != nil {
				return err
			}
		}
		for _, profile := range profiles {
			if profile.domain != domain || profile.role == "issuer" {
				continue
			}
			if err := c.IssueIdentity(ctx, profile.name, window); err != nil {
				return err
			}
		}
	}
	if err := c.Associate(ctx, "A1", "B1", window); err != nil {
		return err
	}

	for domain, owner := range map[string]string{"A": "A0", "C": "C0"} {
		record, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
		if err != nil {
			return err
		}
		if _, found := record.Authorities[PurchaseScope]; found {
			continue
		}
		wallet, err := c.wallet(ctx, owner)
		if err != nil {
			return err
		}
		if err := c.submit(ctx, "I"+domain, "SetDomainAuthority", protocol.AuthorityInput{
			Mutation: protocol.Mutation{ID: domain, ExpectedRevision: record.Revision}, Scope: PurchaseScope, Subject: wallet.Identity.DID,
		}); err != nil {
			return err
		}
	}
	for _, fixture := range []struct{ id, mode string }{{ResourceTask, protocol.ResourcePreauth}, {AuthorityTask, protocol.DomainAuthority}} {
		if _, err := c.CreatePath(ctx, fixture.id, fixture.mode, 100000, 3, "B1"); err != nil {
			return err
		}
	}
	return nil
}

// Certify publishes a new T certification and distributes the public signed
// material to the three domains before activating it on-chain.
func (c *Cluster) Certify(ctx context.Context, domain, id string, window protocol.Window, claims []string) error {
	root, err := c.wallet(ctx, "T")
	if err != nil {
		return err
	}
	issuer, err := c.wallet(ctx, "I"+domain)
	if err != nil {
		return err
	}
	current, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return err
	}
	token, err := loadMaterial[string](ctx, c.Stores["T"], "certification/"+id)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		key, err := root.privateKey()
		if err != nil {
			return err
		}
		token, err = protocol.SignCertification(key, root.Identity.KeyID, protocol.CertificationClaims{
			ID: id, Issuer: root.Identity.DID, Domain: domain, Window: window,
			Scopes: []protocol.IssuerScope{{Issuer: issuer.Identity.DID, KeyVersion: issuer.Identity.KeyVersion, Claims: claims}},
		})
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	for _, copyDomain := range []string{"T", "A", "B", "C"} {
		if err := saveMaterial(ctx, c.Stores[copyDomain], "certification/"+id, token); err != nil {
			return err
		}
	}
	return c.ensure(ctx, "certification/"+id, "T", "CertifyDomain", protocol.CertifyDomainInput{
		Domain: domain, Token: token, ExpectedRevision: current.Revision,
	})
}

func credentialID(identity protocol.Identity) string {
	return identity.DID + "-" + strconv.FormatUint(identity.KeyVersion, 10)
}

func (c *Cluster) IssueIdentity(ctx context.Context, name string, window protocol.Window) error {
	holder, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	identity := holder.Identity
	id := credentialID(identity)
	material, err := loadMaterial[protocol.IdentityMaterial](ctx, c.Stores[identity.Domain], "credential/"+id)
	issuer, issuerErr := c.wallet(ctx, "I"+identity.Domain)
	if issuerErr != nil {
		return issuerErr
	}
	if protocol.CodeOf(err) == protocol.PathInvalid {
		pub, err := protocol.ParsePublicKey(identity.PublicKey)
		if err != nil {
			return err
		}
		jwk, err := protocol.JWK(pub)
		if err != nil {
			return err
		}
		key, err := issuer.privateKey()
		if err != nil {
			return err
		}
		material, err = protocol.SignIdentity(key, issuer.Identity.KeyID, protocol.IdentityClaims{
			ID: id, Issuer: issuer.Identity.DID, Subject: identity.DID, SubjectVersion: identity.KeyVersion,
			IssuerVersion: issuer.Identity.KeyVersion, Window: window, Confirmation: protocol.Confirmation{JWK: jwk},
		}, map[string]string{"domain": identity.Domain, "role": identity.Role, "department": "procurement"})
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := saveMaterial(ctx, c.Stores[identity.Domain], "credential/"+id, material); err != nil {
		return err
	}
	// Remote wallets receive only the mandatory presentation of ancestors.
	presented, err := material.Present("domain", "role")
	if err != nil {
		return err
	}
	for _, domain := range []string{"A", "B", "C"} {
		if err := saveMaterial(ctx, c.Stores[domain], "presentation/"+id, presented); err != nil {
			return err
		}
	}
	return c.ensure(ctx, "credential/"+id, "I"+identity.Domain, "RegisterCredential", protocol.Credential{
		ID: id, Subject: identity.DID, Issuer: issuer.Identity.DID, SubjectVersion: identity.KeyVersion,
		IssuerVersion: issuer.Identity.KeyVersion, Digest: protocol.DigestBytes([]byte(material.IssuerJWT)), Window: window,
	})
}

func (c *Cluster) WalletView(ctx context.Context, name string) (WalletView, error) {
	wallet, err := c.wallet(ctx, name)
	return WalletView{Actor: name, DID: wallet.Identity.DID, Role: wallet.Identity.Role}, err
}

func (c *Cluster) DIDDocument(ctx context.Context, domain, path string) ([]byte, error) {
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
	profile, ok := actorProfileOf(name)
	if !ok || profile.domain != domain || path != "/.well-known/did.json" && (profile.role == "issuer" || profile.role == "root") {
		return nil, protocol.Reject(protocol.PathInvalid, "")
	}
	wallet, err := c.wallet(ctx, name)
	if err != nil {
		return nil, err
	}
	return protocol.MarshalCanonical(wallet.DIDDocument)
}

// SetDomainStatus submits the trust root's domain status update at the current revision.
func (c *Cluster) SetDomainStatus(ctx context.Context, domain, status string) error {
	current, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return err
	}
	return c.submit(ctx, "T", "SetDomainStatus", protocol.StatusInput{
		Mutation: protocol.Mutation{ID: domain, ExpectedRevision: current.Revision}, Status: status,
	})
}

// Associate requires each domain registrar to submit the same association digest.
func (c *Cluster) Associate(ctx context.Context, source, target string, window protocol.Window) error {
	left, err := c.wallet(ctx, source)
	if err != nil {
		return err
	}
	right, err := c.wallet(ctx, target)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("link-%s-%d-%s-%d", source, left.Identity.KeyVersion, target, right.Identity.KeyVersion)
	link, err := getLedger[protocol.IdentityLink](ctx, c, "link/"+id)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		link = protocol.IdentityLink{ID: id, Source: left.Identity.DID, SourceVersion: left.Identity.KeyVersion,
			SourceCommitment: left.Identity.AccountCommitment, Target: right.Identity.DID, TargetVersion: right.Identity.KeyVersion,
			TargetCommitment: right.Identity.AccountCommitment, Window: window}
		link.ProposalDigest, err = link.Digest()
		if err != nil {
			return err
		}
		if err := c.submit(ctx, "I"+left.Identity.Domain, "ProposeIdentityLink", link); err != nil {
			return err
		}
		link.State = protocol.State{Status: protocol.Pending, Revision: 1}
	} else if err != nil {
		return err
	}
	if link.Status != protocol.Pending {
		return nil
	}
	return c.submit(ctx, "I"+right.Identity.Domain, "ApproveIdentityLink", protocol.LinkApproval{
		Mutation: protocol.Mutation{ID: id, ExpectedRevision: link.Revision}, Digest: link.ProposalDigest,
	})
}
