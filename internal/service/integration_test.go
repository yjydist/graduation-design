package service_test

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"grad/internal/chaincode"
	"grad/internal/policy"
	"grad/internal/protocol"
	"grad/internal/service"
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
func (m *memoryLedger) PutState(key string, raw []byte) error { m.state[key] = raw; return nil }
func (m *memoryLedger) SetEvent(string, []byte) error         { return nil }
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
	reply := m.registry.Invoke(m)
	if reply.Status != shim.OK {
		code, object, _ := strings.Cut(reply.Message, ": ")
		return nil, protocol.Reject(code, object)
	}
	return reply.Payload, nil
}
func (m *memoryLedger) Verify(_ context.Context, leaf string, now int64) (service.VerificationResult, error) {
	view, err := protocol.ReadChainSnapshot(m.GetState, leaf, now)
	return service.VerificationResult{Snapshot: view, ObservedBlock: 42}, err
}

type unavailableLedger struct{ service.Ledger }

func (unavailableLedger) Read(context.Context, string) ([]byte, error) {
	return nil, errors.New("peer connection failed")
}

type localDocuments struct{ cluster *service.Cluster }

func (r localDocuments) ResolveDID(ctx context.Context, did string) ([]byte, error) {
	endpoint, err := protocol.DIDWebURL(did)
	if err != nil {
		return nil, err
	}
	for domain, port := range r.cluster.Ports {
		if endpoint.Port() == fmt.Sprint(port) {
			if domain == "T" {
				return nil, protocol.Reject(protocol.StateUnavailable, did)
			}
			return r.cluster.DIDDocument(ctx, domain, endpoint.Path)
		}
	}
	return nil, protocol.Reject(protocol.PathInvalid, did)
}

func TestProcurementAndSecurityBoundaries(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	ledger := &memoryLedger{state: make(map[string][]byte), creators: make(map[protocol.Management][]byte), now: now}
	cluster := &service.Cluster{Stores: make(map[string]service.WalletStore), Ports: map[string]int{"T": 18100, "A": 18101, "B": 18102, "C": 18103},
		Managers: make(map[string]protocol.Management), Ledger: ledger, Clock: func() time.Time { return now }}
	for _, domain := range []string{"T", "A", "B", "C"} {
		open := store.OpenWallet
		if domain == "C" {
			open = store.Open
		}
		db, err := open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		cluster.Stores[domain] = db
		if domain == "C" {
			cluster.GatewayStore = db
		}
	}
	for actor, domain := range map[string]string{"T": "T", "IA": "A", "IB": "B", "IC": "C", "A0": "A", "A1": "A", "B0": "B", "B1": "B", "B2": "B", "C0": "C"} {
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
		cluster.Managers[actor], ledger.creators[manager] = manager, raw
	}
	root, doc, err := cluster.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ledger.registry = chaincode.Registry{Root: root}
	rules, err := policy.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gateway := service.Gateway{Store: cluster.GatewayStore, State: ledger, Policy: rules, Audience: "C", Clock: cluster.Clock,
		Verifier: protocol.EvidenceVerifier{RootDocument: doc, DIDs: localDocuments{cluster}, Cache: protocol.NewSignatureCache(64)}}
	cluster.Access = gateway
	if err := cluster.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	if err := cluster.Bootstrap(ctx); err != nil {
		t.Fatalf("bootstrap retry: %v", err)
	}
	admin := protocol.GenerateNonce()
	b := httptest.NewServer(service.HTTPDomain("B", cluster, nil, admin, nil))
	defer b.Close()
	c := httptest.NewServer(service.HTTPDomain("C", cluster, &gateway, admin, nil))
	defer c.Close()
	delivery := service.HTTPGrantDelivery{Base: map[string]string{"B": b.URL, "C": c.URL}, Token: admin, Client: service.LocalHTTPClient()}
	cluster.Delivery = delivery
	leaf, err := cluster.CreatePath(ctx, "delivery-test", protocol.ResourcePreauth, 100000, 3, "B1")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := cluster.Stores["A"].Material(ctx, "grant/"+leaf)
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

	quoteRequest := protocol.AccessRequest{TaskID: service.ResourceTask, Action: protocol.QuoteRead, Product: "P1", Quantity: 1}
	for _, task := range []string{service.ResourceTask, service.AuthorityTask} {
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
			} else if protocol.CodeOf(err) != protocol.AmountLimitExceeded || output.Order != nil {
				t.Fatalf("1200 order: %+v %v", output, err)
			}
		}
	}
	check := func(code string, err error) {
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
	tampered.Request.Quantity = 2
	_, err = gateway.Execute(ctx, tampered)
	check(protocol.Unauthorized, err)
	tampered = proof()
	tampered.Grants[0], tampered.Grants[1] = tampered.Grants[1], tampered.Grants[0]
	_, err = gateway.Execute(ctx, tampered)
	check(protocol.PathInvalid, err)
	// SG3 consumes a verified challenge only once.
	replayed := proof()
	_, err = gateway.Execute(ctx, replayed)
	check("ALLOW", err)
	_, err = gateway.Execute(ctx, replayed)
	check(protocol.ChallengeReplay, err)
	// SG4 uses dynamic ancestor state and key versions.
	g1 := service.ResourceTask + "-G1"
	check("ALLOW", cluster.GrantStatus(ctx, g1, protocol.Suspended))
	_, err = gateway.Execute(ctx, proof())
	check(protocol.AncestorInactive, err)
	check("ALLOW", cluster.GrantStatus(ctx, g1, protocol.Active))
	// SG5 uses the quote owner, not the caller's claimed price.
	quote, err := cluster.Quote(ctx, "B1", service.ResourceTask, "P2", 1)
	check("ALLOW", err)
	_, err = cluster.Order(ctx, "B1", service.ResourceTask, "altered")
	check(protocol.Unauthorized, err)
	// SG6 evaluates the latest C risk before committing.
	check("ALLOW", cluster.GatewayStore.SetRisk(ctx, service.ResourceTask, service.Elevated))
	_, err = cluster.Order(ctx, "B1", service.ResourceTask, quote.Quote.ID)
	check(protocol.PolicyDenied, err)
	_, err = cluster.Quote(ctx, "B1", service.ResourceTask, "P1", 1)
	check("ALLOW", err)
	check("ALLOW", cluster.GatewayStore.SetRisk(ctx, service.ResourceTask, service.Blocked))
	_, err = cluster.Quote(ctx, "B1", service.ResourceTask, "P1", 1)
	check(protocol.PolicyDenied, err)
	check("ALLOW", cluster.Rotate(ctx, "B1"))
	_, err = gateway.Execute(ctx, proof())
	check(protocol.KeyVersionStale, err)
	orders, err := cluster.GatewayStore.Orders(ctx, "")
	if err != nil || len(orders) != 2 {
		t.Fatalf("order count %d: %v", len(orders), err)
	}

	t.Run("console observation preserves local audit during a ledger outage", func(t *testing.T) {
		view, err := cluster.Observe(ctx)
		if err != nil || len(view.Issues) != 0 || len(view.Domains) != 4 || len(view.Actors) != 10 || len(view.Tasks) != 3 {
			t.Fatalf("invalid observation: domains=%d actors=%d tasks=%d issues=%v err=%v",
				len(view.Domains), len(view.Actors), len(view.Tasks), view.Issues, err)
		}
		if !slices.ContainsFunc(view.Actors, func(actor service.ActorSummary) bool {
			return actor.Name == "B1" && actor.KeyVersion == 2 && actor.DID != ""
		}) {
			t.Fatal("observation omitted rotated actor")
		}
		if !slices.ContainsFunc(view.Tasks, func(task service.TaskSummary) bool {
			return task.ID == service.ResourceTask && task.Risk == service.Blocked && len(task.Grants) == 3 &&
				slices.ContainsFunc(task.Grants, func(grant protocol.Grant) bool {
					return grant.ParentID != "" && grant.Rights.Constraints["amount"].Max != nil
				})
		}) {
			t.Fatal("observation omitted task risk or grant topology")
		}
		if len(view.Orders) != len(orders) || len(view.Decisions) == 0 {
			t.Fatal("observation omitted gateway audit")
		}

		cluster.Ledger = unavailableLedger{ledger}
		defer func() { cluster.Ledger = ledger }()
		degraded, err := cluster.Observe(ctx)
		if err != nil || len(degraded.Issues) == 0 || degraded.Issues[0].Code != protocol.StateUnavailable ||
			len(degraded.Tasks) != len(view.Tasks) || len(degraded.Orders) != len(orders) || len(degraded.Decisions) != len(view.Decisions) {
			t.Fatalf("observation lost local state during ledger outage: %v, %v", degraded.Issues, err)
		}
	})

	// Verify A1 Delegate and Replace operate solely with A1's own issued hops and key.
	// Issue a fresh credential for B1 since B1 rotated its key above.
	window := protocol.Window{NotBefore: now.Unix() - 5, Expires: now.Add(6 * time.Hour).Unix()}
	check("ALLOW", cluster.IssueIdentity(ctx, "B1", window))
	a1View, err := cluster.WalletView(ctx, "A1")
	check("ALLOW", err)
	if _, err := cluster.CreatePath(ctx, "delegate-boundary", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	_, err = cluster.Delegate(ctx, "B1", "delegate-boundary", "B2", 90000)
	check(protocol.Unauthorized, err)
	_, err = cluster.Delegate(ctx, "A1", "delegate-boundary", "B2", 120000)
	check(protocol.DelegationExpansion, err)
	delegatedID, err := cluster.Delegate(ctx, "A1", "delegate-boundary", "B2", 90000)
	check("ALLOW", err)
	rawGrant, err := ledger.Read(ctx, "grant/"+delegatedID)
	check("ALLOW", err)
	var delegated protocol.Grant
	check("ALLOW", protocol.Decode(rawGrant, &delegated))
	if delegated.Issuer != a1View.DID {
		t.Fatalf("delegated grant issuer = %s, want A1 %s", delegated.Issuer, a1View.DID)
	}
	_, err = cluster.Quote(ctx, "B2", "delegate-boundary", "P1", 1)
	check("ALLOW", err)

	// Reassign a 3-hop path from B1 to B2 using A1's own G1 hop, then reassign back to B1.
	if _, err := cluster.CreatePath(ctx, "replace-fresh", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	replacedID, err := cluster.Replace(ctx, "A1", "replace-fresh", "B1", "B2", 100000)
	check("ALLOW", err)
	rawReplaced, err := ledger.Read(ctx, "grant/"+replacedID)
	check("ALLOW", err)
	var replaced protocol.Grant
	check("ALLOW", protocol.Decode(rawReplaced, &replaced))
	if replaced.Issuer != a1View.DID {
		t.Fatalf("replaced grant issuer = %s, want A1 %s", replaced.Issuer, a1View.DID)
	}
	_, err = cluster.Quote(ctx, "B1", "replace-fresh", "P1", 1)
	check(protocol.AncestorInactive, err)
	_, err = cluster.Quote(ctx, "B2", "replace-fresh", "P1", 1)
	check("ALLOW", err)

	revertedID, err := cluster.Replace(ctx, "A1", "replace-fresh", "B2", "B1", 100000)
	check("ALLOW", err)
	if revertedID == replacedID {
		t.Fatalf("expected distinct replacement grant ID")
	}
	_, err = cluster.Quote(ctx, "B2", "replace-fresh", "P1", 1)
	check(protocol.AncestorInactive, err)
	_, err = cluster.Quote(ctx, "B1", "replace-fresh", "P1", 1)
	check("ALLOW", err)
}
