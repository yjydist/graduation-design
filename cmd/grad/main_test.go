package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"grad/internal/chaincode"
	"grad/internal/lifecycle"
	"grad/internal/protocol"
	"grad/internal/service"
	"grad/internal/store"

	"github.com/hyperledger/fabric-chaincode-go/v2/shim"
	"github.com/hyperledger/fabric-protos-go-apiv2/msp"
	"github.com/spf13/cobra"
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

func TestInspectTrustChainGrantTreeAndDecisions(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	ledger := &memoryLedger{state: make(map[string][]byte), creators: make(map[protocol.Management][]byte), now: now}
	cluster := &service.Cluster{
		Stores:   make(map[string]service.WalletStore),
		Ports:    map[string]int{"T": 18100, "A": 18101, "B": 18102, "C": 18103},
		Managers: make(map[string]protocol.Management),
		Ledger:   ledger,
		Clock:    func() time.Time { return now },
	}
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
	for actor, domain := range map[string]string{
		"T": "T", "IA": "A", "IB": "B", "IC": "C",
		"A0": "A", "A1": "A", "B0": "B", "B1": "B", "B2": "B", "C0": "C",
	} {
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
	root, _, err := cluster.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ledger.registry = chaincode.Registry{Root: root}
	if err := cluster.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		code := "ALLOW"
		if i == 11 {
			code = protocol.AmountLimitExceeded
		}
		if err := cluster.GatewayStore.RecordDecision(ctx, service.Decision{
			ID:        fmt.Sprintf("dec-%02d", i),
			Actor:     fmt.Sprintf("actor-%02d", i),
			TaskID:    service.ResourceTask,
			Action:    protocol.OrderCreate,
			Allow:     code == "ALLOW",
			Code:      code,
			CreatedAt: now.Unix() + int64(i),
		}); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetContext(ctx)
	if err := inspect(cmd, &lifecycle.App{Cluster: cluster}, nil); err != nil {
		t.Fatal(err)
	}
	rendered := out.String()
	for _, want := range []string{
		"T\n+-- IA\n",
		"|   +-- A1 did:web:127.0.0.1%3A18101:subjects:A1\n",
		"+-- IB\n",
		"|   +-- B1 did:web:127.0.0.1%3A18102:subjects:B1\n",
		"+-- IC\n",
		"|   +-- C0 did:web:127.0.0.1%3A18103:subjects:C0\n",
		"procurement-resource RESOURCE_PREAUTH\n",
		"procurement-authority DOMAIN_AUTHORITY\n",
		"+-- procurement-resource-G0 ACTIVE rev=1 ",
		"    +-- procurement-resource-G1 ACTIVE rev=1 ",
		"        +-- procurement-resource-G2 ACTIVE rev=1 ",
		"ACTOR\tACTION\tCODE\n",
		"actor-11\torder.create\tAMOUNT_LIMIT_EXCEEDED\n",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("inspect output missing %q:\n%s", want, rendered)
		}
	}
	// Decision table must show only the 10 most recent rows.
	if strings.Contains(rendered, "actor-01\t") || strings.Contains(rendered, "actor-00\t") {
		t.Fatalf("inspect output did not cap decision table at 10 rows:\n%s", rendered)
	}
}

func TestWriteUpSummaryIncludesConsoleOnlyForPersistentInstances(t *testing.T) {
	manager := lifecycle.Manager{Root: "/workspace"}
	persistent := lifecycle.Instance{Name: "demo", Channel: protocol.Channel, FabricBase: 17000, HTTPBase: 18100}
	var persistentOut bytes.Buffer
	writeUpSummary(&persistentOut, manager, persistent)
	for _, want := range []string{
		"实例 demo | authchannel | Fabric 17000-17007\n",
		"T  http://127.0.0.1:18100\n",
		"C  http://127.0.0.1:18103\n",
		"控制台 http://127.0.0.1:18104\n",
		"MCP 配置 /workspace/.local/instances/demo/mcp.json\n",
	} {
		if !strings.Contains(persistentOut.String(), want) {
			t.Fatalf("persistent summary missing %q:\n%s", want, persistentOut.String())
		}
	}

	ephemeral := lifecycle.Instance{Name: "verify-a1", Ephemeral: true, Channel: protocol.Channel, FabricBase: 17200, HTTPBase: 18300}
	var ephemeralOut bytes.Buffer
	writeUpSummary(&ephemeralOut, manager, ephemeral)
	if strings.Contains(ephemeralOut.String(), "控制台 ") {
		t.Fatalf("ephemeral summary must omit console URL:\n%s", ephemeralOut.String())
	}
	if !strings.Contains(ephemeralOut.String(), "MCP 配置 /workspace/.local/instances/verify-a1/mcp.json\n") {
		t.Fatalf("ephemeral summary missing MCP config path:\n%s", ephemeralOut.String())
	}
}
