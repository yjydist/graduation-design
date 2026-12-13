package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"grad/internal/framework"
	"grad/internal/lifecycle"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"

	"github.com/spf13/cobra"
)

func TestRejectIncompleteCommandsBeforeSetup(t *testing.T) {
	manager := lifecycle.Manager{Root: t.TempDir()}
	for _, args := range [][]string{
		{"destroy"}, {"destroy", "--name="},
		{"exp", "--model=m"}, {"exp", "--openai-endpoint=http://localhost"},
		{"exp", "--model=m", "--openai-endpoint=http://localhost", "--suite=Exp-4"},
	} {
		root := command(manager)
		root.SetArgs(args)
		if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "--") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}

func TestInspectTrustChainGrantTreeAndDecisions(t *testing.T) {
	ctx := t.Context()
	wallet, err := store.OpenWallet(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wallet.Close() })
	for _, task := range []protocol.Task{
		{ID: procurement.ResourceTask, Mode: protocol.ResourcePreauth},
		{ID: procurement.AuthorityTask, Mode: protocol.DomainAuthority},
	} {
		if err := wallet.PutTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	// The task catalog exceeds one protocol response, even in this short listing.
	for i := range 42 {
		if err := wallet.PutTask(ctx, protocol.Task{
			ID: fmt.Sprintf("more-%02d", i), Mode: protocol.ResourcePreauth,
			Rights: protocol.Rights{Resources: []string{strings.Repeat("x", 8192)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Exercise real wallet pagination. The remaining endpoints supply public projections only.
	peers := &procurement.DomainHTTP{Token: protocol.GenerateNonce(), Client: procurement.LocalHTTPClient()}
	a := &procurement.Scene{Local: framework.Node{Domain: "A", Wallet: wallet}, Peers: peers}
	mux := http.NewServeMux()
	mux.Handle("/scene/tasks", procurement.HTTPDomain("A", a, nil, peers.Token, nil))
	mux.HandleFunc("/scene/grants", func(w http.ResponseWriter, r *http.Request) {
		var page framework.GrantPage
		if r.URL.Query().Get("task") == procurement.ResourceTask {
			parent := ""
			for i := range 3 {
				id := fmt.Sprintf("%s-G%d", procurement.ResourceTask, i)
				page.Grants = append(page.Grants, protocol.Grant{
					GrantClaims: protocol.GrantClaims{ID: id, ParentID: parent},
					State:       protocol.State{Status: protocol.Active, Revision: 1},
				})
				parent = id
			}
		}
		json.NewEncoder(w).Encode(page)
	})
	mux.HandleFunc("/decisions", func(w http.ResponseWriter, _ *http.Request) {
		var rows []framework.Decision
		for i := 11; i >= 0; i-- {
			rows = append(rows, framework.Decision{Actor: fmt.Sprintf("actor-%02d", i), Action: procurement.OrderCreate, Code: "ALLOW"})
		}
		rows[0].Code, rows[0].Reason = protocol.PolicyDenied, procurement.AmountLimitExceeded
		json.NewEncoder(w).Encode(rows)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	peers.Base = map[string]string{"A": server.URL, "C": server.URL}
	cluster := &procurement.Scene{Peers: peers, Ports: map[string]int{"A": 18101, "B": 18102, "C": 18103}}

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetContext(ctx)
	if err := inspect(cmd, &lifecycle.App{Scene: cluster}, nil); err != nil {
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
		"more-00 RESOURCE_PREAUTH\n",
		"more-41 RESOURCE_PREAUTH\n",
		"+-- procurement-resource-G0 ACTIVE rev=1 ",
		"    +-- procurement-resource-G1 ACTIVE rev=1 ",
		"        +-- procurement-resource-G2 ACTIVE rev=1 ",
		"ACTOR\tACTION\tCODE\tREASON\n",
		"actor-11\torder.create\tPOLICY_DENIED\tAMOUNT_LIMIT_EXCEEDED\n",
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
		"控制台操作会话 grad console --name demo\n",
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

func TestExperimentSamplingFlags(t *testing.T) {
	manager := lifecycle.Manager{Root: t.TempDir()}
	experiment, _, err := command(manager).Find([]string{"exp"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"samples": 20, "revocation-rounds": 10} {
		got, err := experiment.Flags().GetInt(name)
		if err != nil || got != want {
			t.Fatalf("--%s defaults to %d, %v, want %d", name, got, err, want)
		}
		for _, value := range []string{"0", "-1"} {
			root := command(manager)
			root.SetArgs([]string{"exp", "--" + name + "=" + value})
			if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "--"+name+" must be at least 1") {
				t.Fatalf("--%s=%s returned %v", name, value, err)
			}
		}
	}
}
