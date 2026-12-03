package baseline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/procurement/domain"
	"grad/procurement/seed"
	"grad/protocol"
	"grad/protocol/registry"
)

const baselineAudience = "https://c.local"

type pathMaterial struct {
	Task   registry.Task
	Leaf   registry.Grant
	Bundle protocol.DelegationEvidence
	Writes []LedgerWriteSample
}

type baselineRegistration struct {
	Snapshot       *protocol.SnapshotView
	Paths          map[string]pathMaterial
	MaterialDigest string
	InputDigest    string
	Writes         []LedgerWriteSample
}

// LedgerWriteSample compares submission of a new anchor with subsequent signed accesses.
type LedgerWriteSample struct {
	Mode                   string `csv:"mode"`
	Method                 string `csv:"method"`
	TxID                   string `csv:"tx_id"`
	BlockNumber            uint64 `csv:"block_number"`
	ElapsedNs              int64  `csv:"elapsed_ns"`
	SignedProposalBytes    int    `csv:"signed_proposal_bytes"`
	SignedTransactionBytes int    `csv:"signed_transaction_bytes"`
}

func taskSpec(in *Inputs) protocol.TaskSpec {
	return protocol.TaskSpec{
		Description: "Paired baseline procurement",
		Resources:   []string{domain.OrdersURI, domain.QuotesURI},
		Actions:     slices.Sorted(slices.Values(in.Fixture.Actions)),
		Constraints: protocol.Constraints{
			"supplierId": constraint(protocol.OperatorEq, in.Fixture.Supplier),
			"productId":  constraint(protocol.OperatorEq, in.Fixture.Product),
			"quantity":   constraint(protocol.OperatorMax, in.Fixture.Quantity),
			"currency":   constraint(protocol.OperatorEq, in.Fixture.Currency),
		},
	}
}

func constraint(operator string, value any) protocol.Constraint {
	raw, _ := json.Marshal(value)
	return protocol.Constraint{Operator: operator, Value: raw}
}

// prepareRegistration anchors both signed paths and then constructs the C0
// preload from the same fixture bytes. The caller independently checks Fabric.
func prepareRegistration(ctx context.Context, i *fabric.Instance, d *fabric.Deployment, j fabric.Journal, fixtures *seed.Fixtures, in *Inputs) (*baselineRegistration, error) {
	snap := &protocol.SnapshotView{
		DeploymentID: d.DeploymentID, ResourceOwner: d.Bootstrap.ResourceOwner, Root: d.Bootstrap.Root,
		AuthModeRules: make(map[string]registry.AuthModeRule), Domains: make(map[string]registry.Domain),
		Identities: make(map[string]registry.Identity), Certifications: make(map[string]registry.Certification),
		Credentials: make(map[string]registry.Credential), Tasks: make(map[string]registry.Task),
		Grants: make(map[string]registry.Grant), Links: make(map[string]registry.IdentityLink),
		ExactIntervalBounds: true, ClockError: registry.ClockError,
	}
	paths := make(map[string]pathMaterial, len(in.Fixture.Roots))
	var writes []LedgerWriteSample
	for _, mode := range d.Bootstrap.AuthModeRules {
		snap.AuthModeRules[mode.ModeID] = mode
	}
	for id, bootstrap := range fixtures.Domains {
		domainRecord, certification := bootstrap.Domain, fixtures.Certifications[id].Certification
		domainRecord.Certification = certification.ID
		domainRecord.Version = registry.Version{Status: registry.Active, Revision: 2}
		if id == fixtures.Authority.DomainID {
			domainRecord.Authorities = map[string]string{fixtures.Authority.Scope: fixtures.Authority.Subject}
			domainRecord.Revision++
		}
		snap.Domains[id] = domainRecord
		addIdentity(snap.Identities, bootstrap.Identity)
		for _, issuer := range bootstrap.Issuers {
			addIdentity(snap.Identities, issuer)
		}
		certification.Version = registry.Version{Status: registry.Active, Revision: 1}
		snap.Certifications[certification.ID] = certification
	}
	for _, identity := range fixtures.Identities {
		addIdentity(snap.Identities, identity)
	}
	for _, credential := range fixtures.Credentials {
		credential.Version = registry.Version{Status: registry.Active, Revision: 1}
		snap.Credentials[credential.ID] = credential
	}
	linked := fixtures.IdentityLink
	linked.ApprovedBy = fixtures.Domains[linked.TargetDomain].Domain.DID
	linked.ApprovedAt = fixtures.IdentityLinkApproval.ApprovedAt
	linked.EffectiveActive = true
	linked.Version = registry.Version{Status: registry.Active, Revision: 2}
	snap.Links[linked.ID] = linked

	for _, root := range in.Fixture.Roots {
		path, err := anchorPath(ctx, i, d, j, fixtures, in, root, snap, "baseline")
		if err != nil {
			return nil, err
		}
		paths[root.Mode] = path
		writes = append(writes, path.Writes...)
	}
	pubMaterial := map[string]string{}
	for _, sub := range []string{"did", "certifications"} {
		err := filepath.WalkDir(i.RegistryPath(sub), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(raw), "PRIVATE KEY") {
				return fmt.Errorf("private signing material in public registry")
			}
			rel, err := filepath.Rel(i.RegistryPath("."), path)
			if err != nil {
				return err
			}
			pubMaterial[filepath.ToSlash(rel)] = registry.Digest(raw)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	materialDigest, err := protocol.DigestValueJCS(pubMaterial)
	if err != nil {
		return nil, err
	}
	inputDigest, err := protocol.DigestValueJCS(snap)
	if err != nil {
		return nil, err
	}
	return &baselineRegistration{Snapshot: snap, Paths: paths, MaterialDigest: materialDigest, InputDigest: inputDigest, Writes: writes}, nil
}

func addIdentity(dst map[string]registry.Identity, entity registry.Identity) {
	entity.Version = registry.Version{Status: registry.Active, Revision: 1}
	dst[entity.ID] = entity
}

func anchorPath(ctx context.Context, i *fabric.Instance, d *fabric.Deployment, j fabric.Journal, fixtures *seed.Fixtures, in *Inputs, root Root, snap *protocol.SnapshotView, namespace string) (pathMaterial, error) {
	spec := taskSpec(in)
	digest, err := spec.Digest()
	if err != nil {
		return pathMaterial{}, err
	}
	namespace = d.DeploymentID + "/" + namespace + "/" + in.LogicalID(root.Mode, "")
	logicalID := func(label string) string { return registry.Digest([]byte(namespace + label)) }
	roles := []string{root.Issuer, "U", "A1", "B1"}
	interval := fixtures.Credentials[root.Issuer].Interval
	for _, role := range roles {
		c := fixtures.Credentials[role]
		interval.NBF = max(interval.NBF, c.NBF)
		interval.EXP = min(interval.EXP, c.EXP)
	}
	task := registry.Task{
		Bound: registry.Bound{DeploymentID: d.DeploymentID}, ID: logicalID("task"), Mode: root.Mode,
		Creator: fixtures.Identities["U"].ID, CreatorCredential: fixtures.Credentials["U"].ID, CreatorKeyVersion: 1,
		Domain: "A", Resource: d.Bootstrap.ResourceID, Digest: digest, Interval: interval,
		Version: registry.Version{Status: registry.Active, Revision: 1},
	}
	taskWrite, err := writeRegistry(ctx, i, j, root.Mode, task.ID, "U", "RegisterTask", task)
	if err != nil {
		return pathMaterial{}, err
	}
	snap.Tasks[task.ID] = task
	writes := []LedgerWriteSample{taskWrite}

	var chain []string
	var parent registry.Grant
	for index, hop := range in.Fixture.Path {
		issuerRole := roles[index]
		issuer, grantee := fixtures.Identities[issuerRole], fixtures.Identities[hop.Grantee]
		claims := protocol.GrantClaims{
			ID: logicalID(hop.Grant), DeploymentID: d.DeploymentID, TaskID: task.ID, TaskSpecDigest: task.Digest,
			RootID: logicalID(in.Fixture.Path[0].Grant), AuthorizationMode: root.Mode, PrincipalDomain: "A", ResourceID: task.Resource,
			Issuer: issuer.ID, Grantee: grantee.ID, IssuerKeyVersion: issuer.KeyVersion, GranteeKeyVersion: grantee.KeyVersion,
			IssuerCredentialID: fixtures.Credentials[issuerRole].ID, GranteeCredentialID: fixtures.Credentials[hop.Grantee].ID,
			Resources: spec.Resources, Actions: spec.Actions, Audiences: []string{baselineAudience},
			Constraints: taskSpec(in).Constraints, NBF: interval.NBF, EXP: interval.EXP, RemainingDepth: uint8(hop.RemainingDepth),
		}
		claims.Constraints["amountMinor"] = constraint(protocol.OperatorMax, hop.AmountMinor)
		if index > 0 {
			parentID, parentDigest := parent.ID, parent.Digest
			claims.ParentID, claims.ParentDigest = &parentID, &parentDigest
		}
		key, err := provision.LoadECPrivateKeyPEM(i.PrivatePath("app", issuerRole+".key.pem"))
		if err != nil {
			return pathMaterial{}, err
		}
		signed, digest, err := protocol.SignGrant(key, issuer.KeyID, &claims)
		if err != nil {
			return pathMaterial{}, err
		}
		grant := registry.Grant{
			Bound: task.Bound, ID: claims.ID, Parent: parent.ID, ParentDigest: parent.Digest, Root: claims.RootID,
			Task: task.ID, Mode: root.Mode, Domain: "A", Resource: task.Resource,
			Issuer: issuer.ID, Grantee: grantee.ID, IssuerKeyVersion: issuer.KeyVersion, GranteeKeyVersion: grantee.KeyVersion,
			IssuerCredential: claims.IssuerCredentialID, GranteeCredential: claims.GranteeCredentialID,
			Depth: claims.RemainingDepth, Digest: digest, Interval: interval, Version: registry.Version{Status: registry.Active, Revision: 1},
		}
		grantWrite, err := writeRegistry(ctx, i, j, root.Mode, grant.ID, issuerRole, "RegisterGrant", grant)
		if err != nil {
			return pathMaterial{}, err
		}
		writes = append(writes, grantWrite)
		parent = grant
		chain = append(chain, signed)
		snap.Grants[grant.ID] = grant
	}
	bundle := protocol.DelegationEvidence{TaskID: task.ID, TaskSpec: spec, Holder: fixtures.Identities["B1"].ID, Grants: chain}
	trust := make(map[string]string)
	for _, role := range roles {
		credential := fixtures.Credentials[role]
		raw, err := os.ReadFile(i.PrivatePath("credentials", role+".sdjwt"))
		if err != nil {
			return pathMaterial{}, err
		}
		if role == "B1" {
			bundle.HolderPresentation = string(raw)
		} else {
			bundle.AncestorCredentials = append(bundle.AncestorCredentials, protocol.AncestorCredential{CredentialID: credential.ID, Presentation: string(raw)})
		}
		if _, seen := trust[credential.Issuer]; !seen {
			cert, err := os.ReadFile(i.RegistryPath("certifications", fixtures.Identities[role].Domain+".jws"))
			if err != nil {
				return pathMaterial{}, err
			}
			trust[credential.Issuer] = string(cert)
		}
	}
	for issuer, cert := range trust {
		bundle.TrustPaths = append(bundle.TrustPaths, protocol.TrustPathEntry{Issuer: issuer, DomainCertification: cert})
	}
	slices.SortFunc(bundle.AncestorCredentials, func(a, b protocol.AncestorCredential) int { return strings.Compare(a.CredentialID, b.CredentialID) })
	slices.SortFunc(bundle.TrustPaths, func(a, b protocol.TrustPathEntry) int { return strings.Compare(a.Issuer, b.Issuer) })
	return pathMaterial{Task: task, Leaf: parent, Bundle: bundle, Writes: writes}, nil
}

func writeRegistry(ctx context.Context, i *fabric.Instance, j fabric.Journal, mode, key, role, method string, in any) (LedgerWriteSample, error) {
	var sample LedgerWriteSample
	raw, err := protocol.MarshalJCS(in)
	if err != nil {
		return sample, err
	}
	started := time.Now()
	op, err := j.Write(ctx, "baseline/"+key, role, method, raw)
	if err != nil {
		return sample, err
	}
	if err := fabric.ExpectOperation(op, "VALID"); err != nil {
		return sample, err
	}
	if err := i.AwaitEndorsers(ctx, *op.Commit); err != nil {
		return sample, err
	}
	return LedgerWriteSample{
		Mode: mode, Method: method, TxID: op.TxID, BlockNumber: op.Commit.Number,
		ElapsedNs: time.Since(started).Nanoseconds(), SignedProposalBytes: len(op.Proposal),
		SignedTransactionBytes: len(op.Signed),
	}, nil
}

func resolverFor(i *fabric.Instance, root registry.RootRecord) (protocol.DIDResolver, error) {
	raw, err := provision.LoadAllDIDDocs(i)
	if err != nil {
		return nil, err
	}
	docs := make(map[string]json.RawMessage, len(raw))
	for did, doc := range raw {
		docs[did] = doc
	}
	return protocol.NewArchivedDIDResolver(docs, protocol.RootPreseed{
		DID: root.DID, KeyID: root.KeyID, KeyVersion: root.KeyVersion, PublicKeyHex: root.PublicKey,
		DIDDocumentDigest: root.DocumentDigest, RawDocument: docs[root.DID],
	})
}
