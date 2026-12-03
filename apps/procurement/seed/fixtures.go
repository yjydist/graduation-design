// Package seed prepares isolated three-domain procurement demonstration materials.
package seed

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

type Fixtures struct {
	registry.Bound
	Domains              map[string]registry.DomainBootstrap `json:"domains"`
	Certifications       map[string]registry.Certify         `json:"certifications"`
	Identities           map[string]registry.Identity        `json:"identities"`
	Credentials          map[string]registry.Credential      `json:"credentials"`
	DIDDocuments         map[string]string                   `json:"didDocuments"`
	Authority            registry.DomainAuthorityUpdate      `json:"authority"`
	IdentityLink         registry.IdentityLink               `json:"identityLink"`
	IdentityLinkApproval registry.IdentityLinkApproval       `json:"identityLinkApproval"`
}

func LoadFixtures(inst *fabric.Instance) (*Fixtures, error) {
	raw, err := os.ReadFile(inst.RegistryPath("fixtures.json"))
	if err != nil {
		return nil, err
	}
	var fixtures Fixtures
	if err := protocol.DecodeStrictJSON(raw, &fixtures); err != nil {
		return nil, err
	}
	return &fixtures, nil
}

func accountCommitment(inst *fabric.Instance, role, domain, subject string) (string, error) {
	file := inst.PrivatePath("accounts", role+".salt")
	salt, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		salt = make([]byte, 32)
		if _, err := rand.Read(salt); err != nil {
			return "", err
		}
		if err := provision.WritePrivateFile(file, salt); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if len(salt) != 32 {
		return "", fmt.Errorf("invalid stored account commitment salt")
	}
	return protocol.DigestValueJCS(map[string]string{
		"purpose": "account-commitment", "domainId": domain, "localAccountId": subject, "salt": base64.RawURLEncoding.EncodeToString(salt),
	})
}

// PrepareFixtures loads or constructs the local identity and trust records.
func PrepareFixtures(inst *fabric.Instance, d *fabric.Deployment) (*Fixtures, error) {
	if inst == nil || d == nil {
		return nil, fmt.Errorf("fabric instance and deployment are required")
	}
	path := inst.RegistryPath("fixtures.json")
	if existing, err := LoadFixtures(inst); err == nil {
		if existing.DeploymentID != d.DeploymentID {
			return nil, fmt.Errorf("%w: fixtures deploymentId mismatch", ledger.ErrDeploymentMismatch)
		}
		return existing, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	now := time.Now().UTC().Truncate(time.Second)
	mat, err := provision.EnsureBootstrapMaterials(inst, d.Bootstrap.Root.DID)
	if err != nil {
		return nil, err
	}
	if d.Bootstrap.Root.PublicKey != mat.RootPubHex || d.Bootstrap.Root.DocumentDigest != mat.RootDIDDigest {
		return nil, fmt.Errorf("%w: bootstrap root materials mismatch persisted DID/key", ledger.ErrDeploymentMismatch)
	}
	privT, err := provision.LoadECPrivateKeyPEM(inst.PrivatePath("app", "T.key.pem"))
	if err != nil {
		return nil, err
	}

	bound := registry.Bound{DeploymentID: d.DeploymentID}
	valid := registry.Interval{NBF: now.Add(-time.Hour).Unix(), EXP: now.Add(24 * time.Hour).Unix()}
	vf := time.Unix(valid.NBF, 0).UTC().Format(time.RFC3339)
	vu := time.Unix(valid.EXP, 0).UTC().Format(time.RFC3339)

	f := Fixtures{
		Bound:          bound,
		Domains:        make(map[string]registry.DomainBootstrap, 3),
		Certifications: make(map[string]registry.Certify, 3),
		Identities:     make(map[string]registry.Identity, 8),
		Credentials:    make(map[string]registry.Credential, 8),
		DIDDocuments:   map[string]string{"did:web:t.local": provision.DIDRelPath("did:web:t.local")},
	}

	appPrivKeys := make(map[string]*ecdsa.PrivateKey, 16)
	appDIDIndex := map[string]string{"did:web:t.local": provision.DIDRelPath("did:web:t.local")}

	makeIdentity := func(role, did, domain, kind string, purposes ...string) (registry.Identity, *ecdsa.PrivateKey, error) {
		mgmt, _, err := inst.Role(role)
		if err != nil {
			return registry.Identity{}, nil, err
		}
		keyID := did + "#key-1"
		priv, pubHex, docDigest, _, err := provision.EnsureAppKey(inst, role, did, keyID, purposes...)
		if err != nil {
			return registry.Identity{}, nil, err
		}
		rel := provision.DIDRelPath(did)
		appPrivKeys[role] = priv
		appDIDIndex[did] = rel
		f.DIDDocuments[did] = rel
		commitment, err := accountCommitment(inst, role, domain, did)
		if err != nil {
			return registry.Identity{}, nil, err
		}

		return registry.Identity{
			Bound:             bound,
			ID:                did,
			Domain:            domain,
			Kind:              kind,
			Management:        mgmt,
			DocumentDigest:    docDigest,
			KeyID:             keyID,
			KeyVersion:        1,
			PublicKey:         pubHex,
			AccountCommitment: commitment,
		}, priv, nil
	}

	// 1. Domains A, B, C and T-signed DomainAuthorityCredentials.
	for _, dom := range []string{"A", "B", "C"} {
		domDID := "did:web:" + strings.ToLower(dom) + ".local"
		domID, _, err := makeIdentity("domain"+dom, domDID, dom, registry.EntityDomain, protocol.KeyPurposeAssertionMethod)
		if err != nil {
			return nil, err
		}
		issuerDID := domDID + ":issuer"
		issuerID, _, err := makeIdentity("I"+dom, issuerDID, dom, registry.EntityIssuer, protocol.KeyPurposeAssertionMethod)
		if err != nil {
			return nil, err
		}
		registrar, _, err := inst.Role("registrar" + dom)
		if err != nil {
			return nil, err
		}
		certID := "urn:grad:domain-certification:" + dom
		scopes := []registry.IssuerScope{{
			ID:              issuerID.ID,
			AppKeyVersion:   1,
			CredentialTypes: []string{protocol.CredentialTypeEnterpriseIdentity},
			ClaimNames:      []string{"domain", "role"},
		}}
		certJWS, certDigest, err := protocol.SignDomainAuthorityCredential(privT, d.Bootstrap.Root.KeyID, &protocol.DomainAuthorityCredential{
			Type:             []string{protocol.CredentialTypeVC, protocol.CredentialTypeDomainAuthority},
			ID:               certID,
			DeploymentID:     d.DeploymentID,
			Issuer:           d.Bootstrap.Root.DID,
			Iss:              d.Bootstrap.Root.DID,
			Sub:              domID.ID,
			IssuerKeyVersion: d.Bootstrap.Root.KeyVersion,
			ValidFrom:        vf,
			ValidUntil:       vu,
			NBF:              valid.NBF,
			EXP:              valid.EXP,
			CredentialStatus: protocol.CredentialStatus{ID: certID, Type: protocol.StatusTypeDomainCertification},
			CredentialSubject: protocol.DomainAuthoritySubject{
				ID:              domID.ID,
				DomainID:        dom,
				IdentityIssuers: scopes,
			},
		})
		if err != nil {
			return nil, err
		}
		if err := provision.WritePublicFile(inst.RegistryPath("certifications", dom+".jws"), []byte(certJWS)); err != nil {
			return nil, err
		}
		f.Domains[dom] = registry.DomainBootstrap{
			Domain:   registry.Domain{Bound: bound, ID: dom, DID: domID.ID, Admin: domID.Management, Registrar: registrar, Issuers: []string{issuerID.ID}},
			Identity: domID,
			Issuers:  []registry.Identity{issuerID},
		}
		f.Certifications[dom] = registry.Certify{
			ExpectedRevision: 1,
			Certification: registry.Certification{
				Bound:          bound,
				ID:             certID,
				Domain:         dom,
				RootKeyVersion: d.Bootstrap.Root.KeyVersion,
				Digest:         certDigest,
				Scopes:         scopes,
				Interval:       valid,
			},
		}
	}

	// 2. All ordinary identities and standardized SD-JWT credentials (C uses key "C" with role "supplier-service").
	actorSpecs := []struct{ role, did, domain, kind, sdRole string }{
		{"U", SubjectU, "A", registry.EntityUser, "procurement-owner"},
		{"PA", "did:web:a.local:pa", "A", registry.EntityService, "procurement-authority"},
		{"U-in-B", "did:web:b.local:u-in-b", "B", registry.EntityUser, "procurement-owner"},
		{"A1", SubjectA1, "A", registry.EntityAgent, "procurement-agent"},
		{"alt", "did:web:a.local:other", "A", registry.EntityUser, "procurement-owner"},
		{"B1", SubjectB1, "B", registry.EntityAgent, "broker-agent"},
		{"B2", "did:web:b.local:b2", "B", registry.EntityAgent, "broker-agent"},
		{PurchasingAuthorityBRole, "did:web:b.local:pa", "B", registry.EntityService, "procurement-authority"},
		{"C", SubjectC, "C", registry.EntityService, "supplier-service"},
	}
	for _, r := range actorSpecs {
		idRec, priv, err := makeIdentity(r.role, r.did, r.domain, r.kind, protocol.KeyPurposeAuthentication, protocol.KeyPurposeAssertionMethod)
		if err != nil {
			return nil, err
		}
		f.Identities[r.role] = idRec

		issuerRec := f.Domains[r.domain].Issuers[0]
		issuerPriv := appPrivKeys["I"+r.domain]
		credID := "urn:grad:credential:" + r.role
		holderJWK, err := protocol.JWKFromPublicKey(&priv.PublicKey)
		if err != nil {
			return nil, err
		}
		signedSD, err := protocol.IssueEnterpriseIdentityCredential(
			issuerPriv,
			issuerRec.KeyID,
			protocol.EnterpriseIdentityCredential{
				Type:              []string{protocol.CredentialTypeVC, protocol.CredentialTypeEnterpriseIdentity},
				ID:                credID,
				DeploymentID:      d.DeploymentID,
				Issuer:            issuerRec.ID,
				Iss:               issuerRec.ID,
				Sub:               idRec.ID,
				IssuerKeyVersion:  issuerRec.KeyVersion,
				AppKeyVersion:     idRec.KeyVersion,
				ValidFrom:         vf,
				ValidUntil:        vu,
				NBF:               valid.NBF,
				EXP:               valid.EXP,
				CredentialStatus:  protocol.CredentialStatus{ID: credID, Type: protocol.StatusTypeCredential},
				Cnf:               protocol.ConfirmationKey{JWK: holderJWK},
				CredentialSubject: protocol.SDJWTCredentialSubject{ID: idRec.ID},
			},
			r.domain,
			r.sdRole,
			nil,
		)
		if err != nil {
			return nil, err
		}
		if err := provision.WritePrivateFile(inst.PrivatePath("credentials", r.role+".sdjwt"), []byte(signedSD.PresentationPrefix)); err != nil {
			return nil, err
		}
		f.Credentials[r.role] = registry.Credential{
			Bound:             bound,
			ID:                credID,
			Issuer:            issuerRec.ID,
			Subject:           idRec.ID,
			IssuerKeyVersion:  issuerRec.KeyVersion,
			SubjectKeyVersion: idRec.KeyVersion,
			Type:              protocol.CredentialTypeEnterpriseIdentity,
			ClaimNames:        []string{"domain", "role"},
			Digest:            signedSD.AnchorDigest,
			Interval:          valid,
		}
	}

	if err := provision.UpdateDIDIndex(inst, appDIDIndex); err != nil {
		return nil, err
	}

	// 3. Domain A PurchasingAuthority binding and cross-domain U <-> U-in-B IdentityLink.
	f.Authority = registry.DomainAuthorityUpdate{
		Bound:            bound,
		DomainID:         "A",
		Scope:            "delegation",
		Subject:          f.Identities["PA"].ID,
		ExpectedRevision: 2,
	}
	if err := initIdentityLink(&f, d.DeploymentID, bound, valid, appPrivKeys["U"], appPrivKeys["U-in-B"]); err != nil {
		return nil, err
	}

	if err := provision.WritePublicJSON(path, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

func initIdentityLink(
	f *Fixtures,
	depID string,
	bound registry.Bound,
	valid registry.Interval,
	uPriv, uInBPriv *ecdsa.PrivateKey,
) error {
	uID := f.Identities["U"]
	uInBID := f.Identities["U-in-B"]
	linkID := "urn:grad:link:U-UinB"
	proposal := protocol.IdentityLinkProposal{
		DeploymentID:            depID,
		ExpiresAt:               valid.EXP,
		ID:                      linkID,
		ProposedAt:              valid.NBF,
		SourceAccountCommitment: uID.AccountCommitment,
		SourceDomain:            uID.Domain,
		SourceKeyID:             uID.KeyID,
		SourceKeyVersion:        uID.KeyVersion,
		SourceSubject:           uID.ID,
		TargetAccountCommitment: uInBID.AccountCommitment,
		TargetDomain:            uInBID.Domain,
		TargetKeyID:             uInBID.KeyID,
		TargetKeyVersion:        uInBID.KeyVersion,
		TargetSubject:           uInBID.ID,
	}
	bundle, err := protocol.SignIdentityLinkProofBundle(proposal, uPriv, uInBPriv)
	if err != nil {
		return err
	}
	f.IdentityLink = registry.IdentityLink{
		Bound:                   bound,
		ID:                      linkID,
		SourceDomain:            uID.Domain,
		SourceSubject:           uID.ID,
		SourceKeyVersion:        uID.KeyVersion,
		SourceAccountCommitment: uID.AccountCommitment,
		TargetDomain:            uInBID.Domain,
		TargetSubject:           uInBID.ID,
		TargetKeyVersion:        uInBID.KeyVersion,
		TargetAccountCommitment: uInBID.AccountCommitment,
		ProposalDigest:          bundle.ProposalDigest,
		ProposedAt:              valid.NBF,
		ExpiresAt:               valid.EXP,
	}
	f.IdentityLinkApproval = registry.IdentityLinkApproval{
		Bound:            bound,
		ID:               linkID,
		ProposalDigest:   bundle.ProposalDigest,
		ExpectedRevision: 1,
		ApprovedAt:       valid.NBF,
	}
	return nil
}

// Seed submits the pinned fixture records through the original transaction journal.
func Seed(ctx context.Context, inst *fabric.Instance, database *pgxpool.Pool, deployment *fabric.Deployment) (*Fixtures, error) {
	if err := postgres.Up(ctx, database); err != nil {
		return nil, err
	}
	journal := fabric.NewJournal(inst, database, deployment.DeploymentID)
	var fixtures *Fixtures
	err := journal.WithWorkflowLease(ctx, "seed/fixtures", func(ctx context.Context) error {
		var err error
		fixtures, err = PrepareFixtures(inst, deployment)
		if err != nil {
			return err
		}
		type confirmation struct {
			TxID   string                 `json:"txId"`
			Status string                 `json:"status"`
			Commit *ledger.CommitEvidence `json:"commit"`
		}
		confirmations := make([]confirmation, 0)
		write := func(key, role, method string, value any) error {
			raw, err := json.Marshal(value)
			if err != nil {
				return err
			}
			operation, err := journal.Write(ctx, "seed/"+key, role, method, raw)
			if err != nil {
				return err
			}
			if err := fabric.ExpectOperation(operation, "VALID"); err != nil {
				return err
			}
			if err := inst.AwaitEndorsers(ctx, *operation.Commit); err != nil {
				return err
			}
			confirmations = append(confirmations, confirmation{operation.TxID, operation.Status, operation.Commit})
			return nil
		}
		for _, domain := range []string{"A", "B", "C"} {
			if err := write("domain-"+domain, "T", "BootstrapDomain", fixtures.Domains[domain]); err != nil {
				return err
			}
			if err := write("certification-"+domain, "T", "CertifyDomain", fixtures.Certifications[domain]); err != nil {
				return err
			}
		}
		roles := make([]string, 0, len(fixtures.Identities))
		for role := range fixtures.Identities {
			roles = append(roles, role)
		}
		slices.Sort(roles)
		for _, role := range roles {
			identity := fixtures.Identities[role]
			if err := write("identity-"+role, "registrar"+identity.Domain, "RegisterIdentity", identity); err != nil {
				return err
			}
			if err := write("credential-"+role, "I"+identity.Domain, "RegisterCredential", fixtures.Credentials[role]); err != nil {
				return err
			}
		}
		if err := write("domain-authority", "domainA", "SetDomainAuthority", fixtures.Authority); err != nil {
			return err
		}
		if err := write("link-propose", "registrarA", "ProposeIdentityLink", fixtures.IdentityLink); err != nil {
			return err
		}
		if err := write("link-approve", "registrarB", "ApproveIdentityLink", fixtures.IdentityLinkApproval); err != nil {
			return err
		}
		return provision.WritePublicJSON(inst.RegistryPath("seed.json"), struct {
			DeploymentID string         `json:"deploymentId"`
			Operations   []confirmation `json:"operations"`
		}{fixtures.DeploymentID, confirmations})
	})
	return fixtures, err
}
