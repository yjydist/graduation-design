package procurement

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"slices"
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

type Access interface {
	Challenge(context.Context, protocol.ChallengeRequest) (protocol.Challenge, error)
	Execute(context.Context, protocol.AccessEvidence) (Execution, error)
}

// Scene runs procurement use cases on one local node. An operator client has
// no wallet and dispatches its operations through the instance endpoints.
type Scene struct {
	Roster
	Peers          *DomainHTTP
	Audit          HTTPAccess
	AuditReadToken string
	Local          framework.Node
	GatewayStore   GatewayStore
	Ports          map[string]int
	Managers       map[string]protocol.Management
	Ledger         Ledger
	Access         Access
	Clock          func() time.Time
	renewals       *renewalHints
}

// DomainCapabilities describes the roles in the procurement scenario.
func DomainCapabilities(domain string) framework.Capabilities {
	return framework.Capabilities{TrustRoot: domain == "T", IssuerDelegator: domain == "A" || domain == "B" || domain == "C", WalletClient: domain == "A" || domain == "B", AccessGateway: domain == "C"}
}

type actorProfile struct {
	name   string
	domain string
	role   string
}

// Roster selects the participants provisioned for one allocation. Only tests
// and experiments comparing two independent buyers add a second wallet.
type Roster uint8

const (
	SingleBuyer Roster = 1
	TwoBuyers   Roster = 2
)

func (r Roster) profiles() []actorProfile {
	actors := []actorProfile{
		{"T", "T", "root"}, {"IA", "A", "issuer"}, {"IB", "B", "issuer"}, {"IC", "C", "issuer"},
		{"A0", "A", "owner"}, {"A1", "A", "delegate"}, {"B0", "B", "broker"},
		{"B1", "B", "buyer"}, {"C0", "C", "owner"},
	}
	if r == TwoBuyers {
		actors = append(actors, actorProfile{"B2", "B", "buyer"})
	}
	return actors
}

func (r Roster) actorProfileOf(name string) (actorProfile, bool) {
	for _, profile := range r.profiles() {
		if profile.name == name {
			return profile, true
		}
	}
	return actorProfile{}, false
}

// Actors lists the identities a domain needs, including its issuer.
func (r Roster) Actors(domain string) []string {
	var names []string
	for _, actor := range r.profiles() {
		if actor.domain == domain {
			names = append(names, actor.name)
		}
	}
	return names
}

const (
	Catalog       = "urn:grad:resource:procurement:catalog"
	PurchaseScope = "procurement"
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

func (c *Scene) now() time.Time {
	if c.Clock != nil {
		return c.Clock()
	}
	return time.Now()
}

func getLedger[T any](ctx context.Context, c *Scene, key string) (T, error) {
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

func keepMaterial[T any](ctx context.Context, wallet framework.WalletStore, id string, issued T) (T, error) {
	wire, err := protocol.MarshalCanonical(issued)
	if err != nil {
		return issued, err
	}
	kept, err := wallet.KeepMaterial(ctx, id, wire)
	if err != nil {
		return issued, err
	}
	var original T
	err = protocol.Decode(kept, &original)
	return original, err
}

// signingDraft keeps committed signing material and replaces expired, uncommitted bytes atomically.
func signingDraft[T any](ctx context.Context, c *Scene, key string, tokenOf func(T) string, expires func(T) (int64, error), sign func() (T, error)) (T, error) {
	wallet := c.Local.Wallet
	var prior T
	raw, err := wallet.Material(ctx, key)
	switch protocol.CodeOf(err) {
	case "ALLOW":
		if err := protocol.Decode(raw, &prior); err != nil {
			return prior, err
		}
		expiry, err := expires(prior)
		if err != nil || expiry > c.now().Unix() {
			return prior, err
		}
		if _, err := c.Ledger.Read(ctx, key); !missingAnchor(err, key) {
			return prior, err
		}
	case protocol.PathInvalid:
	default:
		return prior, err
	}
	fresh, err := sign()
	if err != nil {
		return prior, err
	}
	return storeDraft(ctx, wallet, key, raw, tokenOf(prior), fresh)
}

// storeDraft preserves the earlier signature by digest in case its submission
// commits after the absence check. Concurrent retries reuse the winning draft.
func storeDraft[T any](ctx context.Context, wallet framework.WalletStore, key string, raw []byte, priorToken string, fresh T) (T, error) {
	if raw == nil {
		return keepMaterial(ctx, wallet, key, fresh)
	}
	digest := protocol.DigestBytes([]byte(priorToken))
	if _, err := wallet.KeepMaterial(ctx, key+"/draft/"+digest, raw); err != nil {
		return fresh, err
	}
	replacement, err := protocol.MarshalCanonical(fresh)
	if err != nil {
		return fresh, err
	}
	if err := wallet.ReplaceMaterial(ctx, key, raw, replacement); protocol.CodeOf(err) == protocol.StateConflict {
		return loadMaterial[T](ctx, wallet, key)
	} else if err != nil {
		return fresh, err
	}
	return fresh, nil
}

func (w walletActor) privateKey() (*ecdsa.PrivateKey, error) { return protocol.ParsePrivateKey(w.Key) }

func (c *Scene) checkActorKey(p actorProfile, actor walletActor) error {
	key, err := actor.privateKey()
	if err != nil {
		return fmt.Errorf("restore %s wallet key: %w", p.name, err)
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

// The peer selects the current version even when a restored wallet still
// contains an unexpired credential and publication pointer for an older key.
func (c *Scene) registeredLocalActor(ctx context.Context, p actorProfile) (walletActor, error) {
	current, err := getLedger[protocol.Identity](ctx, c, "identity/"+c.actorDID(p))
	if err != nil {
		return walletActor{}, err
	}
	return c.actorForIdentity(ctx, p, current)
}

// Never activate a pending key or provision missing material during a read.
func (c *Scene) actorForIdentity(ctx context.Context, p actorProfile, current protocol.Identity) (walletActor, error) {
	keys, err := c.localKeys(ctx, p.name)
	if err != nil {
		return walletActor{}, err
	}
	actor, err := keys.registered(current)
	if err != nil {
		if current.KeyVersion != keys.Identity.KeyVersion {
			return walletActor{}, protocol.Reject(protocol.KeyVersionStale, current.DID)
		}
		return walletActor{}, err
	}
	if err := c.checkActorKey(p, *actor); err != nil {
		return walletActor{}, err
	}
	return *actor, nil
}

// First startup can precede registration. T is pinned by the instance before Fabric starts.
func (c *Scene) checkRestoredActor(ctx context.Context, p actorProfile, actor walletActor) error {
	if err := c.checkActorKey(p, actor); err != nil || c.Local.TrustRoot {
		return err
	}
	identity := actor.Identity
	ready, err := c.Bootstrapped(ctx)
	if err != nil {
		return err
	}
	if c.Ledger == nil {
		if ready {
			return protocol.Reject(protocol.StateUnavailable, p.name)
		}
		return nil
	}
	current, err := getLedger[protocol.Identity](ctx, c, "identity/"+identity.DID)
	if protocol.CodeOf(err) == protocol.PathInvalid && !ready {
		return nil
	}
	if err != nil {
		return err
	}
	// A missing or malformed salt conflicts with the registration. Never replace it on restore.
	matches, err := c.Local.Wallet.VerifyAccountCommitment(ctx, p.domain, p.name, current.AccountCommitment)
	if err != nil {
		if code := protocol.CodeOf(err); code == protocol.PathInvalid || code == protocol.InvalidSchema {
			return protocol.Reject(protocol.StateConflict, p.name)
		}
		return err
	}
	if !matches || identity.AccountCommitment != current.AccountCommitment ||
		current.ApplicationKey != identity.ApplicationKey || current.Manager != identity.Manager {
		return protocol.Reject(protocol.StateConflict, p.name)
	}
	return nil
}

// Prepare provisions this domain only. The T node also returns the public root
// and document used to configure chaincode and offline trust verification.
func (c *Scene) Prepare(ctx context.Context) (protocol.Root, []byte, error) {
	for _, profile := range c.profiles() {
		if c.Local.Domain != profile.domain {
			continue
		}
		if actor, err := c.wallet(ctx, profile.name); err == nil {
			if err := c.checkRestoredActor(ctx, profile, actor); err != nil {
				return protocol.Root{}, nil, err
			}
			continue
		} else if protocol.CodeOf(err) != protocol.PathInvalid {
			return protocol.Root{}, nil, err
		}
		// Losing the entire database also loses its bootstrap marker. Check the peer
		// before provisioning business identities. T is provisioned before Fabric.
		ready, err := c.Bootstrapped(ctx)
		if err != nil {
			return protocol.Root{}, nil, err
		}
		if ready {
			return protocol.Root{}, nil, fmt.Errorf("missing %s key, restore the domain wallet", profile.name)
		}
		if !c.Local.TrustRoot && c.Ledger != nil {
			_, err := c.Ledger.Read(ctx, "identity/"+c.actorDID(profile))
			if err == nil {
				return protocol.Root{}, nil, fmt.Errorf("missing registered %s key, restore the domain wallet", profile.name)
			}
			if protocol.CodeOf(err) != protocol.PathInvalid {
				return protocol.Root{}, nil, err
			}
		}
		manager := c.Managers[profile.name]
		if !manager.Valid() || c.Ports[profile.domain] == 0 {
			return protocol.Root{}, nil, fmt.Errorf("missing manager or HTTP port for %s", profile.name)
		}
		commitment, err := c.Local.Wallet.AccountCommitment(ctx, profile.domain, profile.name)
		if err != nil {
			return protocol.Root{}, nil, err
		}
		actor, err := newWalletActor(profile, manager, c.actorDID(profile), 1, commitment)
		if err != nil {
			return protocol.Root{}, nil, err
		}
		if _, err := keepMaterial(ctx, c.Local.Wallet, "actor/"+profile.name, actor); err != nil {
			return protocol.Root{}, nil, err
		}
	}
	if c.Local.Domain != "T" {
		c.renewals = &renewalHints{byActor: make(map[string]renewalHint)}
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
	if !protocol.ValidDigest(commitment) {
		return walletActor{}, protocol.Reject(protocol.InvalidSchema, profile.name)
	}
	identity := protocol.Identity{ApplicationKey: protocol.ApplicationKey{DID: did, KeyID: kid, KeyVersion: version,
		DocumentDigest: digest, PublicKey: public}, Domain: profile.domain, Role: profile.role, Manager: manager, AccountCommitment: commitment}
	return walletActor{identity, doc, private}, nil
}

func (c *Scene) actorDID(profile actorProfile) string {
	did := c.did(profile.domain)
	if profile.role != "issuer" && profile.role != "root" {
		did += ":subjects:" + profile.name
	}
	return did
}

func (c *Scene) did(domain string) string {
	return "did:web:127.0.0.1%3A" + strconv.Itoa(c.Ports[domain])
}

func (c *Scene) submit(ctx context.Context, name, method string, input any) error {
	actor, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	_, err = c.Ledger.Submit(ctx, actor.Identity.Manager, method, input)
	return err
}

func (c *Scene) ensure(ctx context.Context, key, actor, method string, input any) error {
	_, err := c.Ledger.Read(ctx, key)
	if err == nil {
		return nil
	}
	if protocol.CodeOf(err) != protocol.PathInvalid {
		return err
	}
	return c.submit(ctx, actor, method, input)
}

// bootstrapTrust registers domains, credentials and the bilateral identity link.
func (c *Scene) bootstrapTrust(ctx context.Context) error {
	if err := c.ensure(ctx, protocol.RootKey, "T", "Initialize", nil); err != nil {
		return err
	}
	window := c.credentialWindow()
	for _, domain := range []string{"A", "B", "C"} {
		issuer := "I" + domain
		registrar, err := c.publicIdentity(ctx, issuer)
		if err != nil {
			return err
		}
		record := protocol.Domain{ID: domain, DID: c.did(domain), Admin: registrar.Manager, Registrar: registrar.Manager}
		registration := protocol.RegisterDomainInput{Domain: record, RegistrarIdentity: registrar}
		if err := c.ensure(ctx, "domain/"+domain, "T", "RegisterDomain", registration); err != nil {
			return err
		}
		current, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
		if err != nil {
			return err
		}
		if current.Certification == "" {
			if err := c.Certify(ctx, domain, "domain-"+domain, window, []string{"domain", "role", "department"}); err != nil {
				return err
			}
		} else if err := c.finishCertificationDelivery(ctx, domain); err != nil {
			return err
		}
		if err := c.Peers.post(ctx, domain, "/bootstrap/identities", window, nil); err != nil {
			return err
		}
	}
	err := c.Peers.post(ctx, "A", "/bootstrap/association", window, nil)
	// A late bootstrap retry may renew credentials, never an expired bilateral link.
	// Procurement authority is independent of this historical association.
	if protocol.CodeOf(err) == protocol.GrantExpired {
		return nil
	}
	return err
}

func (c *Scene) bootstrapIdentities(ctx context.Context, domain string, window protocol.Window) error {
	// Bootstrap delivers every holder's presentation below. A previous attempt
	// may have published the credential before this wallet lost its public copy.
	if _, err := c.renewLocalCertification(ctx, window); err != nil {
		return err
	}
	issuer := "I" + domain
	for _, profile := range c.profiles() {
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
	for _, profile := range c.profiles() {
		if profile.domain != domain || profile.role == "issuer" {
			continue
		}
		if err := c.IssueIdentity(ctx, profile.name, window); err != nil {
			return err
		}
	}
	owner := map[string]string{"A": "A0", "C": "C0"}[domain]
	if owner == "" {
		return nil
	}
	record, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return err
	}
	if _, found := record.Authorities[PurchaseScope]; found {
		return nil
	}
	wallet, err := c.wallet(ctx, owner)
	if err != nil {
		return err
	}
	return c.setDomainAuthority(ctx, record, wallet.Identity.DID)
}

// publicIdentity returns only the committed or locally provisioned public descriptor.
func (c *Scene) publicIdentity(ctx context.Context, name string) (protocol.Identity, error) {
	p, ok := c.actorProfileOf(name)
	if !ok {
		return protocol.Identity{}, protocol.Reject(protocol.InvalidSchema, name)
	}
	if c.Local.Domain == p.domain {
		w, err := c.wallet(ctx, name)
		return w.Identity, err
	}
	if p.role == "issuer" {
		var identity protocol.Identity
		err := c.Peers.get(ctx, p.domain, "/bootstrap/registrar", &identity)
		return identity, err
	}
	return getLedger[protocol.Identity](ctx, c, "identity/"+c.actorDID(p))
}

// Certify publishes a new T certification and distributes the public signed
// material to the three domains after committing its digest on-chain.
func (c *Scene) Certify(ctx context.Context, domain, id string, window protocol.Window, claims []string) error {
	return c.certify(ctx, certRequest{Domain: domain, ID: id, Window: window, Claims: claims})
}

// A renewal cannot silently authorize a key rotated after the local scan or
// replace a newer certification with the permissions of its predecessor.
func (c *Scene) certify(ctx context.Context, in certRequest) error {
	if c.Local.Domain != "T" {
		return c.Peers.post(ctx, "T", "/scene/certification", in, nil)
	}
	domain, id, window, claims := in.Domain, in.ID, in.Window, in.Claims
	root, err := c.wallet(ctx, "T")
	if err != nil {
		return err
	}
	issuer, err := c.publicIdentity(ctx, "I"+domain)
	if err != nil {
		return err
	}
	current, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return err
	}
	if in.IssuerVersion != 0 && (issuer.KeyVersion != in.IssuerVersion || (current.Certification != in.PreviousID && current.Certification != id)) {
		return protocol.Reject(protocol.StateConflict, id)
	}
	public, err := protocol.ParsePublicKey(root.Identity.PublicKey)
	if err != nil {
		return err
	}
	// A refreshed validity window cannot change the authority of a saved draft.
	expected := slices.Sorted(slices.Values(claims))
	checkScope := func(token string) (int64, error) {
		signed, err := protocol.VerifyCertification(token, root.Identity.ApplicationKey, public, nil)
		if err != nil {
			return 0, err
		}
		scope, ok := signed.Scope(issuer.DID, issuer.KeyVersion)
		slices.Sort(scope.Claims)
		if !ok || signed.Domain != domain || signed.ID != id || len(signed.Scopes) != 1 || !slices.Equal(scope.Claims, expected) {
			return 0, protocol.Reject(protocol.StateConflict, id)
		}
		return signed.Expires, nil
	}
	token, err := signingDraft(ctx, c, "certification/"+id, func(token string) string { return token }, checkScope, func() (string, error) {
		key, err := root.privateKey()
		if err != nil {
			return "", err
		}
		return protocol.SignCertification(key, root.Identity.KeyID, protocol.CertificationClaims{
			ID: id, Issuer: root.Identity.DID, Domain: domain, Window: window,
			Scopes: []protocol.IssuerScope{{Issuer: issuer.DID, KeyVersion: issuer.KeyVersion, Claims: claims}},
		})
	})
	if err != nil {
		return err
	}
	// Concurrent requests can receive the winning draft from another caller.
	if _, err := checkScope(token); err != nil {
		return err
	}
	if err := c.ensure(ctx, "certification/"+id, "T", "CertifyDomain", protocol.CertifyDomainInput{
		Domain: domain, Token: token, ExpectedRevision: current.Revision,
	}); err != nil {
		return err
	}
	return c.deliverCertification(ctx, id)
}

func credentialID(identity protocol.Identity, issuerVersion uint64) string {
	id := identity.DID + "-" + strconv.FormatUint(identity.KeyVersion, 10)
	// Issuer version one keeps the IDs already stored by existing instances.
	if issuerVersion > 1 {
		id += "-issuer-" + strconv.FormatUint(issuerVersion, 10)
	}
	return id
}

// A published ID or renewal link locates a record. Even an active record
// can still refer to a previous holder or issuer key after rotation.
func (c *Scene) credentialAnchor(ctx context.Context, id string, holder, issuer protocol.Identity) (protocol.Credential, error) {
	anchor, err := getLedger[protocol.Credential](ctx, c, "credential/"+id)
	if err != nil {
		return protocol.Credential{}, err
	}
	if anchor.ID != id || anchor.Subject != holder.DID || anchor.Issuer != issuer.DID {
		return protocol.Credential{}, protocol.Reject(protocol.PathInvalid, id)
	}
	if anchor.SubjectVersion != holder.KeyVersion || anchor.IssuerVersion != issuer.KeyVersion {
		return protocol.Credential{}, protocol.Reject(protocol.KeyVersionStale, id)
	}
	return anchor, nil
}

// Only the issuing wallet has a publication pointer. A dangling pointer
// must fail even if the base credential is still readable.
func (c *Scene) credentialSlot(ctx context.Context, holder, issuer protocol.Identity, published string) (string, protocol.Credential, error) {
	return c.followCredentials(ctx, holder, issuer, published, nil)
}

// Follow expired anchors even if later revoked. A nonempty start must exist.
// Keep the last verified renewal ID for probes interrupted by a read failure.
func (c *Scene) followCredentials(ctx context.Context, holder, issuer protocol.Identity, start string, last *string) (string, protocol.Credential, error) {
	base := credentialID(holder, issuer.KeyVersion)
	id := start
	if id == "" {
		id = base
	}
	var previous protocol.Credential
	now := c.now().Unix()
	for {
		anchor, err := c.credentialAnchor(ctx, id, holder, issuer)
		if missingAnchor(err, "credential/"+id) {
			if id == start {
				return "", protocol.Credential{}, err
			}
			// An inactive last record is terminal, never a slot to issue into.
			if previous.ID != "" && previous.Status != protocol.Active {
				return previous.ID, previous, nil
			}
			return id, protocol.Credential{}, nil
		}
		if err != nil {
			return "", protocol.Credential{}, err
		}
		if anchor.Expires <= previous.Expires {
			return "", protocol.Credential{}, protocol.Reject(protocol.StateConflict, id)
		}
		if last != nil && id != base {
			*last = id
		}
		if anchor.Expires > now {
			return id, anchor, nil
		}
		previous = anchor
		id = fmt.Sprintf("%s-renew-%d", base, anchor.Expires)
	}
}

func (c *Scene) credentialWindow() protocol.Window {
	now := c.now()
	return protocol.Window{NotBefore: now.Unix() - 5, Expires: now.Add(24 * time.Hour).Unix()}
}

// ReissueIdentity renews a holder credential or restores a rotated issuer's domain.
// Issuer recovery republishes the current certification before reissuing local holder credentials.
func (c *Scene) ReissueIdentity(ctx context.Context, name string) error {
	profile, ok := c.actorProfileOf(name)
	if !ok || profile.role == "root" {
		return protocol.Reject(protocol.InvalidSchema, name)
	}
	if c.Local.Domain != profile.domain {
		return c.Peers.post(ctx, profile.domain, "/scene/reissue", name, nil)
	}
	window := c.credentialWindow()
	if profile.role != "issuer" {
		return c.IssueIdentity(ctx, name, window)
	}
	issuer, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	// Each explicit attempt owns its acknowledgement. An older attempt
	// cannot acknowledge a newer batch, even under the same issuer key.
	progress := reissueKey(issuer.Identity)
	previous, err := keepMaterial(ctx, c.Local.Wallet, progress, reissueBatch(""))
	if err != nil {
		return err
	}
	batch := protocol.GenerateNonce()
	if err := c.replacePointer(ctx, progress, string(previous), batch); err != nil {
		return err
	}
	if err := c.recertifyIssuer(ctx, profile, issuer.Identity.KeyVersion, window); err != nil {
		return err
	}
	if err := c.scanCredentials(ctx, issuer.Identity, reissueCredentials, window); err != nil {
		return err
	}
	return c.replacePointer(ctx, progress, batch, "")
}

func reissueKey(issuer protocol.Identity) string {
	return "reissued/" + issuer.KeyID
}

// Only an explicit empty string acknowledges completion. In particular,
// JSON null must not silently decode to the same value.
type reissueBatch string

func (b *reissueBatch) UnmarshalJSON(raw []byte) error {
	var id *string
	if err := protocol.Decode(raw, &id); err != nil || id == nil || *id != "" && protocol.ValidateNonce(*id) != nil {
		return protocol.Reject(protocol.InvalidSchema, "")
	}
	*b = reissueBatch(*id)
	return nil
}

func (c *Scene) recertifyIssuer(ctx context.Context, profile actorProfile, version uint64, window protocol.Window) error {
	domain, err := getLedger[protocol.Domain](ctx, c, "domain/"+profile.domain)
	if err != nil {
		return err
	}
	cert, err := getLedger[protocol.Certification](ctx, c, "certification/"+domain.Certification)
	if err != nil {
		return err
	}
	if domain.Status != protocol.Active || cert.Status != protocol.Active {
		return protocol.Reject(protocol.DomainInactive, profile.domain)
	}
	did := c.actorDID(profile)
	for _, scope := range cert.Scopes {
		if scope.Issuer != did {
			continue
		}
		in := certRequest{Domain: profile.domain, IssuerVersion: version, PreviousID: cert.ID, ID: cert.ID, Window: cert.Window, Claims: scope.Claims}
		if scope.KeyVersion != version || !cert.Window.Current(c.now().Unix()) {
			in.ID = fmt.Sprintf("domain-%s-issuer-%d-%s", profile.domain, version, protocol.DigestBytes([]byte(cert.ID))[:16])
			in.Window = window
		}
		return c.certify(ctx, in)
	}
	return protocol.Reject(protocol.IssuerScopeInvalid, did)
}

// credentialFor selects the last published credential without changing older grant bindings.
func (c *Scene) credentialFor(ctx context.Context, name string) (string, error) {
	profile, ok := c.actorProfileOf(name)
	if !ok {
		return "", protocol.Reject(protocol.InvalidSchema, name)
	}
	if c.Local.Domain != profile.domain {
		var id string
		err := c.Peers.get(ctx, profile.domain, "/scene/credential/"+name, &id)
		return id, err
	}
	_, id, err := c.localCredential(ctx, profile)
	return id, err
}

// Return the same wallet key that selected the credential. A wallet restore
// between independent reads could otherwise bind a new credential to an old signature.
func (c *Scene) localCredential(ctx context.Context, profile actorProfile) (walletActor, string, error) {
	holder, err := c.registeredLocalActor(ctx, profile)
	if err != nil {
		return walletActor{}, "", err
	}
	registrar, _ := c.actorProfileOf("I" + profile.domain)
	issuer, err := c.registeredLocalActor(ctx, registrar)
	if err != nil {
		return walletActor{}, "", err
	}
	base := credentialID(holder.Identity, issuer.Identity.KeyVersion)
	id, err := c.currentCredential(ctx, base)
	if err != nil {
		return walletActor{}, "", err
	}
	if id == "" {
		return walletActor{}, "", protocol.Reject(protocol.PathInvalid, "current-credential/"+base)
	}
	anchor, err := c.credentialAnchor(ctx, id, holder.Identity, issuer.Identity)
	if err != nil {
		return walletActor{}, "", err
	}
	if anchor.Status != protocol.Active {
		return walletActor{}, "", protocol.Reject(protocol.Unauthorized, id)
	}
	if !anchor.Window.Current(c.now().Unix()) {
		return walletActor{}, "", protocol.Reject(protocol.GrantExpired, id)
	}
	return holder, id, nil
}

// A missing pointer means no credential has completed delivery for this key pair.
func (c *Scene) currentCredential(ctx context.Context, base string) (string, error) {
	key := "current-credential/" + base
	id, err := loadMaterial[string](ctx, c.Local.Wallet, key)
	if missingAnchor(err, key) {
		return "", nil
	}
	if err == nil && !protocol.ValidRecordID(id) {
		return "", protocol.Reject(protocol.InvalidSchema, key)
	}
	return id, err
}

// replacePointer changes only the version observed before delivery.
func (c *Scene) replacePointer(ctx context.Context, key, prior, next string) error {
	expected, err := protocol.MarshalCanonical(prior)
	if err != nil {
		return err
	}
	replacement, err := protocol.MarshalCanonical(next)
	if err != nil {
		return err
	}
	return c.Local.Wallet.ReplaceMaterial(ctx, key, expected, replacement)
}

func (c *Scene) IssueIdentity(ctx context.Context, name string, window protocol.Window) error {
	p, ok := c.actorProfileOf(name)
	if !ok {
		return protocol.Reject(protocol.InvalidSchema, name)
	}
	if c.Local.Domain != p.domain {
		return c.Peers.post(ctx, p.domain, "/scene/credential", credentialRequest{name, window}, nil)
	}
	return c.issueLocal(ctx, name, window, "")
}

func (c *Scene) issueLocal(ctx context.Context, name string, window protocol.Window, expectedBase string) error {
	holder, err := c.wallet(ctx, name)
	if err != nil {
		return err
	}
	identity := holder.Identity
	issuer, err := c.wallet(ctx, "I"+identity.Domain)
	if err != nil {
		return err
	}
	base := credentialID(identity, issuer.Identity.KeyVersion)
	if expectedBase != "" && base != expectedBase {
		return protocol.Reject(protocol.StateConflict, name)
	}
	published, err := c.currentCredential(ctx, base)
	if err != nil {
		return err
	}
	id, anchor, err := c.credentialSlot(ctx, identity, issuer.Identity, published)
	if err != nil {
		return err
	}
	if anchor.ID != "" && anchor.Status != protocol.Active {
		return protocol.Reject(protocol.Unauthorized, id)
	}
	public, err := protocol.ParsePublicKey(issuer.Identity.PublicKey)
	if err != nil {
		return err
	}
	scope := protocol.IssuerScope{Issuer: issuer.Identity.DID, KeyVersion: issuer.Identity.KeyVersion, Claims: []string{"domain", "role"}}
	material, err := signingDraft(ctx, c, "credential/"+id, func(draft protocol.IdentityMaterial) string { return draft.IssuerJWT }, func(draft protocol.IdentityMaterial) (int64, error) {
		presented, err := draft.Present("domain", "role")
		if err != nil {
			return 0, err
		}
		verified, err := protocol.VerifyIdentity(presented, issuer.Identity.ApplicationKey, public, scope, nil)
		return verified.Claims.Expires, err
	}, func() (protocol.IdentityMaterial, error) {
		// A fresh signature cannot reproduce a committed credential's digest.
		if anchor.ID != "" {
			return protocol.IdentityMaterial{}, protocol.Reject(protocol.PathInvalid, "credential/"+id)
		}
		pub, err := protocol.ParsePublicKey(identity.PublicKey)
		if err != nil {
			return protocol.IdentityMaterial{}, err
		}
		jwk, err := protocol.JWK(pub)
		if err != nil {
			return protocol.IdentityMaterial{}, err
		}
		key, err := issuer.privateKey()
		if err != nil {
			return protocol.IdentityMaterial{}, err
		}
		return protocol.SignIdentity(key, issuer.Identity.KeyID, protocol.IdentityClaims{
			ID: id, Issuer: issuer.Identity.DID, Subject: identity.DID, SubjectVersion: identity.KeyVersion,
			IssuerVersion: issuer.Identity.KeyVersion, Window: window, Confirmation: protocol.Confirmation{JWK: jwk},
		}, map[string]string{"domain": identity.Domain, "role": identity.Role, "department": "procurement"})
	})
	if err != nil {
		return err
	}
	// Remote wallets receive only the mandatory presentation of ancestors.
	presented, err := material.Present("domain", "role")
	if err != nil {
		return err
	}
	verified, err := protocol.VerifyIdentity(presented, issuer.Identity.ApplicationKey, public, scope, nil)
	if err != nil {
		return err
	}
	if err := c.ensure(ctx, "credential/"+id, "I"+identity.Domain, "RegisterCredential", protocol.Credential{
		ID: id, Subject: identity.DID, Issuer: issuer.Identity.DID, SubjectVersion: identity.KeyVersion,
		IssuerVersion: issuer.Identity.KeyVersion, Digest: protocol.DigestBytes([]byte(material.IssuerJWT)), Window: verified.Claims.Window,
	}); err != nil {
		return err
	}
	if err := c.publish(ctx, "presentation", id, presented); err != nil {
		return err
	}
	if id == published {
		return nil
	}
	key := "current-credential/" + base
	if published != "" {
		return c.replacePointer(ctx, key, published, id)
	}
	kept, err := keepMaterial(ctx, c.Local.Wallet, key, id)
	if err == nil && kept != id {
		return protocol.Reject(protocol.StateConflict, key)
	}
	return err
}

func (c *Scene) WalletView(ctx context.Context, name string) (WalletView, error) {
	profile, ok := c.actorProfileOf(name)
	if !ok {
		return WalletView{}, protocol.Reject(protocol.InvalidSchema, name)
	}
	return WalletView{Actor: name, DID: c.actorDID(profile), Role: profile.role}, nil
}

func (c *Scene) DIDDocument(ctx context.Context, domain, path string) ([]byte, error) {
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

// SetDomainStatus submits the trust root's domain status update at the current revision.
func (c *Scene) SetDomainStatus(ctx context.Context, domain, status string) error {
	if c.Local.Domain != "T" {
		return c.Peers.post(ctx, "T", "/scene/domain-status", statusChange{domain, status}, nil)
	}
	current, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return err
	}
	return c.submit(ctx, "T", "SetDomainStatus", protocol.StatusInput{
		Mutation: protocol.Mutation{ID: domain, ExpectedRevision: current.Revision}, Status: status,
	})
}

// SetDomainAuthority sets the procurement authority through its domain registrar.
// An empty actor withdraws the binding without changing the domain's status.
func (c *Scene) SetDomainAuthority(ctx context.Context, domain, actor string) error {
	if actor != "" {
		profile, ok := c.actorProfileOf(actor)
		if !ok || profile.domain != domain {
			return protocol.Reject(protocol.Unauthorized, actor)
		}
	}
	if c.Local.Domain != domain {
		return c.Peers.post(ctx, domain, "/scene/authority", actor, nil)
	}
	record, err := getLedger[protocol.Domain](ctx, c, "domain/"+domain)
	if err != nil {
		return err
	}
	if actor == "" {
		return c.setDomainAuthority(ctx, record, "")
	}
	subject, err := c.publicIdentity(ctx, actor)
	if err != nil {
		return err
	}
	return c.setDomainAuthority(ctx, record, subject.DID)
}

func (c *Scene) setDomainAuthority(ctx context.Context, domain protocol.Domain, did string) error {
	return c.submit(ctx, "I"+domain.ID, "SetDomainAuthority", protocol.AuthorityInput{
		Mutation: protocol.Mutation{ID: domain.ID, ExpectedRevision: domain.Revision}, Scope: PurchaseScope, Subject: did,
	})
}

// Associate requires each domain registrar to submit the same association digest.
func (c *Scene) Associate(ctx context.Context, source, target string, window protocol.Window) error {
	left, err := c.publicIdentity(ctx, source)
	if err != nil {
		return err
	}
	right, err := c.publicIdentity(ctx, target)
	if err != nil {
		return err
	}
	id := fmt.Sprintf("link-%s-%d-%s-%d", source, left.KeyVersion, target, right.KeyVersion)
	link, err := getLedger[protocol.IdentityLink](ctx, c, "link/"+id)
	if protocol.CodeOf(err) == protocol.PathInvalid {
		link = protocol.IdentityLink{ID: id, Source: left.DID, SourceVersion: left.KeyVersion,
			SourceCommitment: left.AccountCommitment, Target: right.DID, TargetVersion: right.KeyVersion,
			TargetCommitment: right.AccountCommitment, Window: window}
		link.ProposalDigest, err = link.Digest()
		if err != nil {
			return err
		}
		if err := c.submit(ctx, "I"+left.Domain, "ProposeIdentityLink", link); err != nil {
			return err
		}
		link.State = protocol.State{Status: protocol.Pending, Revision: 1}
	} else if err != nil {
		return err
	}
	if !link.Window.Current(c.now().Unix()) {
		return protocol.Reject(protocol.GrantExpired, id)
	}
	switch link.Status {
	case protocol.Active:
		return nil
	case protocol.Pending:
	default:
		return protocol.Reject(protocol.StateConflict, id)
	}
	approval := protocol.LinkApproval{
		Mutation: protocol.Mutation{ID: id, ExpectedRevision: link.Revision}, Digest: link.ProposalDigest,
	}
	return c.Peers.post(ctx, right.Domain, "/bootstrap/approval", approval, nil)
}
