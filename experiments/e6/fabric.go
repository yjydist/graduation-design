package e6

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/ledger/fabric"
	"grad/platform/core/ledger/provision"
	platformseed "grad/platform/seed"
	"grad/protocol"
	"grad/protocol/registry"
)

func loadProbeMaterial(inst *fabric.Instance, deploymentID string, fx *platformseed.Fixtures, task registry.Task, g0, g1, g2 registry.Grant, quoteID string) (*probeMaterial, error) {
	b1 := fx.Identities["B1"]
	b1Priv, err := provision.LoadECPrivateKeyPEM(inst.PrivatePath("app", "B1.key.pem"))
	if err != nil {
		return nil, err
	}
	readReg := func(parts ...string) (string, error) {
		raw, err := os.ReadFile(inst.RegistryPath(parts...))
		return string(raw), err
	}
	b1SD, err := readReg("credentials", "B1.sdjwt")
	if err != nil {
		return nil, err
	}
	a1SD, err := readReg("credentials", "A1.sdjwt")
	if err != nil {
		return nil, err
	}
	uSD, err := readReg("credentials", "U.sdjwt")
	if err != nil {
		return nil, err
	}
	rootCredFile := "PA.sdjwt"
	rootCredID := fx.Credentials["PA"].ID
	if task.Mode == registry.RP {
		rootCredFile = "C.sdjwt"
		rootCredID = fx.Credentials["C"].ID
	}
	rootSD, err := readReg("credentials", rootCredFile)
	if err != nil {
		return nil, err
	}
	prefix := "bm"
	if task.Mode == registry.RP {
		prefix = "rp"
	}
	g0JWS, err := readReg("grants", prefix+"_g0.jws")
	if err != nil {
		return nil, err
	}
	g1JWS, err := readReg("grants", prefix+"_g1.jws")
	if err != nil {
		return nil, err
	}
	g2JWS, err := readReg("grants", prefix+"_g2.jws")
	if err != nil {
		return nil, err
	}
	var trustPaths []protocol.TrustPathEntry
	doms := []string{"A", "B"}
	if task.Mode == registry.RP {
		doms = []string{"A", "B", "C"}
	}
	for _, dom := range doms {
		certJWS, err := readReg("certifications", dom+".jws")
		if err != nil {
			return nil, err
		}
		trustPaths = append(trustPaths, protocol.TrustPathEntry{
			Issuer:              fx.Domains[dom].Issuers[0].ID,
			DomainCertification: certJWS,
		})
	}
	sort.Slice(trustPaths, func(i, j int) bool { return trustPaths[i].Issuer < trustPaths[j].Issuer })

	ancestors := []protocol.AncestorCredential{
		{CredentialID: rootCredID, Presentation: rootSD},
		{CredentialID: fx.Credentials["U"].ID, Presentation: uSD},
		{CredentialID: fx.Credentials["A1"].ID, Presentation: a1SD},
	}
	sort.Slice(ancestors, func(i, j int) bool { return ancestors[i].CredentialID < ancestors[j].CredentialID })

	return &probeMaterial{
		actorDID:       b1.ID,
		actorKeyID:     b1.KeyID,
		actorPriv:      b1Priv,
		leafPresPrefix: b1SD,
		taskID:         task.ID,
		taskSpec:       fx.ProcurementTaskSpec,
		authMode:       task.Mode,
		quoteID:        quoteID,
		ancestors:      ancestors,
		grants:         []string{g0JWS, g1JWS, g2JWS},
		trustPaths:     trustPaths,
		deploymentID:   deploymentID,
	}, nil
}

func e6ProcurementSetup(deploymentID, runID string, seed int) platformseed.ProcurementSetup {
	ids := func(mode string) platformseed.ProcurementPathIDs {
		ns := fmt.Sprintf("%s/e6/%s/%d/%s/", deploymentID, runID, seed, mode)
		return platformseed.ProcurementPathIDs{
			Task: registry.Digest([]byte(ns + "task")),
			G0:   registry.Digest([]byte(ns + "G0")),
			G1:   registry.Digest([]byte(ns + "G1")),
			G2:   registry.Digest([]byte(ns + "G2")),
		}
	}
	return platformseed.ProcurementSetup{
		Spec: protocol.TaskSpec{
			SupplierID:  defaultSupplierID,
			ProductID:   domgw.DefaultProductID,
			MaxQuantity: 1,
			Currency:    domgw.DefaultCurrency,
			Resources:   []string{registry.ResourceOrders, registry.ResourceQuotes},
			Actions:     []string{registry.ActionOrderCreate, registry.ActionQuoteRead},
			Description: "E6 revocation window procurement task",
		},
		RP: ids(registry.RP),
		BM: ids(registry.BM),
	}
}

// revocationEvent captures the Fabric revocation submission and commit metadata
// observed by E6 for revocation-window latency accounting.
type revocationEvent struct {
	GrantID         string    `json:"grantId"`
	TxID            string    `json:"txId"`
	BlockNumber     uint64    `json:"blockNumber"`
	BlockHash       string    `json:"blockHash"`
	TxIndex         int       `json:"txIndex"`
	ValidationCode  string    `json:"validationCode"`
	Status          string    `json:"status"`
	SubmittedAt     time.Time `json:"submittedAt"`
	ValidObservedAt time.Time `json:"validObservedAt"`
}

func revokeGrantOnFabric(ctx context.Context, inst *fabric.Instance, db *dao.Database, d *fabric.Deployment, key, role, grantID, reason string) (*revocationEvent, error) {
	if inst == nil || db == nil || d == nil {
		return nil, fmt.Errorf("instance, db, and deployment are required")
	}
	grantKey := registry.Key(registry.KeyKindGrant, grantID)
	readback, err := fabric.ReadAppliedRegistry(ctx, db, d, []string{grantKey})
	if err != nil {
		return nil, fmt.Errorf("read current grant %s: %w", grantID, err)
	}
	var cur registry.Grant
	if err := json.Unmarshal(readback.Records[grantKey], &cur); err != nil {
		return nil, fmt.Errorf("decode current grant %s: %w", grantID, err)
	}
	reqBytes, err := json.Marshal(registry.Mutation{
		Bound:            registry.Bound{DeploymentID: d.DeploymentID},
		ID:               grantID,
		ExpectedRevision: cur.Revision,
		ExpectedDigest:   cur.Digest,
		Reason:           reason,
	})
	if err != nil {
		return nil, err
	}
	submittedAt := time.Now().UTC()
	j := fabric.Journal{Instance: inst, DB: db, DeploymentID: d.DeploymentID}
	op, err := j.SubmitOrResume(ctx, d, key, role, "RevokeGrant", reqBytes)
	validAt := time.Now().UTC()
	if err != nil {
		return nil, err
	}
	if op == nil || op.Status != "CONFIRMED" || op.Commit == nil || op.Commit.Code != "VALID" {
		return nil, fmt.Errorf("revoke grant %s did not confirm VALID: %+v", grantID, op)
	}
	return &revocationEvent{
		GrantID:         grantID,
		TxID:            op.TxID,
		BlockNumber:     op.Commit.Number,
		BlockHash:       op.Commit.Hash,
		TxIndex:         op.Commit.Index,
		ValidationCode:  op.Commit.Code,
		Status:          op.Status,
		SubmittedAt:     submittedAt,
		ValidObservedAt: validAt,
	}, nil
}
