// Package node assembles one domain's trusted runtime dependencies.
package node

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/seed"
	"grad/protocol"
	"grad/protocol/registry"
)

type state struct {
	instance *fabric.Instance
	deploy   *fabric.Deployment
	db       *pgxpool.Pool
	provider *fabric.StateProvider
	online   bool
	mu       sync.Mutex
}

func (s *state) refresh(ctx context.Context) error {
	if s.online {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.instance.SyncCommittedRegistry(ctx, s.db, s.deploy)
}

func (s *state) full(ctx context.Context, _ protocol.GrantClaims, at time.Time) (*protocol.SnapshotView, error) {
	if err := s.refresh(ctx); err != nil {
		return nil, err
	}
	kinds := []string{registry.KeyKindDomain, registry.KeyKindCertification, registry.KeyKindCredential,
		registry.KeyKindIdentity, registry.KeyKindMode, registry.KeyKindTask, registry.KeyKindGrant}
	var read *ledger.RegistryReadback
	var err error
	if s.online {
		read, err = s.provider.ReadCurrentRegistryKinds(ctx, kinds...)
	} else {
		view := fabric.View{DB: s.db, Deployment: s.deploy}
		read, err = view.ReadAppliedRegistryKinds(ctx, kinds...)
	}
	if err != nil {
		return nil, err
	}
	snapshot := &protocol.SnapshotView{
		Height: read.Number, Now: at, ExactIntervalBounds: true, DeploymentID: s.deploy.DeploymentID,
		ResourceOwner: s.deploy.Bootstrap.ResourceOwner, Root: read.Root,
		Domains: map[string]registry.Domain{}, Certifications: map[string]registry.Certification{},
		Identities: map[string]registry.Identity{}, Credentials: map[string]registry.Credential{},
		AuthModeRules: map[string]registry.AuthModeRule{}, Tasks: map[string]registry.Task{}, Grants: map[string]registry.Grant{},
	}
	for key, raw := range read.Records {
		kind, _, _ := strings.Cut(key, "/")
		var err error
		switch kind {
		case registry.KeyKindDomain:
			err = addRecord(snapshot.Domains, raw, func(v registry.Domain) string { return v.ID })
		case registry.KeyKindCertification:
			err = addRecord(snapshot.Certifications, raw, func(v registry.Certification) string { return v.ID })
		case registry.KeyKindCredential:
			err = addRecord(snapshot.Credentials, raw, func(v registry.Credential) string { return v.ID })
		case registry.KeyKindIdentity:
			err = addRecord(snapshot.Identities, raw, func(v registry.Identity) string { return v.ID })
		case registry.KeyKindMode:
			err = addRecord(snapshot.AuthModeRules, raw, func(v registry.AuthModeRule) string { return v.ModeID })
		case registry.KeyKindTask:
			err = addRecord(snapshot.Tasks, raw, func(v registry.Task) string { return v.ID })
		case registry.KeyKindGrant:
			err = addRecord(snapshot.Grants, raw, func(v registry.Grant) string { return v.ID })
		}
		if err != nil {
			return nil, err
		}
	}
	return snapshot, nil
}

func addRecord[T any](out map[string]T, raw []byte, id func(T) string) error {
	var record T
	if err := protocol.DecodeStrictJSON(raw, &record); err != nil {
		return err
	}
	out[id(record)] = record
	return nil
}

func (s *state) AssembleSnapshot(ctx context.Context, grant string, at time.Time) (*ledger.StateSnapshot, error) {
	if s.online {
		return s.provider.AssembleSnapshot(ctx, grant, at)
	}
	snapshot, err := s.full(ctx, protocol.GrantClaims{}, at)
	if err != nil {
		return nil, err
	}
	return s.provider.AssembleHistoricalSnapshot(ctx, grant, int64(snapshot.Height), at)
}

func (s *state) LockCheckpoint(ctx context.Context, snapshot *ledger.StateSnapshot) (bool, error) {
	return s.provider.LockCheckpoint(ctx, snapshot)
}

func (s *state) CheckFresh(ctx context.Context, snapshot *ledger.StateSnapshot) (ledger.FreshnessCheck, error) {
	return s.provider.CheckFresh(ctx, snapshot)
}

type authority struct {
	state  *state
	domain string
	actors map[string]string
}

func (a authority) VerifyPrincipal(ctx context.Context, principal auth.Principal) error {
	if !auth.ValidPrincipal(principal, a.domain) {
		return auth.ErrPrincipalInactive
	}
	snap, err := a.state.full(ctx, protocol.GrantClaims{}, time.Now())
	if err != nil {
		return err
	}
	domain := snap.Domains[a.domain]
	cert := snap.Certifications[domain.Certification]
	if domain.Status != registry.Active || cert.Status != registry.Active || !cert.Interval.Current(snap.Now, 0) {
		return auth.ErrPrincipalInactive
	}
	id := snap.Identities[principal.SubjectID]
	if id.Status != registry.Active || id.Domain != a.domain || id.Management != principal.Management {
		return auth.ErrPrincipalInactive
	}
	switch principal.Role {
	case auth.RoleAdmin, auth.RoleAuditor:
		if principal.Management != domain.Admin || principal.SubjectID != domain.DID {
			return auth.ErrPrincipalInactive
		}
	case auth.RoleBuyer:
		if id.Kind != registry.EntityUser || id.ID != seed.SubjectU {
			return auth.ErrPrincipalInactive
		}
	}
	return nil
}

func (a authority) AllowedScopes(ctx context.Context, id auth.MCPIdentity) ([]string, error) {
	if id.DeploymentID != a.state.deploy.DeploymentID || id.DomainID != a.domain {
		return nil, auth.ErrScopeForbidden
	}
	if id.Kind == auth.TokenUser {
		var scopes []string
		switch id.Role {
		case auth.RoleBuyer:
			scopes = []string{string(domain.ListTasksTool), string(domain.ListEvidenceTool), string(domain.GetDecisionTool)}
		case auth.RoleAdmin:
			scopes = []string{string(domain.GetAuthorityTool)}
			if a.domain == "B" {
				scopes = append(scopes, string(domain.ListTasksTool))
			}
		case auth.RoleAuditor:
			scopes = []string{string(domain.GetDecisionTool)}
		default:
			return nil, auth.ErrScopeForbidden
		}
		if id.Assistant != nil {
			scopes = append(scopes, domain.AssistantToolScopes(id.Role)...)
		}
		return scopes, nil
	}
	role, allowed := a.actors[id.SubjectDID]
	if !allowed || id.Kind != auth.TokenActor {
		return nil, auth.ErrScopeForbidden
	}
	snap, err := a.state.full(ctx, protocol.GrantClaims{}, time.Now())
	if err != nil {
		return nil, err
	}
	record := snap.Identities[id.SubjectDID]
	activeDomain := snap.Domains[record.Domain]
	cert := snap.Certifications[activeDomain.Certification]
	if record.Status != registry.Active || record.Kind != registry.EntityAgent || record.Domain != a.domain ||
		activeDomain.Status != registry.Active || cert.Status != registry.Active || !cert.Interval.Current(snap.Now, 0) {
		return nil, auth.ErrScopeForbidden
	}
	scopes := []string{string(domain.ClaimTaskTool), string(domain.FinishTaskTool), string(domain.InspectWalletTool)}
	if role == "A1" {
		return append(scopes, string(domain.DelegateGrantTool), string(domain.ReplaceGrantTool)), nil
	}
	return append(scopes, string(domain.RequestQuoteTool), string(domain.CreateOrderTool), string(domain.ReconcileOrderTool)), nil
}

func readSecret(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read configured secret %s: %w", path, err)
	}
	return strings.TrimSpace(string(raw)), nil
}
