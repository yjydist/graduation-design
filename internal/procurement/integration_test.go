package procurement_test

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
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

func (m *memoryLedger) GetChannelID() string                         { return "test-channel" }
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

type testNetwork struct {
	nodes   map[string]*procurement.Domain
	ledger  *memoryLedger
	gateway procurement.Gateway
	client  *procurement.Client
}

const (
	resourceTask  = "procurement-resource"
	authorityTask = "procurement-authority"
)

func (net testNetwork) addResourceTask(t *testing.T) {
	t.Helper()
	if _, err := net.client.CreatePath(t.Context(), resourceTask, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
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
	nodes := map[string]*procurement.Domain{}
	ports := map[string]int{}
	servers := map[string]*httptest.Server{}
	for _, domain := range []string{"T", "A", "B", "C"} {
		server := httptest.NewUnstartedServer(nil)
		t.Cleanup(server.Close)
		servers[domain] = server
		ports[domain] = server.Listener.Addr().(*net.TCPAddr).Port
		open := store.OpenWallet
		if domain == "C" {
			open = store.Open
		}
		db, err := open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		node := &procurement.Domain{
			Topology: procurement.Topology{Roster: roster, Ports: ports},
			Local:    framework.Node{Domain: domain, Wallet: db, Registry: ledger},
			Ledger:   ledger, Managers: map[string]protocol.Management{}, Clock: func() time.Time { return *now },
		}
		nodes[domain] = node
		if domain == "C" {
			node.GatewayStore, err = procurement.NewCommerce(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
		}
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
			manager := protocol.Management{Organization: domain + "Msp", SubjectDigest: protocol.DigestBytes(der)}
			raw, err := proto.Marshal(&msp.SerializedIdentity{Mspid: manager.Organization, IdBytes: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})})
			if err != nil {
				t.Fatal(err)
			}
			nodes[domain].Managers[actor], ledger.creators[manager] = manager, raw
		}
	}
	c := nodes["C"]
	for _, domain := range []string{"A", "B", "C"} {
		if _, _, err := nodes[domain].Prepare(ctx); err != nil {
			t.Fatal(err)
		}
	}
	root, doc, err := nodes["T"].Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ledger.registry = chaincode.Registry{Root: root, Channel: ledger.GetChannelID()}
	rules, err := policy.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Resolve real loopback DID documents. The same HTTP gateway handles model
	// and operator challenges, while management stays inside this process.
	httpClient := procurement.LocalHTTPClient()
	t.Cleanup(httpClient.CloseIdleConnections)
	gateway := procurement.Gateway{Gateway: framework.Gateway{Store: c.GatewayStore, State: ledger, Policy: rules, Audience: "C", Clock: c.Clock,
		Verifier: protocol.EvidenceVerifier{RootDocument: doc, DIDs: procurement.LocalDIDs{Ports: ports, Client: httpClient}, Cache: protocol.NewSignatureCache(64)}}}
	admin := protocol.GenerateNonce()
	for domain, server := range servers {
		server.Config.Handler = procurement.HTTPDomain(domain, nodes[domain], &gateway, admin)
		server.Start()
	}
	access := procurement.HTTPAccess{Base: servers["C"].URL, Client: httpClient, ChallengeToken: procurement.ChallengeTokens(admin)}
	nodes["B"].Access = access
	client := procurement.NewClient(nodes, access)
	if err := client.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	return testNetwork{nodes: nodes, ledger: ledger, gateway: gateway, client: client}
}

func TestBootstrapIsolatesWalletsWithoutAuthorizingPurchases(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	for _, roster := range []procurement.Roster{procurement.SingleBuyer, procurement.TwoBuyers} {
		net := bootstrapWithRoster(t, &now, roster)
		for key := range net.ledger.state {
			if strings.HasPrefix(key, "task/") || strings.HasPrefix(key, "grant/") {
				t.Fatalf("bootstrap authorized a purchase: %s", key)
			}
		}
		link, err := protocol.ReadRecord[protocol.IdentityLink](net.ledger.GetState, "link/link-A1-1-B1-1")
		if err != nil || link.Status != protocol.Active {
			t.Fatalf("missing identity association: %v, %v", link, err)
		}
		material := func(domain, key string, want bool) {
			t.Helper()
			_, err := net.nodes[domain].Local.Wallet.Material(ctx, key)
			if want && err != nil || !want && protocol.CodeOf(err) != protocol.PathInvalid {
				t.Fatalf("wallet %s, key %s, expected local %t: %v", domain, key, want, err)
			}
		}
		for home := range net.nodes {
			for _, actor := range roster.Actors(home) {
				info, err := net.client.WalletView(ctx, actor)
				if err != nil {
					t.Fatal(err)
				}
				for domain := range net.nodes {
					material(domain, "actor/"+actor, domain == home)
					if info.Role != "issuer" && info.Role != "root" {
						material(domain, "credential/"+info.DID+"-1", domain == home)
						material(domain, "presentation/"+info.DID+"-1", domain != "T")
					}
				}
			}
		}
		if roster == procurement.SingleBuyer {
			material("B", "actor/B2", false)
			if _, err := net.client.CreatePath(ctx, "unexpected", protocol.ResourcePreauth, 100000, 3, "B2"); protocol.CodeOf(err) != protocol.Unauthorized {
				t.Fatalf("second buyer accepted: %v", err)
			}
		}
	}
}

func TestProcurementAndSecurityBoundaries(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	client, gateway := net.client, net.gateway
	if _, err := client.CreatePath(ctx, authorityTask, protocol.DomainAuthority, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	if _, err := net.nodes["A"].Quote(ctx, "B1", resourceTask, "P1", 1); protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatalf("A signed as an actor from B: %v", err)
	}
	quoteRequest := protocol.AccessRequest{TaskID: resourceTask, Action: procurement.QuoteRead, Attributes: map[string]any{"productId": "P1", "quantity": 1}}
	for _, task := range []string{resourceTask, authorityTask} {
		for _, product := range []string{"P1", "P2"} {
			quotation, err := client.Quote(ctx, "B1", task, product, 1)
			if err != nil || quotation.Quote == nil {
				t.Fatalf("%s %s quote: %v", task, product, err)
			}
			if quotation.Decision.BlockNumber != 42 || quotation.Decision.CreatedAt != now.Unix() || quotation.Quote.Expires != now.Unix()+30 {
				t.Fatalf("quote did not use gateway clock and verification marker: %+v", quotation)
			}
			output, err := client.Order(ctx, "B1", task, quotation.Quote.ID)
			if product == "P1" {
				if err != nil || output.Order == nil || output.Order.Total != 80000 {
					t.Fatalf("800 order: %+v %v", output, err)
				}
			} else {
				if protocol.CodeOf(err) != protocol.PolicyDenied || output.Decision.Reason != procurement.AmountLimitExceeded || output.Order != nil {
					t.Fatalf("1200 order: %+v %v", output, err)
				}
				verified, err := client.DecisionByID(ctx, output.ID)
				if err != nil || verified.Code != protocol.PolicyDenied || verified.Allow || verified.Actor == "" || verified.RequestHash == "" {
					t.Fatalf("verified policy denial lost its buyer or request hash: %v", err)
				}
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
		e, err := client.Evidence(ctx, "B1", quoteRequest, nil)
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
	audit, err := client.DecisionByID(ctx, denied.ID)
	check(t, "ALLOW", err)
	if audit.ID != denied.ID || audit.Actor != "" {
		t.Fatal("missing operator refusal")
	}
	t.Run("missing assignments do not reserve challenges", func(t *testing.T) {
		for _, quote := range []func(context.Context, string, string, string, int64) (procurement.Execution, error){client.Quote, net.nodes["B"].Quote} {
			for range 64 {
				_, err := quote(ctx, "B1", "unassigned", "P1", 1)
				check(t, protocol.PathInvalid, err)
			}
			_, err := quote(ctx, "B1", resourceTask, "P1", 1)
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
	// SG4 uses dynamic ancestor state.
	g1 := resourceTask + "-G1"
	check(t, "ALLOW", client.GrantStatus(ctx, g1, protocol.Suspended))
	inactive, err := gateway.Execute(ctx, proof())
	check(t, protocol.AncestorInactive, err)
	if inactive.Decision.Reason != protocol.Suspended || inactive.Decision.FailedObject != g1 || inactive.Decision.VerifiedDisclosures != nil {
		t.Fatalf("inactive grant audit: %+v", inactive.Decision)
	}
	check(t, "ALLOW", client.GrantStatus(ctx, g1, protocol.Active))
	// SG5 uses the quote owner, not the caller's claimed price.
	quote, err := client.Quote(ctx, "B1", resourceTask, "P2", 1)
	check(t, "ALLOW", err)
	_, err = client.Order(ctx, "B1", resourceTask, "altered")
	check(t, protocol.Unauthorized, err)
	// SG6 evaluates the latest C risk before committing.
	check(t, protocol.InvalidSchema, client.SetTaskRisk(ctx, resourceTask, "FROZEN"))
	initial, err := client.ObserveTask(ctx, resourceTask)
	if err != nil || initial.Risk != procurement.Normal || quote.Risk != procurement.Normal {
		t.Fatalf("unexpected default risk: view=%q decision=%q err=%v", initial.Risk, quote.Risk, err)
	}
	check(t, "ALLOW", client.SetTaskRisk(ctx, resourceTask, procurement.Elevated))
	elevated, err := client.Order(ctx, "B1", resourceTask, quote.Quote.ID)
	check(t, protocol.PolicyDenied, err)
	if elevated.Decision.Reason != "TASK_RISK_ELEVATED" || !slices.Equal(elevated.Decision.VerifiedDisclosures, []string{"domain", "role"}) {
		t.Fatalf("elevated order audit: %+v", elevated.Decision)
	}
	_, err = client.Quote(ctx, "B1", resourceTask, "P1", 1)
	check(t, "ALLOW", err)
	check(t, "ALLOW", client.SetTaskRisk(ctx, resourceTask, procurement.Blocked))
	_, err = client.Quote(ctx, "B1", resourceTask, "P1", 1)
	check(t, protocol.PolicyDenied, err)
	count, err := client.OrderCount(ctx)
	if err != nil || count != 2 {
		t.Fatalf("order count %d: %v", count, err)
	}

	t.Run("task evidence is isolated and reports ledger failure", func(t *testing.T) {
		task, err := client.ObserveTask(ctx, resourceTask)
		if err != nil || task.Risk != procurement.Blocked || len(task.Grants) != 3 ||
			!slices.ContainsFunc(task.Grants, func(grant protocol.Grant) bool {
				return grant.ParentID != "" && grant.Rights.Constraints["business.amount"].Max != nil
			}) {
			t.Fatalf("selected task omitted risk or grant topology: %+v %v", task, err)
		}
		if task.Rights.Constraints["business.amount"].Max == nil || *task.Rights.Constraints["business.amount"].Max != 100000 || len(task.Evidence) == 0 {
			t.Fatal("missing amount limit or audit")
		}
		orders := 0
		for _, entry := range task.Evidence {
			if entry.TaskID != resourceTask || entry.Quote != nil {
				t.Fatal("unexpected quote or other task in decision evidence")
			}
			if order := entry.Order; order != nil {
				orders++
				if !entry.Allow || entry.Action != procurement.OrderCreate || order.TaskID != entry.TaskID ||
					order.Actor != entry.Actor || order.RequestHash != entry.RequestHash {
					t.Fatalf("mismatched order evidence: %+v", entry)
				}
			}
		}
		if orders != 1 {
			t.Fatalf("expected one confirmed order for this task, got %d", orders)
		}
		net.nodes["C"].Ledger = unavailableLedger{net.ledger}
		defer func() { net.nodes["C"].Ledger = net.ledger }()
		_, err = client.ObserveTask(ctx, resourceTask)
		check(t, protocol.StateUnavailable, err)
	})

	t.Run("gateway contract", func(t *testing.T) { checkGatewayContract(t, client, gateway.Gateway) })
	t.Run("domain authority replacement", func(t *testing.T) {
		ctx := t.Context()
		if err := client.SetDomainAuthority(ctx, "A", "A1"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := client.SetDomainAuthority(context.WithoutCancel(ctx), "A", "A0"); err != nil {
				t.Error(err)
			}
		})
		_, err := client.Quote(ctx, "B1", authorityTask, "P1", 1)
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("previous authority path: %v", err)
		}
		if err := client.IssueRootGrant(ctx, authorityTask, "old-authority", "A0", "A1", 2); protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("old signer: %v", err)
		}
		_, err = client.CreatePath(ctx, "previous-authority-issuance", protocol.DomainAuthority, 100000, 3, "B1")
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("authority cannot delegate to itself: %v", err)
		}
	})
	t.Run("resource authority withdrawal", func(t *testing.T) {
		if err := client.SetDomainAuthority(t.Context(), "C", ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := client.SetDomainAuthority(context.WithoutCancel(t.Context()), "C", "C0"); err != nil {
				t.Error(err)
			}
		})
		_, err = client.Quote(t.Context(), "B1", resourceTask, "P1", 1)
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("existing resource path after authority withdrawal: %v", err)
		}
		err = client.IssueRootGrant(t.Context(), resourceTask, "withdrawn-resource-root", "C0", "A1", 2)
		if protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("new root from withdrawn resource authority: %v", err)
		}
	})
	t.Run("signed department constraints", func(t *testing.T) { checkDisclosedDepartment(t, net) })
	t.Run("order retries", func(t *testing.T) { checkOrderRetries(t, net, &now) })
}
