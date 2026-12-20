package procurement_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"grad/internal/chaincode"
	"grad/internal/framework"
	"grad/internal/policy"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"

	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
	"github.com/hyperledger/fabric-protos-go-apiv2/msp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type memoryLedger struct {
	shim.ChaincodeStubInterface
	registry chaincode.Registry
	state    map[string][]byte
	writes   map[string][]byte
	eventErr error
	creators map[protocol.Management][]byte
	current  []byte
	method   string
	args     []string
	now      time.Time
}

func (m *memoryLedger) GetChannelID() string                         { return protocol.Channel }
func (m *memoryLedger) GetFunctionAndParameters() (string, []string) { return m.method, m.args }
func (m *memoryLedger) GetCreator() ([]byte, error)                  { return m.current, nil }
func (m *memoryLedger) GetTxTimestamp() (*timestamppb.Timestamp, error) {
	return timestamppb.New(m.now), nil
}
func (m *memoryLedger) GetState(key string) ([]byte, error)   { return m.state[key], nil }
func (m *memoryLedger) PutState(key string, raw []byte) error { m.writes[key] = raw; return nil }
func (m *memoryLedger) SetEvent(string, []byte) error         { return m.eventErr }
func (m *memoryLedger) Read(_ context.Context, key string) ([]byte, error) {
	if raw, ok := m.state[key]; ok {
		return raw, nil
	}
	return nil, protocol.Reject(protocol.PathInvalid, key)
}
func (m *memoryLedger) Submit(_ context.Context, caller protocol.Management, method string, input any) ([]byte, error) {
	m.current, m.method, m.args = m.creators[caller], method, nil
	if input != nil {
		wire, err := protocol.MarshalCanonical(input)
		if err != nil {
			return nil, err
		}
		m.args = []string{string(wire)}
	}
	// Writes stay invisible until the entire invocation, including its event, succeeds.
	m.writes = make(map[string][]byte)
	reply := m.registry.Invoke(m)
	if reply.Status != shim.OK {
		code, object, _ := strings.Cut(reply.Message, ": ")
		object, reason, _ := strings.Cut(object, ": ")
		return nil, &protocol.Error{Code: code, Object: object, Reason: reason}
	}
	maps.Copy(m.state, m.writes)
	return reply.Payload, nil
}
func (m *memoryLedger) Verify(_ context.Context, leaf string, now int64) (framework.VerificationResult, error) {
	view, err := protocol.ReadChainSnapshot(m.GetState, leaf, now)
	return framework.VerificationResult{Snapshot: view, ObservedBlock: 42}, err
}
func (m *memoryLedger) Snapshot(_ context.Context, leaf string, now int64) (protocol.VerifiedChainSnapshot, error) {
	return protocol.ReadChainSnapshot(m.GetState, leaf, now)
}

type unavailableLedger struct{ procurement.Ledger }

type testRoundTripper func(*http.Request) (*http.Response, error)

func (f testRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func (unavailableLedger) Read(context.Context, string) ([]byte, error) {
	return nil, errors.New("peer connection failed")
}

type localDocuments struct {
	nodes map[string]*procurement.Scene
}

func (r localDocuments) ResolveDID(ctx context.Context, did string) ([]byte, error) {
	endpoint, err := protocol.DIDWebURL(did)
	if err != nil {
		return nil, err
	}
	for domain, port := range r.nodes["C"].Ports {
		if endpoint.Port() == fmt.Sprint(port) {
			if domain == "T" {
				return nil, protocol.Reject(protocol.StateUnavailable, did)
			}
			return r.nodes[domain].DIDDocument(ctx, domain, endpoint.Path)
		}
	}
	return nil, protocol.Reject(protocol.PathInvalid, did)
}

type interruptedIssuance struct {
	procurement.Ledger
	method  string
	pending *any
}

func (l interruptedIssuance) Submit(ctx context.Context, caller protocol.Management, method string, input any) ([]byte, error) {
	if method == l.method {
		if l.pending != nil {
			*l.pending = input
		}
		return nil, errors.New("ledger unavailable before commit")
	}
	return l.Ledger.Submit(ctx, caller, method, input)
}

type testNetwork struct {
	nodes   map[string]*procurement.Scene
	ledger  *memoryLedger
	gateway procurement.Gateway
	buyerDB string
}

const (
	resourceTask  = "procurement-resource"
	authorityTask = "procurement-authority"
)

func (net testNetwork) addResourceTask(t *testing.T) {
	t.Helper()
	if _, err := net.nodes["C"].CreatePath(t.Context(), resourceTask, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
}

func bootstrapNetwork(t *testing.T, now *time.Time) testNetwork {
	t.Helper()
	return bootstrapWithRoster(t, now, procurement.SingleBuyer)
}

func bootstrapWithRoster(t *testing.T, now *time.Time, roster procurement.Roster) testNetwork {
	t.Helper()
	ctx := t.Context()
	ledger := &memoryLedger{state: make(map[string][]byte), creators: make(map[protocol.Management][]byte), now: *now}
	nodes := map[string]*procurement.Scene{}
	ports := map[string]int{"T": 18100, "A": 18101, "B": 18102, "C": 18103}
	peers := &procurement.DomainHTTP{Token: protocol.GenerateNonce(), Base: map[string]string{}, Client: procurement.LocalHTTPClient()}
	buyerDB := filepath.Join(t.TempDir(), "b.db")
	for _, domain := range []string{"T", "A", "B", "C"} {
		open := store.OpenWallet
		if domain == "C" {
			open = store.Open
		}
		path := ":memory:"
		if domain == "B" {
			path = buyerDB
		}
		db, err := open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		cluster := &procurement.Scene{Roster: roster, Local: framework.Node{Capabilities: procurement.DomainCapabilities(domain), Domain: domain, Wallet: db, Registry: ledger}, Ports: ports, Ledger: ledger, Managers: map[string]protocol.Management{}, Peers: peers, Clock: func() time.Time { return *now }}
		nodes[domain] = cluster
		if domain == "C" {
			cluster.GatewayStore, err = procurement.NewCommerce(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for domain := range nodes {
		for _, actor := range roster.Actors(domain) {
			key, err := protocol.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: actor}}
			der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
			if err != nil {
				t.Fatal(err)
			}
			manager := protocol.Management{MSP: domain + "Msp", Fingerprint: protocol.DigestBytes(der)}
			raw, err := proto.Marshal(&msp.SerializedIdentity{Mspid: manager.MSP, IdBytes: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})})
			if err != nil {
				t.Fatal(err)
			}
			nodes[domain].Managers[actor], ledger.creators[manager] = manager, raw
		}
	}
	cluster := nodes["C"]
	for _, domain := range []string{"A", "B", "C"} {
		if _, _, err := nodes[domain].Prepare(ctx); err != nil {
			t.Fatal(err)
		}
	}
	root, doc, err := nodes["T"].Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ledger.registry = chaincode.Registry{Root: root}
	rules, err := policy.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gateway := procurement.Gateway{Gateway: framework.Gateway{Store: cluster.GatewayStore, State: ledger, Policy: rules, Audience: "C", Clock: cluster.Clock,
		Verifier: protocol.EvidenceVerifier{RootDocument: doc, DIDs: localDocuments{nodes}, Cache: protocol.NewSignatureCache(64)}}}
	cluster.Access = gateway
	for domain, node := range nodes {
		server := httptest.NewServer(procurement.HTTPDomain(domain, node, &gateway, peers.Token))
		t.Cleanup(server.Close)
		peers.Base[domain] = server.URL
	}
	for _, node := range nodes {
		expectIncomplete(t, node)
		checkHealth(t, node, http.StatusServiceUnavailable)
	}
	if err := nodes["T"].BootstrapNodes(ctx); err != nil {
		t.Fatal(err)
	}
	if err := nodes["T"].BootstrapNodes(ctx); err != nil {
		t.Fatal(err)
	}
	for _, node := range nodes {
		checkHealth(t, node, http.StatusOK)
	}
	return testNetwork{nodes: nodes, ledger: ledger, gateway: gateway, buyerDB: buyerDB}
}

func checkHealth(t *testing.T, node *procurement.Scene, want int) {
	t.Helper()
	domain := node.Local.Domain
	res, err := node.Peers.Client.Get(node.Peers.Base[domain] + "/health")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != want {
		t.Fatalf("%s health %d, want %d", domain, res.StatusCode, want)
	}
}

func expectIncomplete(t *testing.T, node *procurement.Scene) {
	t.Helper()
	ctx, peers, domain := t.Context(), node.Peers, node.Local.Domain
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, peers.Base[domain]+"/bootstrap/complete", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+peers.Token)
	response, err := peers.Client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if ready, err := node.Bootstrapped(ctx); response.StatusCode < 400 || err != nil || ready {
		t.Fatalf("premature completion for %s: HTTP %d, marker %t, %v", domain, response.StatusCode, ready, err)
	}
}

func TestBootstrapDeliversIdentitiesWithoutTasks(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	for key := range net.ledger.state {
		if strings.HasPrefix(key, "task/") || strings.HasPrefix(key, "grant/") {
			t.Fatalf("bootstrap authorized a purchase: %s", key)
		}
	}
	link, err := protocol.ReadRecord[protocol.IdentityLink](net.ledger.GetState, "link/link-A1-1-B1-1")
	if err != nil || link.Status != protocol.Active {
		t.Fatalf("missing identity association: %v, %v", link, err)
	}
	view, err := net.nodes["C"].Observe(ctx, "")
	if err != nil || len(view.Actors) != 10 || len(view.Issues) != 0 || len(view.Tasks) != 0 {
		t.Fatalf("initial actors %d, tasks %d, issues %v: %v", len(view.Actors), len(view.Tasks), view.Issues, err)
	}
	for domain, node := range net.nodes {
		tasks, err := node.Local.CurrentTasks(ctx, "")
		if err != nil || len(tasks.Tasks) != 0 {
			t.Fatalf("%s wallet: %d tasks, %v", domain, len(tasks.Tasks), err)
		}
		for _, actor := range view.Actors {
			if actor.Role == "issuer" || actor.Role == "root" {
				continue
			}
			id := actor.DID + "-1"
			if domain == actor.Domain {
				if _, err := node.Local.Wallet.Material(ctx, "credential/"+id); err != nil {
					t.Fatal(err)
				}
			}
			if domain != "T" {
				if _, err := node.Local.Wallet.Material(ctx, "presentation/"+id); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func removeWalletMaterial(t *testing.T, db *store.DB, key string) json.RawMessage {
	t.Helper()
	ctx := t.Context()
	original, err := db.Material(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM wallet_materials WHERE id=?", key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return original
}

func TestBootstrapRequiresCredentialDelivery(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	for _, test := range []struct{ domain, kind, actor string }{
		{"B", "credential", "B1"}, {"B", "credential", "B2"}, {"C", "presentation", "A1"},
		{"B", "presentation", "C0"}, {"A", "current-credential", "A0"},
	} {
		node := net.nodes[test.domain]
		wallet := node.Local.Wallet
		holder, err := node.WalletView(ctx, test.actor)
		if err != nil {
			t.Fatal(err)
		}
		key := test.kind + "/" + holder.DID + "-1"
		original := removeWalletMaterial(t, wallet.(*store.DB), key)
		if node.Ready(ctx) {
			t.Fatalf("%s ready without %s", test.domain, key)
		}
		if err := wallet.PutMaterial(ctx, "bootstrap/complete", []byte("false")); err != nil {
			t.Fatal(err)
		}
		expectIncomplete(t, node)
		if err := wallet.PutMaterial(ctx, key, original); err != nil {
			t.Fatal(err)
		}
		if err := wallet.PutMaterial(ctx, "bootstrap/complete", []byte("true")); err != nil || !node.Ready(ctx) {
			t.Fatalf("%s not ready after restoring %s: %v", test.domain, key, err)
		}
	}
	if err := net.nodes["T"].BootstrapNodes(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBootstrapRetryRestoresPublishedPresentation(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	root, b := net.nodes["T"], net.nodes["B"]
	buyer, err := b.WalletView(ctx, "B1")
	if err != nil {
		t.Fatal(err)
	}
	db := b.Local.Wallet.(*store.DB)
	read := func(key string) json.RawMessage {
		t.Helper()
		raw, err := db.Material(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	id := buyer.DID + "-1"
	key, original := "presentation/"+id, "credential/"+id
	pointer := read("current-credential/" + id)
	ledger := maps.Clone(net.ledger.state)
	presentation := removeWalletMaterial(t, db, key)
	checkHealth(t, b, http.StatusServiceUnavailable)
	if err := root.RefreshCredentials(ctx); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("regular maintenance accepted missing presentation: %v", err)
	}
	if _, err := db.Material(ctx, key); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("health or maintenance replaced missing presentation: %v", err)
	}

	// The issuer published its credential before T acknowledged bootstrap.
	if err := root.Local.Wallet.PutMaterial(ctx, "bootstrap/complete", []byte("false")); err != nil {
		t.Fatal(err)
	}
	credential := removeWalletMaterial(t, db, original)
	if err := root.BootstrapNodes(ctx); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("bootstrap without original credential: %v", err)
	}
	if _, err := db.Material(ctx, original); protocol.CodeOf(err) != protocol.PathInvalid || root.Ready(ctx) {
		t.Fatalf("bootstrap replaced a committed credential or reported ready: %v", err)
	}
	if err := db.PutMaterial(ctx, original, credential); err != nil {
		t.Fatal(err)
	}
	if err := root.BootstrapNodes(ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read(key), presentation) || !bytes.Equal(read(original), credential) ||
		!bytes.Equal(read("current-credential/"+id), pointer) || !maps.EqualFunc(ledger, net.ledger.state, bytes.Equal) {
		t.Fatal("bootstrap retry changed signed material, publication pointer or ledger")
	}
	for _, node := range net.nodes {
		checkHealth(t, node, http.StatusOK)
	}
}

func TestReadinessDoesNotReplaceMissingBuyer(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	b := net.nodes["B"]
	db := b.Local.Wallet.(*store.DB)
	const key = "actor/B1"
	original := removeWalletMaterial(t, db, key)
	checkHealth(t, b, http.StatusServiceUnavailable)
	if _, err := db.Material(ctx, key); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("health restored a missing key: %v", err)
	}
	if err := db.PutMaterial(ctx, key, original); err != nil {
		t.Fatal(err)
	}
	checkHealth(t, b, http.StatusOK)
	net.addResourceTask(t)
}

func TestCurrentCredentialRejectsPreviousHolderKey(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	b := net.nodes["B"]
	buyer, err := b.WalletView(ctx, "B1")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Rotate(ctx, "B1"); err != nil {
		t.Fatal(err)
	}
	if err := b.ReissueIdentity(ctx, "B1"); err != nil {
		t.Fatal(err)
	}
	checkHealth(t, b, http.StatusOK)
	// Both credentials are active and unexpired. Only the second matches the holder.
	key := "current-credential/" + buyer.DID + "-2"
	wallet := b.Local.Wallet
	current, err := wallet.Material(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	old, err := wallet.Material(ctx, "current-credential/"+buyer.DID+"-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := wallet.PutMaterial(ctx, key, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if err := net.nodes["T"].RefreshCredentials(ctx); protocol.CodeOf(err) != protocol.KeyVersionStale {
		t.Errorf("maintenance accepted stale holder credential: %v", err)
	}
	checkHealth(t, b, http.StatusServiceUnavailable)
	checkStaleBuyerCredential(t, b, buyer.DID+"-1")
	if err := wallet.PutMaterial(ctx, key, current); err != nil {
		t.Fatal(err)
	}
	checkHealth(t, b, http.StatusOK)
	net.addResourceTask(t)
}

func checkStaleBuyerCredential(t *testing.T, b *procurement.Scene, object string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, b.Peers.Base["B"]+"/scene/credential/B1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+b.Peers.Token)
	res, err := b.Peers.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var refusal protocol.Error
	if err := json.NewDecoder(res.Body).Decode(&refusal); err != nil || res.StatusCode != http.StatusUnprocessableEntity ||
		refusal.Code != protocol.KeyVersionStale || refusal.Object != object {
		t.Errorf("stale credential selection: HTTP %d, %+v, %v", res.StatusCode, refusal, err)
	}
}

func TestRestartChecksCurrentCrossDomainMaterials(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	b, c := net.nodes["B"], net.nodes["C"]
	holder, err := c.WalletView(ctx, "C0")
	if err != nil {
		t.Fatal(err)
	}
	key := "presentation/" + holder.DID + "-1"
	db := b.Local.Wallet.(*store.DB)
	original := removeWalletMaterial(t, db, key)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.OpenWallet(net.buyerDB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b.Local.Wallet = db
	if _, _, err := b.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if ready, err := b.Bootstrapped(ctx); err != nil || !ready {
		t.Fatalf("lost bootstrap marker: %t, %v", ready, err)
	}
	checkHealth(t, b, http.StatusServiceUnavailable)
	var token string
	if err := protocol.Decode(original, &token); err != nil {
		t.Fatal(err)
	}
	// The issuer JWT alone matches the ledger digest but lacks the disclosures.
	truncated, err := json.Marshal(protocol.IssuerJWT(token) + "~")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PutMaterial(ctx, key, truncated); err != nil {
		t.Fatal(err)
	}
	checkHealth(t, b, http.StatusServiceUnavailable)
	if err := db.PutMaterial(ctx, key, original); err != nil {
		t.Fatal(err)
	}
	restore := interruptRoute(t, b.Peers.Client, "/scene/credential/C0")
	checkHealth(t, b, http.StatusOK)
	restore()
	if err := c.Rotate(ctx, "IC"); err != nil {
		t.Fatal(err)
	}
	checkHealth(t, b, http.StatusOK)
	if err := c.ReissueIdentity(ctx, "IC"); err != nil {
		t.Fatal(err)
	}
	checkHealth(t, b, http.StatusOK)
	current, err := protocol.ReadRecord[protocol.Domain](net.ledger.GetState, "domain/C")
	if err != nil {
		t.Fatal(err)
	}
	for old, active := range map[string]string{
		key:                      key + "-issuer-2",
		"certification/domain-C": "certification/" + current.Certification,
	} {
		prior, err := db.Material(ctx, old)
		if err != nil {
			t.Fatal(err)
		}
		valid, err := db.Material(ctx, active)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PutMaterial(ctx, active, prior); err != nil {
			t.Fatal(err)
		}
		checkHealth(t, b, http.StatusServiceUnavailable)
		if err := db.PutMaterial(ctx, active, valid); err != nil {
			t.Fatal(err)
		}
		checkHealth(t, b, http.StatusOK)
	}
	for key := range net.ledger.state {
		if strings.HasPrefix(key, "task/") || strings.HasPrefix(key, "grant/") {
			t.Fatalf("restart authorized a purchase: %s", key)
		}
	}
	net.addResourceTask(t)
	if _, err := c.Quote(ctx, "B1", resourceTask, "P1", 1); err != nil {
		t.Fatalf("purchase after recovery and reissue: %v", err)
	}
}

func TestSingleBuyerRosterSurvivesReissueAndRestart(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	c, b := net.nodes["C"], net.nodes["B"]
	if err := c.Rotate(ctx, "IB"); err != nil {
		t.Fatal(err)
	}
	if err := c.ReissueIdentity(ctx, "IB"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Local.Wallet.Material(ctx, "actor/B2"); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("unexpected second wallet: %v", err)
	}
	if _, err := c.CreatePath(ctx, "unexpected", protocol.ResourcePreauth, 100000, 3, "B2"); protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatalf("second buyer accepted: %v", err)
	}
	if _, err := c.CreatePath(ctx, "reissued", protocol.DomainAuthority, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Quote(ctx, "B1", "reissued", "P1", 1); err != nil {
		t.Fatal(err)
	}
	view, err := c.Observe(ctx, "")
	if err != nil || len(view.Issues) != 0 || len(view.Actors) != 9 || len(view.Tasks) != 1 ||
		slices.ContainsFunc(view.Actors, func(a procurement.ActorSummary) bool { return a.Name == "B2" }) {
		t.Fatalf("unexpected roster or task set: actors=%v tasks=%d issues=%v err=%v", view.Actors, len(view.Tasks), view.Issues, err)
	}
}

func TestProcurementAndSecurityBoundaries(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	net.addResourceTask(t)
	if _, err := net.nodes["C"].CreatePath(ctx, authorityTask, protocol.DomainAuthority, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	nodes, ledger, gateway, buyerDB := net.nodes, net.ledger, net.gateway, net.buyerDB
	cluster := nodes["C"]
	peers, ports := cluster.Peers, cluster.Ports
	delivery := *peers
	leaf, err := cluster.CreatePath(ctx, "delivery-test", protocol.ResourcePreauth, 100000, 3, "B1")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := nodes["A"].Local.Wallet.Material(ctx, "grant/"+leaf)
	if err != nil {
		t.Fatal(err)
	}
	var received protocol.GrantInput
	if err := protocol.Decode(raw, &received); err != nil {
		t.Fatal(err)
	}
	unauthorized := delivery
	unauthorized.Token = protocol.GenerateNonce()
	if err := unauthorized.DeliverGrant(ctx, "B", received); protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatalf("delivery without management token: %v", err)
	}
	received.Token += "x"
	if err := delivery.DeliverGrant(ctx, "B", received); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("unanchored delivery: %v", err)
	}

	quoteRequest := protocol.AccessRequest{TaskID: resourceTask, Action: procurement.QuoteRead, Attributes: map[string]any{"productId": "P1", "quantity": 1}}
	for _, task := range []string{resourceTask, authorityTask} {
		for _, product := range []string{"P1", "P2"} {
			quotation, err := cluster.Quote(ctx, "B1", task, product, 1)
			if err != nil || quotation.Quote == nil {
				t.Fatalf("%s %s quote: %v", task, product, err)
			}
			if quotation.Decision.BlockNumber != 42 || quotation.Decision.CreatedAt != now.Unix() || quotation.Quote.Expires != now.Unix()+30 {
				t.Fatalf("quote did not use gateway clock and verification marker: %+v", quotation)
			}
			output, err := cluster.Order(ctx, "B1", task, quotation.Quote.ID)
			if product == "P1" {
				if err != nil || output.Order == nil || output.Order.Total != 80000 {
					t.Fatalf("800 order: %+v %v", output, err)
				}
			} else if protocol.CodeOf(err) != protocol.PolicyDenied || output.Decision.Reason != procurement.AmountLimitExceeded || output.Order != nil {
				t.Fatalf("1200 order: %+v %v", output, err)
			}
		}
	}
	check := func(t *testing.T, code string, err error) {
		t.Helper()
		if protocol.CodeOf(err) != code {
			t.Fatalf("code %s, wanted %s: %v", protocol.CodeOf(err), code, err)
		}
	}
	proof := func() protocol.AccessEvidence {
		t.Helper()
		e, err := cluster.Evidence(ctx, "B1", quoteRequest, nil)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	// SG1 binds holder and request. SG2 preserves the path and task.
	tampered := proof()
	tampered.Request.Attributes["quantity"] = 2
	denied, err := gateway.Execute(ctx, tampered)
	check(t, protocol.Unauthorized, err)
	if denied.Decision.Actor != "" {
		t.Fatalf("unverified refusal attributed to %q", denied.Decision.Actor)
	}
	all, err := gateway.Store.Decisions(ctx, "")
	check(t, "ALLOW", err)
	if len(all) < 2 || all[0].ID != denied.Decision.ID || all[0].Actor != "" {
		t.Fatal("missing operator refusal")
	}
	buyer, err := gateway.Store.Decisions(ctx, all[1].Actor)
	check(t, "ALLOW", err)
	if len(buyer) == 0 || buyer[0].ID != all[1].ID || buyer[0].Allow || buyer[0].Actor == "" {
		t.Fatal("expected only verified buyer decisions including policy denials")
	}
	t.Run("missing assignments do not reserve challenges", func(t *testing.T) {
		localBuyer := *nodes["B"]
		localBuyer.Access = gateway
		for _, scene := range []*procurement.Scene{cluster, &localBuyer} {
			for range 64 {
				_, err := scene.Quote(ctx, "B1", "unassigned", "P1", 1)
				check(t, protocol.PathInvalid, err)
			}
			_, err := scene.Quote(ctx, "B1", resourceTask, "P1", 1)
			check(t, "ALLOW", err)
		}
	})
	tampered = proof()
	tampered.Grants[0], tampered.Grants[1] = tampered.Grants[1], tampered.Grants[0]
	_, err = gateway.Execute(ctx, tampered)
	check(t, protocol.PathInvalid, err)
	// SG3 consumes a verified challenge only once.
	replayed := proof()
	_, err = gateway.Execute(ctx, replayed)
	check(t, "ALLOW", err)
	_, err = gateway.Execute(ctx, replayed)
	check(t, protocol.ChallengeReplay, err)
	// SG4 uses dynamic ancestor state and key versions.
	g1 := resourceTask + "-G1"
	check(t, "ALLOW", cluster.GrantStatus(ctx, g1, protocol.Suspended))
	inactive, err := gateway.Execute(ctx, proof())
	check(t, protocol.AncestorInactive, err)
	if inactive.Decision.Reason != protocol.Suspended || inactive.Decision.FailedObject != g1 || inactive.Decision.VerifiedDisclosures != nil {
		t.Fatalf("inactive grant audit: %+v", inactive.Decision)
	}
	check(t, "ALLOW", cluster.GrantStatus(ctx, g1, protocol.Active))
	// SG5 uses the quote owner, not the caller's claimed price.
	quote, err := cluster.Quote(ctx, "B1", resourceTask, "P2", 1)
	check(t, "ALLOW", err)
	_, err = cluster.Order(ctx, "B1", resourceTask, "altered")
	check(t, protocol.Unauthorized, err)
	// SG6 evaluates the latest C risk before committing.
	check(t, "ALLOW", cluster.GatewayStore.SetRisk(ctx, resourceTask, framework.Elevated))
	elevated, err := cluster.Order(ctx, "B1", resourceTask, quote.Quote.ID)
	check(t, protocol.PolicyDenied, err)
	if elevated.Decision.Reason != "TASK_RISK_ELEVATED" || !slices.Equal(elevated.Decision.VerifiedDisclosures, []string{"domain", "role"}) {
		t.Fatalf("elevated order audit: %+v", elevated.Decision)
	}
	_, err = cluster.Quote(ctx, "B1", resourceTask, "P1", 1)
	check(t, "ALLOW", err)
	check(t, "ALLOW", cluster.GatewayStore.SetRisk(ctx, resourceTask, framework.Blocked))
	_, err = cluster.Quote(ctx, "B1", resourceTask, "P1", 1)
	check(t, protocol.PolicyDenied, err)
	checkRotationRecovery(t, cluster, nodes["B"], buyerDB)
	_, err = gateway.Execute(ctx, proof())
	check(t, protocol.KeyVersionStale, err)
	orders, err := cluster.GatewayStore.Orders(ctx, "")
	if err != nil || len(orders) != 2 {
		t.Fatalf("order count %d: %v", len(orders), err)
	}

	t.Run("console observation preserves local audit during a ledger outage", func(t *testing.T) {
		view, err := cluster.Observe(ctx, "")
		if err != nil || len(view.Issues) != 0 || len(view.Domains) != 4 || len(view.Actors) != 10 || len(view.Tasks) != 3 {
			t.Fatalf("invalid observation: domains=%d actors=%d tasks=%d issues=%v err=%v",
				len(view.Domains), len(view.Actors), len(view.Tasks), view.Issues, err)
		}
		if !slices.ContainsFunc(view.Actors, func(actor procurement.ActorSummary) bool {
			return actor.Name == "B1" && actor.KeyVersion == 2 && actor.DID != ""
		}) {
			t.Fatal("observation omitted rotated actor")
		}
		task, err := cluster.ObserveTask(ctx, resourceTask)
		if err != nil || task.Risk != framework.Blocked || len(task.Grants) != 3 ||
			!slices.ContainsFunc(task.Grants, func(grant protocol.Grant) bool {
				return grant.ParentID != "" && grant.Rights.Constraints["business.amount"].Max != nil
			}) {
			t.Fatalf("selected task omitted risk or grant topology: %+v %v", task, err)
		}
		for _, summary := range view.Tasks {
			if summary.MaxCents == nil || *summary.MaxCents != 100000 {
				t.Fatal("overview lost the purchase limit")
			}
		}
		if len(view.Orders) != len(orders) || len(view.Decisions) == 0 {
			t.Fatal("observation omitted gateway audit")
		}

		cluster.Ledger = unavailableLedger{ledger}
		defer func() { cluster.Ledger = ledger }()
		degraded, err := cluster.Observe(ctx, "")
		if err != nil || len(degraded.Tasks) != len(view.Tasks) || len(degraded.Orders) != len(orders) || len(degraded.Decisions) != len(view.Decisions) {
			t.Fatalf("observation lost local state during ledger outage: %v, %v", degraded.Issues, err)
		}
		for _, section := range []string{"domain", "actor"} {
			issue := procurement.ObservationIssue{Section: section, ID: "T", Code: protocol.StateUnavailable}
			if !slices.Contains(degraded.Issues, issue) {
				t.Fatalf("missing root read issue for %s/T: %v", section, degraded.Issues)
			}
		}
	})

	// Verify A1 Delegate and Replace operate solely with A1's own issued hops and key.
	// Issue a fresh credential for B1 since B1 rotated its key above.
	check(t, "ALLOW", cluster.ReissueIdentity(ctx, "B1"))
	a1View, err := cluster.WalletView(ctx, "A1")
	check(t, "ALLOW", err)
	if _, err := cluster.CreatePath(ctx, "delegate-boundary", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	_, err = cluster.Delegate(ctx, "B1", "delegate-boundary", "B2", 90000, "wrong-role")
	check(t, protocol.Unauthorized, err)
	_, err = cluster.Delegate(ctx, "A1", "delegate-boundary", "B2", 120000, "over-limit")
	check(t, protocol.DelegationExpansion, err)
	delegatedID, err := cluster.Delegate(ctx, "A1", "delegate-boundary", "B2", 90000, "within-limit")
	check(t, "ALLOW", err)
	rawGrant, err := ledger.Read(ctx, "grant/"+delegatedID)
	check(t, "ALLOW", err)
	var delegated protocol.Grant
	check(t, "ALLOW", protocol.Decode(rawGrant, &delegated))
	if delegated.Issuer != a1View.DID {
		t.Fatalf("delegated grant issuer = %s, want A1 %s", delegated.Issuer, a1View.DID)
	}
	_, err = cluster.Quote(ctx, "B2", "delegate-boundary", "P1", 1)
	check(t, "ALLOW", err)

	t.Run("delegation delivery keeps the newer wallet path", func(t *testing.T) {
		task := "assignment-retry"
		_, err := cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
		first, err := cluster.Delegate(ctx, "A1", task, "B2", 90000, "first")
		check(t, "ALLOW", err)
		retry, err := cluster.Delegate(ctx, "A1", task, "B2", 90000, "first")
		check(t, "ALLOW", err)
		if retry != first {
			t.Fatal("same operation changed grant ID")
		}
		_, err = cluster.Delegate(ctx, "A1", task, "B2", 80000, "first")
		check(t, protocol.StateConflict, err)
		newer, err := cluster.Delegate(ctx, "A1", task, "B2", 80000, "second")
		check(t, "ALLOW", err)
		_, err = cluster.Delegate(ctx, "A1", task, "B2", 90000, "first")
		check(t, protocol.StateConflict, err)
		quote, err := cluster.Quote(ctx, "B2", task, "P1", 1)
		check(t, "ALLOW", err)
		if quote.Decision.GrantID != newer {
			t.Fatalf("buyer used %q, want %q", quote.Decision.GrantID, newer)
		}
		check(t, "ALLOW", nodes["A"].RevokeDelegation(ctx, "A1", newer))
		_, err = cluster.Delegate(ctx, "A1", task, "B2", 80000, "second")
		check(t, protocol.AncestorInactive, err)
		reissued, err := cluster.Delegate(ctx, "A1", task, "B2", 80000, "reissue")
		check(t, "ALLOW", err)
		if reissued == newer {
			t.Fatal("reissued grant reused a revoked ID")
		}
		quote, err = cluster.Quote(ctx, "B2", task, "P1", 1)
		check(t, "ALLOW", err)
		if quote.Decision.GrantID != reissued {
			t.Fatalf("buyer used %q, want %q", quote.Decision.GrantID, reissued)
		}
	})

	t.Run("a fresh replacement ignores abandoned delivery expectations", func(t *testing.T) {
		const task = "abandoned"
		_, err := cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
		a := nodes["A"]
		a.Ledger = interruptedIssuance{Ledger: ledger, method: "ReplaceGrant"}
		_, err = cluster.Replace(ctx, "A1", task, "B1", "B2", 100000, "before")
		a.Ledger = ledger
		check(t, protocol.StateUnavailable, err)
		_, err = cluster.Delegate(ctx, "A1", task, "B2", 90000, "separate")
		check(t, "ALLOW", err)
		id, err := cluster.Replace(ctx, "A1", task, "B1", "B2", 100000, "after")
		check(t, "ALLOW", err)
		quote, err := cluster.Quote(ctx, "B2", task, "P1", 1)
		check(t, "ALLOW", err)
		if quote.GrantID != id {
			t.Fatalf("installed %q instead of %q", quote.GrantID, id)
		}
	})
	t.Run("replacement retry preserves a newer source grant", func(t *testing.T) {
		const task = "replacement-retry"
		_, err := cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
		offline := *nodes["A"]
		offline.Ledger = unavailableLedger{ledger}
		_, err = offline.Delegate(ctx, "A1", task, "B1", 90000, "offline")
		check(t, protocol.StateUnavailable, err)
		_, err = cluster.Replace(ctx, "A1", task, "B1", "B2", 100000, "")
		check(t, protocol.InvalidSchema, err)
		first, err := cluster.Replace(ctx, "A1", task, "B1", "B2", 100000, "move")
		check(t, "ALLOW", err)
		newer, err := cluster.Delegate(ctx, "A1", task, "B1", 90000, "new-source")
		check(t, "ALLOW", err)
		_, err = cluster.Replace(ctx, "A1", task, "B1", "B2", 90000, "move")
		check(t, protocol.StateConflict, err)
		retry, err := cluster.Replace(ctx, "A1", task, "B1", "B2", 100000, "move")
		check(t, "ALLOW", err)
		quote, err := cluster.Quote(ctx, "B1", task, "P1", 1)
		check(t, "ALLOW", err)
		if retry != first || quote.Decision.GrantID != newer {
			t.Fatalf("retry %q changed original %q or replaced newer source %q", retry, first, newer)
		}
	})

	t.Run("task ID leaves room for derived grants", func(t *testing.T) {
		limit := procurement.MaxTaskIDBytes
		for _, id := range []string{".", "..", strings.Repeat("a", limit+1), strings.Repeat("测", limit/3+1)} {
			_, err := cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 2, "B1")
			check(t, protocol.InvalidSchema, err)
			_, err = ledger.Read(ctx, "task/"+id)
			check(t, protocol.PathInvalid, err)
		}
		id := strings.Repeat("a", limit)
		_, err := cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 2, "B1")
		check(t, "ALLOW", err)
		stored, err := nodes["A"].Local.Wallet.Task(ctx, id)
		check(t, "ALLOW", err)
		if stored.ID != id || stored.Status != protocol.Active || stored.Revision != 1 {
			t.Fatal("registering wallet lost the committed state")
		}
		grantID, err := cluster.Delegate(ctx, "A1", id, "B2", 90000, "issue")
		check(t, "ALLOW", err)
		if len(grantID) != protocol.MaxRecordIDBytes {
			t.Fatalf("derived grant is %d bytes", len(grantID))
		}
		raw, err := ledger.Read(ctx, "task/"+id)
		check(t, "ALLOW", err)
		var legacy protocol.Task
		check(t, "ALLOW", protocol.Decode(raw, &legacy))
		legacy.ID = "."
		legacy.State = protocol.State{}
		_, err = ledger.Submit(ctx, nodes["A"].Managers["IA"], "RegisterTask", legacy)
		check(t, "ALLOW", err)
		operator := &procurement.Scene{Roster: cluster.Roster, Peers: peers}
		details, err := operator.ObserveTask(ctx, legacy.ID)
		check(t, "ALLOW", err)
		if details.ID != legacy.ID || details.Status != protocol.Active {
			t.Fatalf("legacy task not reachable by query: %+v", details.Task)
		}
	})

	// Reassign a 3-hop path from B1 to B2 using A1's own G1 hop, then reassign back to B1.
	if _, err := cluster.CreatePath(ctx, "replace-fresh", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	t.Run("replacement reports committed ID while delivery is pending", func(t *testing.T) {
		original := peers.Client.Transport
		t.Cleanup(func() { peers.Client.Transport = original })
		buyerHost := strings.TrimPrefix(peers.Base["B"], "http://")
		peers.Client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
			if request.URL.Host == buyerHost && request.Method == http.MethodPut &&
				strings.HasPrefix(request.URL.Path, "/materials/grants/replace-fresh-B2-") {
				return nil, errors.New("buyer wallet unavailable")
			}
			return original.RoundTrip(request)
		})
		id, err := cluster.Replace(ctx, "A1", "replace-fresh", "B1", "B2", 100000, "forward")
		var pending *protocol.Error
		if id == "" || !errors.As(err, &pending) || pending.Code != protocol.DeliveryPending || pending.Object != id {
			t.Fatalf("replacement %q returned %v", id, err)
		}
		peers.Client.Transport = original
		_, err = cluster.Quote(ctx, "B1", "replace-fresh", "P1", 1)
		check(t, protocol.AncestorInactive, err)
		retried, err := cluster.Replace(ctx, "A1", "replace-fresh", "B1", "B2", 100000, "forward")
		check(t, "ALLOW", err)
		if retried != id {
			t.Fatalf("committed replacement %q retried as %q", id, retried)
		}
	})
	t.Run("a newer assignment ends pending replacement", func(t *testing.T) {
		if _, err := cluster.CreatePath(ctx, "superseded", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
			t.Fatal(err)
		}
		transport := peers.Client.Transport
		t.Cleanup(func() { peers.Client.Transport = transport })
		peers.Client.Transport = testRoundTripper(func(request *http.Request) (*http.Response, error) {
			if request.Method == http.MethodPost && request.URL.Path == "/materials/path" {
				return nil, errors.New("path delivery interrupted")
			}
			return transport.RoundTrip(request)
		})
		id, err := cluster.Replace(ctx, "A1", "superseded", "B1", "B2", 100000, "forward")
		if id == "" || protocol.CodeOf(err) != protocol.DeliveryPending {
			t.Fatalf("interrupted replacement %q: %v", id, err)
		}
		peers.Client.Transport = transport
		newer, err := cluster.Delegate(ctx, "A1", "superseded", "B2", 90000, "newer")
		if err != nil {
			t.Fatal(err)
		}
		operator := &procurement.Scene{Roster: cluster.Roster, Peers: peers}
		retried, err := operator.Replace(ctx, "A1", "superseded", "B1", "B2", 100000, "forward")
		var conflict *protocol.Error
		if retried != id || !errors.As(err, &conflict) || conflict.Code != protocol.StateConflict ||
			conflict.Reason != "WALLET_PATH_CHANGED" || conflict.Object != id {
			t.Fatalf("retried replacement %q: %+v", retried, conflict)
		}
		quote, err := cluster.Quote(ctx, "B2", "superseded", "P1", 1)
		if err != nil || quote.Decision.GrantID != newer {
			t.Fatalf("newer path %q replaced: %+v, %v", newer, quote.Decision, err)
		}
	})
	replacedID, err := cluster.Replace(ctx, "A1", "replace-fresh", "B1", "B2", 100000, "forward")
	check(t, "ALLOW", err)
	rawReplaced, err := ledger.Read(ctx, "grant/"+replacedID)
	check(t, "ALLOW", err)
	var replaced protocol.Grant
	check(t, "ALLOW", protocol.Decode(rawReplaced, &replaced))
	if replaced.Issuer != a1View.DID {
		t.Fatalf("replaced grant issuer = %s, want A1 %s", replaced.Issuer, a1View.DID)
	}
	_, err = cluster.Quote(ctx, "B1", "replace-fresh", "P1", 1)
	check(t, protocol.AncestorInactive, err)
	_, err = cluster.Quote(ctx, "B2", "replace-fresh", "P1", 1)
	check(t, "ALLOW", err)

	revertedID, err := cluster.Replace(ctx, "A1", "replace-fresh", "B2", "B1", 100000, "back")
	check(t, "ALLOW", err)
	if revertedID == replacedID {
		t.Fatalf("expected distinct replacement grant ID")
	}
	_, err = cluster.Quote(ctx, "B2", "replace-fresh", "P1", 1)
	check(t, protocol.AncestorInactive, err)
	_, err = cluster.Quote(ctx, "B1", "replace-fresh", "P1", 1)
	check(t, "ALLOW", err)
	t.Run("reverse reassignment permanently ends the first delivery", func(t *testing.T) {
		id, err := cluster.Replace(ctx, "A1", "replace-fresh", "B1", "B2", 100000, "forward")
		var conflict *protocol.Error
		if id != replacedID || !errors.As(err, &conflict) || conflict.Code != protocol.StateConflict ||
			conflict.Object != id || conflict.Reason != protocol.AncestorInactive {
			t.Fatalf("replayed revoked assignment %q: %#v", id, err)
		}
	})
	t.Run("gateway contract", func(t *testing.T) { checkGatewayContract(t, cluster, gateway.Gateway) })
	t.Run("domain authority replacement", func(t *testing.T) {
		ctx := t.Context()
		if err := cluster.SetDomainAuthority(ctx, "A", "A1"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := cluster.SetDomainAuthority(context.WithoutCancel(ctx), "A", "A0"); err != nil {
				t.Error(err)
			}
		})
		_, err := cluster.Quote(ctx, "B1", authorityTask, "P1", 1)
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("previous authority path: %v", err)
		}
		if err := cluster.IssueRootGrant(ctx, authorityTask, "old-authority", "A0", "A1", 2); protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("old signer: %v", err)
		}
		_, err = cluster.CreatePath(ctx, "previous-authority-issuance", protocol.DomainAuthority, 100000, 3, "B1")
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("authority cannot delegate to itself: %v", err)
		}
	})
	t.Run("resource authority withdrawal", func(t *testing.T) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, peers.Base["C"]+"/scene/authority", strings.NewReader("null"))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+peers.Token)
		request.Header.Set("Content-Type", "application/json")
		response, err := peers.Client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("null authority update returned HTTP %d", response.StatusCode)
		}

		operator := &procurement.Scene{Roster: cluster.Roster, Peers: peers}
		if err := operator.SetDomainAuthority(t.Context(), "C", ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := operator.SetDomainAuthority(context.WithoutCancel(t.Context()), "C", "C0"); err != nil {
				t.Error(err)
			}
		})
		_, err = cluster.Quote(t.Context(), "B1", resourceTask, "P1", 1)
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("existing resource path after authority withdrawal: %v", err)
		}
		err = cluster.IssueRootGrant(t.Context(), resourceTask, "withdrawn-resource-root", "C0", "A1", 2)
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("new root from withdrawn resource authority: %v", err)
		}
	})
	t.Run("signed department constraints", func(t *testing.T) { checkDisclosedDepartment(t, cluster, gateway) })
	t.Run("issuer rotation recovers all holders", func(t *testing.T) {
		operator := &procurement.Scene{Roster: cluster.Roster, Peers: peers, Ports: ports, Access: gateway}
		requireSuccess := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		requireSuccess(operator.Rotate(ctx, "IB"))
		now = now.Add(25 * time.Hour)
		ledger.now = now
		requireSuccess(nodes["T"].RefreshCredentials(ctx))
		health := func(want string) {
			t.Helper()
			resp, err := peers.Client.Get(peers.Base["B"] + "/health")
			requireSuccess(err)
			defer resp.Body.Close()
			var body map[string]string
			requireSuccess(json.NewDecoder(resp.Body).Decode(&body))
			if resp.StatusCode != http.StatusOK || body["reissueRequired"] != want {
				t.Fatalf("issuer recovery state: %d %v", resp.StatusCode, body)
			}
		}
		health("IB")
		nodes["B"].Ledger = interruptedIssuance{Ledger: ledger, method: "RegisterCredential"}
		if err := operator.ReissueIdentity(ctx, "IB"); err == nil {
			t.Fatal("expected interruption after certification")
		}
		nodes["B"].Ledger = ledger
		requireSuccess(nodes["T"].RefreshCredentials(ctx))
		health("IB")
		requireSuccess(operator.ReissueIdentity(ctx, "IB"))
		health("")
		requireSuccess(operator.ReissueIdentity(ctx, "IB"))
		for _, holder := range []string{"B1", "B2"} {
			task := "recertify-" + holder
			_, err := operator.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, holder)
			requireSuccess(err)
			quote, err := operator.Quote(ctx, holder, task, "P1", 1)
			requireSuccess(err)
			order, err := operator.Order(ctx, holder, task, quote.Quote.ID)
			requireSuccess(err)
			if order.Order == nil || order.Order.Total != 80000 {
				t.Fatalf("%s did not recover after issuer rotation: %+v", holder, order)
			}
		}
	})
	t.Run("task registration survives a delivery interruption", func(t *testing.T) {
		const task = "undelivered-task"
		original := peers.Client.Transport
		peers.Client.Transport = testRoundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/materials/tasks" {
				return nil, errors.New("buyer unavailable")
			}
			return original.RoundTrip(r)
		})
		_, err := cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
		peers.Client.Transport = original
		check(t, protocol.StateUnavailable, err)
		_, err = ledger.Read(ctx, "task/"+task)
		check(t, "ALLOW", err)
		_, err = cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B2")
		check(t, protocol.StateConflict, err)
		_, err = cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 4, "B1")
		check(t, protocol.StateConflict, err)
		_, err = cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
	})
	t.Run("task retry keeps its original parameters", func(t *testing.T) {
		id := "task-retry"
		leaf, err := cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
		retry, err := cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
		if leaf != retry {
			t.Fatal("identical request did not reuse its leaf")
		}
		_, err = cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 50000, 3, "B1")
		check(t, protocol.StateConflict, err)
		_, err = cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 4, "B1")
		check(t, protocol.StateConflict, err)
		_, err = cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 3, "B2")
		check(t, protocol.StateConflict, err)
		_, err = cluster.CreatePath(ctx, "one-hop-authority", protocol.DomainAuthority, 100000, 1, "B1")
		check(t, protocol.InvalidSchema, err)
		_, err = ledger.Read(ctx, "task/one-hop-authority")
		check(t, protocol.PathInvalid, err)
	})

	t.Run("buyer quotes at each path depth", func(t *testing.T) {
		for _, depth := range []int{1, 2, 4, 8} {
			task := fmt.Sprintf("buyer-depth-%d", depth)
			leaf, err := cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, depth, "B1")
			if err != nil {
				t.Fatalf("%d hops: %v", depth, err)
			}
			proof, err := cluster.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: task, Action: procurement.QuoteRead,
				Attributes: map[string]any{"productId": "P1", "quantity": 1}}, nil)
			if err != nil || proof.LeafID != leaf || len(proof.Grants) != depth {
				t.Fatalf("%d hops: got leaf %s with %d grants: %v", depth, proof.LeafID, len(proof.Grants), err)
			}
			if depth == 1 && (proof.Task.PrincipalDomain != "B" || leaf != task+"-G0") {
				t.Fatalf("one hop did not grant the resource directly to B1: %+v", proof.Task)
			}
			quote, err := gateway.Execute(ctx, proof)
			if err != nil || !quote.Decision.Allow || quote.Decision.Code != "ALLOW" || quote.Quote == nil || quote.Quote.Total != 80000 {
				t.Fatalf("%d hops: quote did not succeed: %+v, %v", depth, quote, err)
			}
		}
	})
	t.Run("large task inspection through the operator and gateway", func(t *testing.T) {
		const task = "large-tree"
		const count = 343
		_, err := cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
		// Reuse a registered record to isolate pagination from issuance time.
		var grant protocol.Grant
		check(t, "ALLOW", protocol.Decode(ledger.state["grant/"+task+"-G2"], &grant))
		for i := 3; i < count; i++ {
			grant.ID = fmt.Sprintf("%s-%04d", task, i)
			if i == 3 {
				grant.Rights.Constraints["request.note"] = protocol.Constraint{In: []string{strings.Repeat("x", 8192)}}
			} else if i == 40 {
				delete(grant.Rights.Constraints, "request.note")
			}
			key := "grant/" + grant.ID
			raw, err := protocol.MarshalCanonical(grant)
			check(t, "ALLOW", err)
			ledger.state[key] = raw
			material, err := protocol.MarshalCanonical(protocol.GrantInput{Claims: grant.GrantClaims})
			check(t, "ALLOW", err)
			check(t, "ALLOW", nodes["A"].Local.Wallet.PutMaterial(ctx, key, material))
		}
		for _, scene := range []*procurement.Scene{cluster, {Peers: peers}} {
			detail, err := scene.ObserveTask(ctx, task)
			check(t, "ALLOW", err)
			if len(detail.Grants) != count {
				t.Fatalf("received %d grants", len(detail.Grants))
			}
			for i, g := range detail.Grants {
				if g.TaskID != task || i > 0 && detail.Grants[i-1].ID >= g.ID {
					t.Fatalf("unexpected grant %q at %d", g.ID, i)
				}
			}
		}
	})
	t.Run("order retries", func(t *testing.T) { checkOrderRetries(t, cluster, gateway, &now) })
	t.Run("expiry renews certificates and credentials without key rotation", func(t *testing.T) {
		initial, err := ledger.Read(ctx, "domain/B")
		check(t, "ALLOW", err)
		var before protocol.Domain
		check(t, "ALLOW", protocol.Decode(initial, &before))
		prior, err := cluster.CreatePath(ctx, "prior-to-renewal", protocol.ResourcePreauth, 100000, 2, "B1")
		check(t, "ALLOW", err)

		now = now.Add(25 * time.Hour)
		ledger.now = now
		if nodes["B"].Ready(ctx) {
			t.Fatal("expired certification reported ready")
		}
		check(t, "ALLOW", nodes["T"].Local.Wallet.PutMaterial(ctx, "bootstrap/complete", []byte("false")))
		check(t, "ALLOW", nodes["T"].BootstrapNodes(ctx))
		if ready, err := nodes["T"].Bootstrapped(ctx); !ready || err != nil {
			t.Fatal("expired bootstrap never became ready")
		}
		_, err = ledger.Snapshot(ctx, prior, now.Unix())
		check(t, protocol.GrantExpired, err)
		for key := range ledger.state {
			if strings.HasPrefix(key, "task/") && strings.Contains(key, "-renew-") {
				t.Fatalf("bootstrap renewed a business task: %s", key)
			}
		}
		check(t, "ALLOW", nodes["T"].RefreshCredentials(ctx))
		if !nodes["B"].Ready(ctx) {
			t.Fatal("renewed domain did not become ready")
		}
		leaf, err := cluster.CreatePath(ctx, "after-renewal", protocol.ResourcePreauth, 100000, 3, "B1")
		check(t, "ALLOW", err)
		loadGrant := func(id string) protocol.Grant {
			raw, err := ledger.Read(ctx, "grant/"+id)
			check(t, "ALLOW", err)
			var grant protocol.Grant
			check(t, "ALLOW", protocol.Decode(raw, &grant))
			return grant
		}
		if loadGrant(prior).SubjectCredential == loadGrant(leaf).SubjectCredential {
			t.Fatal("new task still uses the expired credential")
		}
		current, err := ledger.Read(ctx, "domain/B")
		check(t, "ALLOW", err)
		var after protocol.Domain
		check(t, "ALLOW", protocol.Decode(current, &after))
		if before.Certification == after.Certification {
			t.Fatal("domain certification ID did not change")
		}
		_, err = cluster.Quote(ctx, "B1", "after-renewal", "P1", 1)
		check(t, "ALLOW", err)
	})
	t.Run("expired uncommitted drafts can be signed again", func(t *testing.T) {
		buyer, root := nodes["B"], nodes["T"]
		if err := buyer.Rotate(ctx, "B2"); err != nil {
			t.Fatal(err)
		}
		for _, attempt := range []struct {
			node   *procurement.Scene
			method string
			issue  func(protocol.Window) error
		}{
			{buyer, "RegisterCredential", func(w protocol.Window) error { return buyer.IssueIdentity(ctx, "B2", w) }},
			{root, "CertifyDomain", func(w protocol.Window) error {
				return root.Certify(ctx, "B", "audit-renewed-B", w, []string{"domain", "role", "department"})
			}},
		} {
			prior := attempt.node.Ledger
			attempt.node.Ledger = interruptedIssuance{Ledger: prior, method: attempt.method}
			err := attempt.issue(protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Unix() + 1})
			attempt.node.Ledger = prior
			if protocol.CodeOf(err) != protocol.StateUnavailable {
				t.Fatalf("%s pre-commit failure: %v", attempt.method, err)
			}
			now = now.Add(2 * time.Second)
			ledger.now = now
			if err := attempt.issue(protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Unix() + 100}); err != nil {
				t.Fatalf("%s retry after expiry: %v", attempt.method, err)
			}
		}
	})
	t.Run("late certification commit keeps its original material", func(t *testing.T) {
		root := nodes["T"]
		prior := root.Ledger
		var pending any
		root.Ledger = interruptedIssuance{Ledger: prior, method: "CertifyDomain", pending: &pending}
		t.Cleanup(func() { root.Ledger = prior })
		issue := func(window protocol.Window) error {
			return root.Certify(ctx, "B", "audit-late-B", window, []string{"domain", "role", "department"})
		}
		initialTime := now
		if err := issue(protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Unix() + 1}); protocol.CodeOf(err) != protocol.StateUnavailable || pending == nil {
			t.Fatalf("expected interrupted certification: %v", err)
		}
		now = now.Add(2 * time.Second)
		ledger.now = now
		root.Ledger = interruptedIssuance{Ledger: prior, method: "CertifyDomain"}
		fresh := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Unix() + 100}
		if err := issue(fresh); protocol.CodeOf(err) != protocol.StateUnavailable {
			t.Fatalf("expected interrupted renewal: %v", err)
		}
		root.Ledger = prior
		ledger.now = initialTime
		_, err := prior.Submit(ctx, root.Managers["T"], "CertifyDomain", pending)
		ledger.now = now
		if err != nil {
			t.Fatal(err)
		}
		if err := issue(fresh); err != nil {
			t.Fatalf("could not deliver the late-committed signature: %v", err)
		}
		original := pending.(protocol.CertifyDomainInput).Token
		raw, err := nodes["B"].Local.Wallet.Material(ctx, "certification/audit-late-B")
		var delivered string
		if err != nil || protocol.Decode(raw, &delivered) != nil || delivered != original {
			t.Fatalf("wallet did not receive the anchored signature: %v", err)
		}
	})

	t.Run("restoring registered accounts requires the original salt", func(t *testing.T) {
		buyer := nodes["B"]
		db := buyer.Local.Wallet.(*store.DB)
		for _, query := range []string{
			"UPDATE account_salts SET salt=zeroblob(0)",
			"UPDATE account_salts SET salt=zeroblob(15)",
			"UPDATE account_salts SET salt=zeroblob(32)",
			"DELETE FROM account_salts",
		} {
			if err := db.WithTx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, query+" WHERE domain='B' AND account='B1'")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			_, _, err := buyer.Prepare(ctx)
			var conflict *protocol.Error
			if !errors.As(err, &conflict) || conflict.Code != protocol.StateConflict || conflict.Object != "B1" {
				t.Errorf("%s: want STATE_CONFLICT for B1, got %v", query, err)
			}
		}
		if _, err := db.VerifyAccountCommitment(ctx, "B", "B1", ""); protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("missing salt replaced: %v", err)
		}
	})

	t.Run("missing key in a provisioned wallet", func(t *testing.T) {
		buyer := nodes["B"]
		db := buyer.Local.Wallet.(*store.DB)
		if err := db.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "DELETE FROM wallet_materials WHERE id='actor/B1'")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		assertMissing := func(key string) {
			t.Helper()
			if _, _, err := buyer.Prepare(ctx); err == nil {
				t.Fatalf("reprovisioned %s", key)
			}
			if _, err := buyer.Local.Wallet.Material(ctx, key); protocol.CodeOf(err) != protocol.PathInvalid {
				t.Fatalf("generated key %s: %v", key, err)
			}
		}
		assertMissing("actor/B1")
		empty, err := store.OpenWallet(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer empty.Close()
		defer func() { buyer.Local.Wallet = db }()
		buyer.Local.Wallet = empty
		assertMissing("actor/IB")
	})
}
