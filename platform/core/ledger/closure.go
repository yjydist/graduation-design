package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"grad/protocol"
	"grad/protocol/registry"
)

// StateReader provides consistent read-only access to persisted registry records
// at a single fixed height or revision (such as a PostgreSQL REPEATABLE READ
// Fabric view transaction or a centralized primary-database snapshot).
//
// Implementations MUST:
//   - Return ErrRecordNotFound (direct or wrapped) when a requested key is absent.
//   - Propagate any database, I/O, or decoding failure immediately without swallowing it.
type StateReader interface {
	// ReadRecord returns the serialized JSON payload for key, or ErrRecordNotFound if absent.
	ReadRecord(key string) ([]byte, error)
	// ListPrefix returns all non-deleted raw JSON payloads whose keys begin with prefix.
	// Deleted tombstones may be omitted or returned with empty byte slices.
	ListPrefix(prefix string) (map[string][]byte, error)
}

// ClosureOptions configures AssembleDependencyClosure across online Fabric views,
// raw/historical snapshots, and centralized primary-database state sources.
type ClosureOptions struct {
	DeploymentID  string
	Root          registry.RootRecord
	ResourceOwner string
	Height        uint64
	Now           time.Time
	IncludeLinks  bool
	// AfterRoot is an optional deterministic concurrency test hook invoked after reading
	// the root grant and before re-reading the leaf grant and remaining dependencies.
	AfterRoot func() error
}

// DependencyClosure is the unified output of AssembleDependencyClosure containing
// the protocol SnapshotView, ordered leaf-to-root grant records, and raw JSON bytes
// keyed by canonical ledger keys.
type DependencyClosure struct {
	Snapshot      *protocol.SnapshotView
	OrderedGrants []registry.Grant
	Records       map[string]json.RawMessage
}

// AssembleDependencyClosure builds the complete, verified registry dependency closure
// for leafGrantID (or all registered domains and certifications when leafGrantID is empty)
// using a single shared implementation for Fabric online views, historical views, raw
// snapshots, and centralized state sources.
//
// Invariants enforced identically across all state backends:
//   - Fails closed on every missing required record, JSON corruption, or StateReader error.
//   - Enforces registry.MaxGrantDepth (32), cycle detection, deploymentId binding, task/root
//     binding, parentDigest continuity, credential subject matching, and BM purchasingAuthority
//     consistency.
//   - Never hardcodes domain names (such as "A"/"C") or subject DIDs (such as a PA DID).
//   - Dynamically loads purchasingAuthority identities for loaded domains and, when
//     IncludeLinks is true, loads all link/* records and their referenced domains,
//     certifications, and identities fail-closed.
func AssembleDependencyClosure(reader StateReader, leafGrantID string, opts ClosureOptions) (*DependencyClosure, error) {
	if reader == nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "state reader is nil", ErrUnavailable)
	}
	if opts.DeploymentID == "" {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "deployment ID is required", ErrUnavailable)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	a := &closureAssembler{
		reader:  reader,
		opts:    opts,
		records: make(map[string]json.RawMessage),
		snap: &protocol.SnapshotView{
			Height:              opts.Height,
			Now:                 now.UTC(),
			ClockError:          registry.ClockError,
			ExactIntervalBounds: true,
			DeploymentID:        opts.DeploymentID,
			Root:                opts.Root,
			ResourceOwner:       opts.ResourceOwner,
			Domains:             make(map[string]registry.Domain),
			Certifications:      make(map[string]registry.Certification),
			Identities:          make(map[string]registry.Identity),
			Credentials:         make(map[string]registry.Credential),
			Tasks:               make(map[string]registry.Task),
			Grants:              make(map[string]registry.Grant),
			Links:               make(map[string]registry.IdentityLink),
		},
	}

	if leafGrantID == "" {
		if err := a.assembleAllDomains(); err != nil {
			return nil, err
		}
	} else {
		if err := a.assembleGrantClosure(leafGrantID); err != nil {
			return nil, err
		}
	}

	if err := a.loadDomainAuthorities(); err != nil {
		return nil, err
	}
	if opts.IncludeLinks {
		if err := a.loadIdentityLinks(); err != nil {
			return nil, err
		}
	}

	return &DependencyClosure{
		Snapshot:      a.snap,
		OrderedGrants: a.orderedGrants,
		Records:       a.records,
	}, nil
}

type closureAssembler struct {
	reader        StateReader
	opts          ClosureOptions
	records       map[string]json.RawMessage
	orderedGrants []registry.Grant
	snap          *protocol.SnapshotView
}

func readClosureRecord[T any](a *closureAssembler, key string) (T, error) {
	var zero T
	raw, exists := a.records[key]
	if !exists {
		loaded, err := a.reader.ReadRecord(key)
		if errors.Is(err, ErrRecordNotFound) || (err == nil && len(loaded) == 0) {
			return zero, registry.NewErrorWithAliases(
				protocol.ErrCodeStateUnavailable,
				fmt.Sprintf("missing dependency %s", key),
				registry.ErrCodeMissingDependency,
			)
		}
		if err != nil {
			return zero, registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("read %s", key), err)
		}
		raw = json.RawMessage(loaded)
		a.records[key] = raw
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		return zero, registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("decode %s", key), err)
	}
	return value, nil
}

func readOptionalClosureRecord[T any](a *closureAssembler, key string) (T, bool, error) {
	var zero T
	raw, exists := a.records[key]
	if !exists {
		loaded, err := a.reader.ReadRecord(key)
		if errors.Is(err, ErrRecordNotFound) || (err == nil && len(loaded) == 0) {
			return zero, false, nil
		}
		if err != nil {
			return zero, false, registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("read %s", key), err)
		}
		raw = json.RawMessage(loaded)
		a.records[key] = raw
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		return zero, false, registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("decode %s", key), err)
	}
	return value, true, nil
}

func (a *closureAssembler) assembleAllDomains() error {
	rawDomains, err := a.reader.ListPrefix(registry.KeyKindDomain + "/")
	if err != nil {
		return registry.WrapError(protocol.ErrCodeStateUnavailable, "list domains", err)
	}
	keys := make([]string, 0, len(rawDomains))
	for k := range rawDomains {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, key := range keys {
		raw := rawDomains[key]
		if len(raw) == 0 {
			continue
		}
		var dom registry.Domain
		if err := json.Unmarshal(raw, &dom); err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("decode %s", key), err)
		}
		if dom.ID == "" {
			return registry.NewError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("domain record %s missing id", key))
		}
		a.records[key] = json.RawMessage(raw)
		a.snap.Domains[dom.ID] = dom
		if dom.Certification != "" {
			if err := a.loadCertification(dom.Certification); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *closureAssembler) assembleGrantClosure(leafID string) error {
	leafKey := registry.Key(registry.KeyKindGrant, leafID)
	leaf, err := readClosureRecord[registry.Grant](a, leafKey)
	if err != nil {
		return err
	}
	rootKey := registry.Key(registry.KeyKindGrant, leaf.Root)
	root, err := readClosureRecord[registry.Grant](a, rootKey)
	if err != nil {
		return err
	}
	if a.opts.AfterRoot != nil {
		// Re-read leaf after the test hook to verify REPEATABLE READ isolation.
		delete(a.records, leafKey)
		if err := a.opts.AfterRoot(); err != nil {
			return err
		}
		leaf, err = readClosureRecord[registry.Grant](a, leafKey)
		if err != nil {
			return err
		}
	}
	if root.Parent != "" || root.ID != leaf.Root {
		return registry.NewErrorWithAliases(
			protocol.ErrCodeGrantChainInvalid,
			"invalid root grant reference",
			registry.ErrCodeInvalidState,
		)
	}
	switch root.Mode {
	case registry.BM:
		dom, err := a.loadDomain(root.Domain)
		if err != nil {
			return err
		}
		if dom.Status != registry.Active || dom.PurchasingAuthority == "" || root.Issuer != dom.PurchasingAuthority {
			return registry.NewErrorWithAliases(
				protocol.ErrCodeGrantChainInvalid,
				fmt.Sprintf("root issuer %s does not match active purchasingAuthority %q of domain %s", root.Issuer, dom.PurchasingAuthority, dom.ID),
				registry.ErrCodeInvalidState,
				registry.ErrCodePurchasingAuthorityInvalid,
			)
		}
	case registry.RP:
		// RP root authority binding is validated against SnapshotView.ResourceOwner and service DID.
	default:
		return registry.NewErrorWithAliases(
			protocol.ErrCodeGrantChainInvalid,
			fmt.Sprintf("unsupported authorizationMode %q", root.Mode),
			registry.ErrCodeInvalidState,
		)
	}

	seen := make(map[string]bool)
	for g, hops := leaf, 0; ; hops++ {
		if hops > registry.MaxGrantDepth || seen[g.ID] || g.Root != root.ID || g.Task != root.Task || g.DeploymentID != a.opts.DeploymentID {
			return registry.NewErrorWithAliases(
				protocol.ErrCodeGrantChainInvalid,
				"broken delegation path",
				registry.ErrCodeInvalidState,
			)
		}
		seen[g.ID] = true
		a.orderedGrants = append(a.orderedGrants, g)
		a.snap.Grants[g.ID] = g

		if err := a.loadCredentialClosure(g.IssuerCredential, g.Issuer); err != nil {
			return err
		}
		if err := a.loadCredentialClosure(g.GranteeCredential, g.Grantee); err != nil {
			return err
		}
		if g.Parent == "" {
			if g.ID != root.ID {
				return registry.NewErrorWithAliases(
					protocol.ErrCodeGrantChainInvalid,
					"delegation path did not reach its root",
					registry.ErrCodeInvalidState,
				)
			}
			break
		}
		parent, err := readClosureRecord[registry.Grant](a, registry.Key(registry.KeyKindGrant, g.Parent))
		if err != nil {
			return err
		}
		if parent.Digest == "" || parent.Digest != g.ParentDigest {
			return registry.NewErrorWithAliases(
				protocol.ErrCodeGrantChainInvalid,
				"parent grant digest mismatch",
				registry.ErrCodeInvalidState,
			)
		}
		g = parent
	}

	task, err := readClosureRecord[registry.Task](a, registry.Key(registry.KeyKindTask, root.Task))
	if err != nil {
		return err
	}
	a.snap.Tasks[task.ID] = task
	return a.loadCredentialClosure(task.CreatorCredential, task.Creator)
}

func (a *closureAssembler) loadCredentialClosure(credID, holder string) error {
	cred, err := readClosureRecord[registry.Credential](a, registry.Key(registry.KeyKindCredential, credID))
	if err != nil {
		return err
	}
	if cred.Subject != holder {
		return registry.NewErrorWithAliases(
			protocol.ErrCodeGrantChainInvalid,
			fmt.Sprintf("credential %s subject %q != holder %q", credID, cred.Subject, holder),
			registry.ErrCodeInvalidState,
		)
	}
	a.snap.Credentials[cred.ID] = cred

	for _, subject := range []string{holder, cred.Issuer} {
		id, err := a.loadIdentity(subject)
		if err != nil {
			return err
		}
		dom, err := a.loadDomain(id.Domain)
		if err != nil {
			return err
		}
		if _, err := a.loadIdentity(dom.DID); err != nil {
			return err
		}
		if err := a.loadCertification(dom.Certification); err != nil {
			return err
		}
	}
	return nil
}

func (a *closureAssembler) loadDomain(domainID string) (registry.Domain, error) {
	if dom, ok := a.snap.Domains[domainID]; ok {
		return dom, nil
	}
	dom, err := readClosureRecord[registry.Domain](a, registry.Key(registry.KeyKindDomain, domainID))
	if err != nil {
		return registry.Domain{}, err
	}
	a.snap.Domains[dom.ID] = dom
	return dom, nil
}

func (a *closureAssembler) loadCertification(certID string) error {
	if _, ok := a.snap.Certifications[certID]; ok {
		return nil
	}
	cert, err := readClosureRecord[registry.Certification](a, registry.Key(registry.KeyKindCertification, certID))
	if err != nil {
		return err
	}
	a.snap.Certifications[cert.ID] = cert
	return nil
}

func (a *closureAssembler) loadIdentity(subject string) (registry.Identity, error) {
	if id, ok := a.snap.Identities[subject]; ok {
		return id, nil
	}
	id, err := readClosureRecord[registry.Identity](a, registry.Key(registry.KeyKindIdentity, subject))
	if err != nil {
		return registry.Identity{}, err
	}
	a.snap.Identities[id.ID] = id
	return id, nil
}

func (a *closureAssembler) loadDomainAuthorities() error {
	domIDs := make([]string, 0, len(a.snap.Domains))
	for id := range a.snap.Domains {
		domIDs = append(domIDs, id)
	}
	slices.Sort(domIDs)
	for _, domID := range domIDs {
		dom := a.snap.Domains[domID]
		if dom.PurchasingAuthority == "" {
			continue
		}
		if _, ok := a.snap.Identities[dom.PurchasingAuthority]; ok {
			continue
		}
		pa, found, err := readOptionalClosureRecord[registry.Identity](a, registry.Key(registry.KeyKindIdentity, dom.PurchasingAuthority))
		if err != nil {
			return err
		}
		if found {
			a.snap.Identities[pa.ID] = pa
		}
	}
	return nil
}

func (a *closureAssembler) loadIdentityLinks() error {
	rawLinks, err := a.reader.ListPrefix(registry.KeyKindLink + "/")
	if err != nil {
		return registry.WrapError(protocol.ErrCodeStateUnavailable, "list identity links", err)
	}
	keys := make([]string, 0, len(rawLinks))
	for k := range rawLinks {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var links []registry.IdentityLink
	for _, key := range keys {
		raw := rawLinks[key]
		if len(raw) == 0 {
			continue
		}
		var link registry.IdentityLink
		if err := json.Unmarshal(raw, &link); err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("decode %s", key), err)
		}
		if link.ID == "" {
			return registry.NewError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("identity link %s missing id", key))
		}
		a.records[key] = json.RawMessage(raw)
		a.snap.Links[link.ID] = link
		links = append(links, link)
	}

	for _, link := range links {
		for _, domID := range []string{link.SourceDomain, link.TargetDomain} {
			if domID == "" {
				continue
			}
			dom, err := a.loadDomain(domID)
			if err != nil {
				return err
			}
			if dom.Certification != "" {
				if err := a.loadCertification(dom.Certification); err != nil {
					return err
				}
			}
			if dom.PurchasingAuthority != "" {
				if _, ok := a.snap.Identities[dom.PurchasingAuthority]; !ok {
					pa, found, err := readOptionalClosureRecord[registry.Identity](a, registry.Key(registry.KeyKindIdentity, dom.PurchasingAuthority))
					if err != nil {
						return err
					}
					if found {
						a.snap.Identities[pa.ID] = pa
					}
				}
			}
		}
		for _, subID := range []string{link.SourceSubject, link.TargetSubject} {
			if subID == "" {
				continue
			}
			if _, err := a.loadIdentity(subID); err != nil {
				return err
			}
		}
	}
	return nil
}
