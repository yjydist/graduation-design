package baseline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"grad/experiments/harness"
	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/storage/postgres"
	"grad/framework/transport/gatewayhttp"
	"grad/framework/transport/httpx"
	"grad/framework/transport/mtls"
	"grad/framework/wallet"
	"grad/procurement/domain"
	"grad/procurement/seed"
	appdb "grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

// LiveFixture uses an isolated, writable Fabric deployment and its PostgreSQL
// view. Each Path call anchors a distinguishable task under the same identities.
type LiveFixture struct {
	instance *fabric.Instance
	deploy   *fabric.Deployment
	db       *postgres.Database
	fixtures *seed.Fixtures
	resolver protocol.DIDResolver
	journal  fabric.Journal
}

type LivePath struct {
	Task   registry.Task
	Leaf   registry.Grant
	Bundle protocol.DelegationEvidence `json:"-"`
}

func OpenLiveFixture(ctx context.Context, directory string) (*LiveFixture, error) {
	instance, err := seed.OpenInstance(directory)
	if err != nil {
		return nil, err
	}
	deploy, err := seed.DeployInstance(ctx, instance, false)
	if err != nil {
		return nil, err
	}
	db, err := instance.Database(ctx)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			db.Close()
		}
	}()
	fixtures, err := seed.Seed(ctx, instance, db, deploy)
	if err != nil {
		return nil, err
	}
	resolver, err := resolverFor(instance, deploy.Bootstrap.Root)
	if err != nil {
		return nil, err
	}
	if err := appdb.ApplySchema(ctx, db); err != nil {
		return nil, err
	}
	if err := appdb.NewActionStore(db, deploy.DeploymentID).SeedCatalog(ctx); err != nil {
		return nil, err
	}
	ok = true
	return &LiveFixture{instance: instance, deploy: deploy, db: db, fixtures: fixtures, resolver: resolver,
		journal: fabric.NewJournal(instance, db, deploy.DeploymentID)}, nil
}

func (f *LiveFixture) Close() { f.db.Close() }

func (f *LiveFixture) DeploymentID() string { return f.deploy.DeploymentID }

func (f *LiveFixture) Path(ctx context.Context, seedValue int, mode, scenario string) (LivePath, error) {
	in, err := Baseline(seedValue)
	if err != nil {
		return LivePath{}, err
	}
	root := Root{}
	for _, option := range in.Fixture.Roots {
		if option.Mode == mode {
			root = option
			break
		}
	}
	if root.Mode == "" {
		return LivePath{}, fmt.Errorf("unknown fixture mode %q", mode)
	}
	snap := &protocol.SnapshotView{Tasks: map[string]registry.Task{}, Grants: map[string]registry.Grant{}}
	path, err := anchorPath(ctx, f.instance, f.deploy, f.journal, f.fixtures, in, root, snap, "dynamic/"+scenario)
	return LivePath{Task: path.Task, Leaf: path.Leaf, Bundle: path.Bundle}, err
}

type MutationObservation struct {
	SubmittedAt time.Time             `json:"submittedAt"`
	ConfirmedAt time.Time             `json:"confirmedAt"`
	TxID        string                `json:"txId"`
	Commit      ledger.CommitEvidence `json:"commit"`
}

func (f *LiveFixture) MutateAncestor(ctx context.Context, path LivePath, method string, revision uint64) (MutationObservation, error) {
	var anchor registry.Grant
	peer, err := f.instance.ReadPeer()
	if err != nil {
		return MutationObservation{}, err
	}
	anchor, err = fabric.ReadLedgerRecord[registry.Grant](ctx, peer, registry.KeyKindGrant, path.Leaf.Parent)
	peer.Close()
	if err != nil {
		return MutationObservation{}, err
	}
	mutation := registry.Mutation{Bound: anchor.Bound, ID: anchor.ID, ExpectedRevision: revision, ExpectedDigest: anchor.Digest, Reason: "dynamic experiment"}
	return f.mutate(ctx, fmt.Sprintf("dynamic/%s/%s/%d", path.Task.ID, method, revision), "U", method, mutation)
}

func (f *LiveFixture) mutate(ctx context.Context, key, role, method string, input any) (MutationObservation, error) {
	raw, err := protocol.MarshalJCS(input)
	if err != nil {
		return MutationObservation{}, err
	}
	sent := time.Now().UTC()
	op, err := f.journal.Write(ctx, key, role, method, raw)
	observed := MutationObservation{SubmittedAt: sent}
	if op != nil {
		observed.TxID = op.TxID
		if op.Commit != nil {
			observed.Commit = *op.Commit
		}
		if op.ObservedAt != nil {
			observed.ConfirmedAt = op.ObservedAt.UTC()
		}
	}
	if err != nil {
		return observed, err
	}
	if err := fabric.ExpectOperation(op, "VALID"); err != nil {
		return observed, err
	}
	if observed.ConfirmedAt.IsZero() {
		return observed, errors.New("missing original observation time")
	}
	return observed, nil
}

func (f *LiveFixture) Replace(ctx context.Context, path LivePath) (LivePath, MutationObservation, error) {
	last := len(path.Bundle.Grants) - 1
	old, err := protocol.ParseCompactJWS(path.Bundle.Grants[last], protocol.TypeGrantJWS)
	if err != nil {
		return LivePath{}, MutationObservation{}, err
	}
	var claims protocol.GrantClaims
	if err := protocol.DecodeStrictJSON(old.PayloadBytes, &claims); err != nil {
		return LivePath{}, MutationObservation{}, err
	}
	recipient := f.fixtures.Identities["B2"]
	presentation, err := os.ReadFile(f.instance.PrivatePath("credentials", "B2.sdjwt"))
	if err != nil {
		return LivePath{}, MutationObservation{}, err
	}
	key, err := provision.LoadECPrivateKeyPEM(f.instance.PrivatePath("app", "A1.key.pem"))
	if err != nil {
		return LivePath{}, MutationObservation{}, err
	}
	claims.ID = protocol.DigestBytes([]byte(path.Leaf.ID + "/replacement"))
	claims.Grantee, claims.GranteeCredentialID, claims.GranteeKeyVersion = recipient.ID, f.fixtures.Credentials["B2"].ID, recipient.KeyVersion
	signed, digest, err := protocol.SignGrant(key, f.fixtures.Identities["A1"].KeyID, &claims)
	if err != nil {
		return LivePath{}, MutationObservation{}, err
	}
	leaf := path.Leaf
	leaf.ID, leaf.Grantee, leaf.GranteeCredential, leaf.GranteeKeyVersion, leaf.Digest = claims.ID, recipient.ID, claims.GranteeCredentialID, recipient.KeyVersion, digest
	obs, err := f.mutate(ctx, "dynamic/replace/"+path.Leaf.ID, "A1", "ReplaceGrant", registry.Replacement{
		Old: registry.Mutation{Bound: path.Leaf.Bound, ID: path.Leaf.ID, ExpectedRevision: 1, ExpectedDigest: path.Leaf.Digest, Reason: "approved fixture reassignment"},
		New: leaf,
	})
	if err != nil {
		return LivePath{}, obs, err
	}
	updated := path
	updated.Leaf = leaf
	updated.Bundle.Holder, updated.Bundle.HolderPresentation = recipient.ID, string(presentation)
	updated.Bundle.Grants = slices.Clone(updated.Bundle.Grants)
	updated.Bundle.Grants[last] = signed
	return updated, obs, nil
}

// LiveAccess runs a resource-side gateway against its original probe leases.
// The transport frames an ordinary HTTP request per call.
type LiveAccess struct {
	fixture *LiveFixture
	state   *fabric.StateProvider
	service *gateway.AuthGateway
	store   *postgres.GatewayStore
	port    *gatewayhttp.Client
	stop    func()
}

func (f *LiveFixture) StartAccess(ctx context.Context, delta time.Duration, observe func(string, time.Time, any)) (*LiveAccess, error) {
	state, stop, err := f.instance.StartObservedStateProvider(ctx, f.db, f.deploy, "probe1", "", delta/3, delta, observe)
	if err != nil {
		return nil, err
	}
	store, err := postgres.NewGatewayStore(f.db, f.deploy.DeploymentID)
	if err != nil {
		stop()
		return nil, err
	}
	files, digest, err := domain.PolicyBundle(policy.Manifest{DeploymentID: f.deploy.DeploymentID, ServiceDID: seed.SubjectC, PolicyID: "dynamic-policy", PolicyVersion: "1"}, f.deploy.Bootstrap.Root, nil)
	if err != nil {
		stop()
		return nil, err
	}
	engine, err := policy.Load(ctx, files, digest, f.deploy.DeploymentID, seed.SubjectC, f.deploy.Bootstrap.Root)
	if err != nil {
		stop()
		return nil, err
	}
	service, err := gateway.New(gateway.Config{
		DeploymentID: f.deploy.DeploymentID, Audience: baselineAudience, ServiceDID: seed.SubjectC, ServiceRole: "supplier-service",
		State: state, Store: store, DIDs: f.resolver, Policy: engine, Actions: domain.Actions(appdb.NewActionStore(f.db, f.deploy.DeploymentID)),
	})
	if err != nil {
		stop()
		return nil, err
	}
	mux := http.NewServeMux()
	gatewayhttp.Mount(mux, service, gatewayhttp.Options{ActionErrorStatus: actionErrorStatus})
	client := mtls.NewLocalClient(harness.GatewayObserver(httpx.JSONRoutes(mux)), mtls.Identity{})
	port, err := gatewayhttp.NewClient(baselineAudience, client, client, client)
	if err != nil {
		stop()
		return nil, err
	}
	return &LiveAccess{fixture: f, state: state, service: service, store: store, port: port, stop: stop}, nil
}

func (a *LiveAccess) Close() { a.stop() }

func (a *LiveAccess) MarkRisk(ctx context.Context, path LivePath, startVersion int64, risk string) error {
	_, err := a.service.UpdateContext(ctx, path.Task.ID, gateway.ContextUpdateRequest{
		ExpectedContextVersion: startVersion, SourceID: "experiment-trusted-observer", ObservedAt: time.Now().Unix(),
		RiskLevel: risk, AccessDeadline: path.Task.EXP,
	})
	return err
}

func (a *LiveAccess) View(ctx context.Context, path LivePath) (*ledger.StateSnapshot, error) {
	return a.state.AssembleSnapshot(ctx, path.Leaf.ID, time.Now())
}

type AccessSample struct {
	StartedAt  time.Time                    `json:"startedAt"`
	ResponseAt time.Time                    `json:"responseAt"`
	Code       string                       `json:"code"`
	WalletCode string                       `json:"walletCode,omitempty"`
	Decision   *gateway.DecisionRecord      `json:"decision,omitempty"`
	Precheck   *gateway.PrecheckObservation `json:"precheck,omitempty"`
}

func (a *LiveAccess) Sample(ctx context.Context, path LivePath, label string) (AccessSample, error) {
	return a.sample(ctx, path, label, domain.QuoteRead, domain.QuotesURI, liveTerms())
}

// UsePriorQuote checks whether an order under the current grant can reference
// a quote already produced for the same task by a different actor.
func (a *LiveAccess) UsePriorQuote(ctx context.Context, path LivePath, label, quoteID string) (AccessSample, error) {
	return a.sample(ctx, path, label, domain.OrderCreate, domain.OrdersURI, domain.OrderInput{
		Terms: liveTerms(), QuoteID: quoteID, AmountMinor: domain.Catalog()[0].UnitPriceMinor,
	})
}

func liveTerms() domain.Terms {
	return domain.Terms{SupplierID: domain.SupplierID, Currency: domain.Currency, ProductID: domain.ProductP1, Quantity: 1}
}

func (a *LiveAccess) sample(ctx context.Context, path LivePath, label, action, resource string, payload any) (AccessSample, error) {
	d := a.fixture
	role := "B1"
	if path.Leaf.Grantee == d.fixtures.Identities["B2"].ID {
		role = "B2"
	}
	key, err := provision.LoadECPrivateKeyPEM(d.instance.PrivatePath("app", role+".key.pem"))
	if err != nil {
		return AccessSample{}, err
	}
	signer := d.fixtures.Identities[role]
	w, err := wallet.New(wallet.Config{DeploymentID: d.deploy.DeploymentID, Audience: baselineAudience, Store: wallet.NewMemoryIntentStore(), Gateway: a.port})
	if err != nil {
		return AccessSample{}, err
	}
	if err := w.RegisterSigner(wallet.Signer{DID: signer.ID, KeyID: signer.KeyID, KeyVersion: signer.KeyVersion,
		CredentialID: d.fixtures.Credentials[role].ID, PrivateKey: key, Presentation: path.Bundle.HolderPresentation}); err != nil {
		return AccessSample{}, err
	}
	if err := w.AddGrant(path.Bundle); err != nil {
		return AccessSample{}, err
	}
	scope, err := w.Bind(wallet.ScopeBinding{Actor: signer.ID, TaskID: path.Task.ID, GrantID: path.Leaf.ID, AuthorizationMode: path.Task.Mode, IdempotencyPrefix: label})
	if err != nil {
		return AccessSample{}, err
	}
	raw, err := protocol.MarshalJCS(payload)
	if err != nil {
		return AccessSample{}, err
	}
	var last harness.GatewayExchange
	call := harness.WithGatewayObservation(ctx, func(exchange harness.GatewayExchange) {
		last = exchange
	})
	sample := AccessSample{StartedAt: time.Now().UTC()}
	response, err := scope.InvokeAction(call, wallet.ActionInput{Action: action, Resource: resource, Payload: json.RawMessage(raw)})
	sample.ResponseAt = time.Now().UTC()
	var id string
	if err == nil {
		sample.Code = "ALLOW"
		id = response.DecisionID
	} else {
		sample.Code = registry.CodeOf(err)
		var failure *wallet.GatewayFailure
		if errors.As(err, &failure) {
			id = failure.DecisionID
		}
	}
	if last.ObservationError != nil {
		return sample, last.ObservationError
	}
	// The gateway can commit a decision even when the wallet cannot safely
	// classify its transport result. Keep the actual gateway outcome.
	if last.Code != "" {
		if sample.Code != last.Code {
			sample.WalletCode = sample.Code
		}
		sample.Code, id = last.Code, last.DecisionID
	}
	if sample.Code == "" {
		return sample, err
	}
	if id != "" {
		decision, err := a.store.Decision(ctx, id)
		if err != nil {
			return sample, err
		}
		sample.Decision = &decision
	}
	if sample.Code == protocol.ErrCodeAncestorInactive || sample.Code == protocol.ErrCodeGrantInactive {
		observations, err := a.service.ObservePrechecks(ctx, last.RequestID)
		if err != nil {
			return sample, err
		}
		for _, observation := range observations {
			if observation.ChallengeID == last.ChallengeID && observation.Code == sample.Code {
				sample.Precheck = &observation
				break
			}
		}
		if sample.Precheck == nil {
			return sample, fmt.Errorf("inactive grant response %s has no checkpoint observation", last.RequestID)
		}
	}
	return sample, nil
}

// actionErrorStatus mirrors the procurement HTTP contract for the local adapter.
func actionErrorStatus(code string) int {
	switch code {
	case domain.CodeAmountLimit, domain.CodeQuoteScope:
		return http.StatusForbidden
	case domain.CodeQuoteExpiry, domain.CodeAmount:
		return http.StatusConflict
	}
	return 0
}
