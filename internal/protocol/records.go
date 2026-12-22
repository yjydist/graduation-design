package protocol

import (
	"encoding/json"
	"slices"
	"strings"
)

const (
	RegistryChanged = "RegistryChanged"
	RootKey         = "root"

	ResourcePreauth = "RESOURCE_PREAUTH"
	DomainAuthority = "DOMAIN_AUTHORITY"

	Active    = "ACTIVE"
	Pending   = "PENDING"
	Suspended = "SUSPENDED"
	Revoked   = "REVOKED"
	Cancelled = "CANCELLED"

	MaxDepth = 8
)

type Window struct {
	NotBefore int64 `json:"nbf"`
	Expires   int64 `json:"exp"`
}

func (w Window) Valid() bool            { return w.NotBefore > 0 && w.Expires > w.NotBefore }
func (w Window) Current(now int64) bool { return w.NotBefore <= now && now < w.Expires }
func (w Window) Within(parent Window) bool {
	return w.Valid() && w.NotBefore >= parent.NotBefore && w.Expires <= parent.Expires
}

type State struct {
	Status   string `json:"status"`
	Revision uint64 `json:"revision"`
}

type ApplicationKey struct {
	DID            string `json:"did"`
	KeyID          string `json:"appKeyId"`
	KeyVersion     uint64 `json:"appKeyVersion"`
	DocumentDigest string `json:"didDocumentDigest"`
	PublicKey      string `json:"appPublicKey"`
}

func (k ApplicationKey) Valid() bool {
	_, didErr := DIDWebURL(k.DID)
	_, keyErr := ParsePublicKey(k.PublicKey)
	fragment, ok := strings.CutPrefix(k.KeyID, k.DID+"#")
	return didErr == nil && keyErr == nil && ok && fragment != "" &&
		!strings.ContainsAny(fragment, "#/?") && k.KeyVersion > 0 && ValidDigest(k.DocumentDigest)
}

// Management binds a principal to its issuing organization, independently of the ledger.
type Management struct {
	Organization  string `json:"organization"`
	SubjectDigest string `json:"subjectDigest"`
}

func (m Management) Valid() bool {
	return ValidRecordID(m.Organization) && ValidDigest(m.SubjectDigest)
}

type Root struct {
	ApplicationKey
	Manager Management `json:"manager"`
	Modes   []string   `json:"modes"`
}

// RegisterDomainInput binds the first registrar to its domain atomically.
type RegisterDomainInput struct {
	Domain            Domain   `json:"domain"`
	RegistrarIdentity Identity `json:"registrarIdentity"`
}

type Domain struct {
	ID            string            `json:"id"`
	DID           string            `json:"did"`
	Admin         Management        `json:"admin"`
	Registrar     Management        `json:"registrar"`
	Certification string            `json:"certificationId"`
	Authorities   map[string]string `json:"authorities,omitempty"`
	State
}

type Identity struct {
	ApplicationKey
	Domain            string     `json:"domain"`
	Role              string     `json:"role"`
	Manager           Management `json:"manager"`
	AccountCommitment string     `json:"accountCommitment"`
	State
}

type IssuerScope struct {
	Issuer     string   `json:"issuer"`
	KeyVersion uint64   `json:"keyVersion"`
	Claims     []string `json:"claims"`
}

type CertificationClaims struct {
	ID     string `json:"id"`
	Issuer string `json:"iss"`
	Domain string `json:"sub"`
	Window
	Scopes []IssuerScope `json:"scopes"`
}

type Certification struct {
	CertificationClaims
	Digest string `json:"digest"`
	State
}

type Credential struct {
	ID             string `json:"id"`
	Subject        string `json:"subject"`
	Issuer         string `json:"issuer"`
	SubjectVersion uint64 `json:"subjectVersion"`
	IssuerVersion  uint64 `json:"issuerVersion"`
	Digest         string `json:"digest"`
	Window
	State
}

// Task is the registered task specification. Revision and status do not contribute to its digest.
type Task struct {
	ID              string `json:"id"`
	Mode            string `json:"mode"`
	PrincipalDomain string `json:"principalDomain"`
	Delegate        string `json:"delegate"`
	ResourceDomain  string `json:"resourceDomain"`
	ResourceOwner   string `json:"resourceOwner"`
	AuthorityScope  string `json:"authorityScope"`
	Rights          Rights `json:"rights"`
	Window
	State
}

func (t Task) Digest() (string, error) {
	t.State = State{}
	return Digest(t)
}

// Root rules are pure functions of registered facts. Their order is part of
// the initial ledger record. A new rule must also be enabled by that record.
var rootRules = [...]struct {
	mode   string
	issuer func(Task, Domain) string
}{
	{ResourcePreauth, func(t Task, _ Domain) string { return t.ResourceOwner }},
	{DomainAuthority, func(t Task, principal Domain) string { return principal.Authorities[t.AuthorityScope] }},
}

// RootModes returns a fresh, deterministic list for channel initialization.
func RootModes() []string {
	modes := make([]string, len(rootRules))
	for i, rule := range rootRules {
		modes[i] = rule.mode
	}
	return modes
}

// RootIssuer selects the signing DID. An empty result never authorizes a grant.
func (t Task) RootIssuer(principal Domain) string {
	for _, rule := range rootRules {
		if t.Mode == rule.mode {
			return rule.issuer(t, principal)
		}
	}
	return ""
}

// AuthorizedIssuer checks both the channel's rules and the current resource owner.
func (r Root) AuthorizedIssuer(t Task, principal, resource Domain) string {
	if !slices.Contains(r.Modes, t.Mode) || t.ResourceOwner == "" ||
		resource.Authorities[t.AuthorityScope] != t.ResourceOwner {
		return ""
	}
	return t.RootIssuer(principal)
}

type GrantClaims struct {
	ID                string `json:"id"`
	Issuer            string `json:"iss"`
	Subject           string `json:"sub"`
	IssuerCredential  string `json:"issuerCredential"`
	SubjectCredential string `json:"subjectCredential"`
	TaskID            string `json:"taskId"`
	TaskDigest        string `json:"taskDigest"`
	ParentID          string `json:"parentId,omitempty"`
	ParentDigest      string `json:"parentDigest,omitempty"`
	Depth             int    `json:"remainingDepth"`
	Rights            Rights `json:"rights"`
	Window
}

type Grant struct {
	GrantClaims
	Digest string `json:"digest"`
	State
}

type IdentityLink struct {
	ID               string `json:"id"`
	Source           string `json:"source"`
	SourceVersion    uint64 `json:"sourceVersion"`
	SourceCommitment string `json:"sourceCommitment"`
	Target           string `json:"target"`
	TargetVersion    uint64 `json:"targetVersion"`
	TargetCommitment string `json:"targetCommitment"`
	Window
	ProposalDigest string `json:"proposalDigest"`
	State
}

func (l IdentityLink) Digest() (string, error) {
	l.State, l.ProposalDigest = State{}, ""
	return Digest(l)
}

type Mutation struct {
	ID               string `json:"id"`
	ExpectedRevision uint64 `json:"expectedRevision"`
}

// VerifiedChainSnapshot carries only objects used by the selected authorization path.
type VerifiedChainSnapshot struct {
	Root           Root                     `json:"root"`
	Task           Task                     `json:"task"`
	Grants         []Grant                  `json:"grants"`
	Identities     map[string]Identity      `json:"identities"`
	Domains        map[string]Domain        `json:"domains"`
	Certifications map[string]Certification `json:"certifications"`
	Credentials    map[string]Credential    `json:"credentials"`
	ValidFrom      int64                    `json:"validFrom"`
	ValidUntil     int64                    `json:"validUntil"`
}

type RegistryEvent struct {
	Changes []RegistryChange `json:"changes"`
}

type RegistryChange struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Status string `json:"status"`
}

// HistoryPage contains one chronological segment. Prepend the result of
// querying Before to visit earlier transactions, even at identical timestamps.
type HistoryPage struct {
	Entries []HistoryEntry `json:"entries"`
	Before  string         `json:"before,omitempty"`
}

type HistoryEntry struct {
	TxID    string          `json:"txId"`
	Unix    int64           `json:"unix"`
	Value   json.RawMessage `json:"value,omitempty"`
	Deleted bool            `json:"deleted"`
}
