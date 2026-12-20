package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		{"up", "--ephemeral", "--open"}, {"up", "--open", "--name", "verify", "--ephemeral"},
		{"exp", "--model=m"}, {"exp", "--openai-endpoint=http://localhost"},
		{"exp", "--model=m", "--openai-endpoint=http://localhost", "--suite=Exp-4"},
	} {
		root := command(manager)
		root.SetArgs(args)
		if err := root.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "--") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	if _, err := os.Stat(manager.Dir("")); !os.IsNotExist(err) {
		t.Fatalf("invalid command touched instance directory: %v", err)
	}
}

func TestBrowserHandoff(t *testing.T) {
	bin := t.TempDir()
	for _, program := range []string{"open", "xdg-open"} {
		// A desktop launcher can echo its arguments on failure.
		script := "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = \"$EXPECTED\" ] || exit 2\necho \"$1\" >&2\nexit \"$STATUS\"\n"
		if err := os.WriteFile(filepath.Join(bin, program), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	const address = "http://127.0.0.1:18104/#operator=test-only"
	t.Setenv("EXPECTED", address)
	for _, status := range []string{"0", "1"} {
		t.Setenv("STATUS", status)
		if err := openBrowser(t.Context(), address); (err == nil) != (status == "0") || err != nil && strings.Contains(err.Error(), "test-only") {
			t.Fatalf("unexpected launcher result for exit status %s", status)
		}
	}
}

type inspectRegistry map[string]protocol.Task

func (r inspectRegistry) Read(_ context.Context, key string) ([]byte, error) {
	task, ok := r[key]
	if !ok {
		return nil, protocol.Reject(protocol.PathInvalid, key)
	}
	return json.Marshal(task)
}

func TestInspectTrustChainGrantTreeAndDecisions(t *testing.T) {
	ctx := t.Context()
	wallet, err := store.OpenWallet(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wallet.Close() })
	registry := inspectRegistry{"task/bft-probe": {ID: "bft-probe"}}
	addTask := func(task protocol.Task) {
		t.Helper()
		task.State = protocol.State{Status: protocol.Active, Revision: 1}
		if err := wallet.PutTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		// Cancellation changes only the ledger task. Wallet copies and grant records stay active.
		if task.ID == "procurement-resource" {
			task.State = protocol.State{Status: protocol.Cancelled, Revision: 2}
		}
		registry["task/"+task.ID] = task
	}
	addTask(protocol.Task{ID: "procurement-resource", Mode: protocol.ResourcePreauth})
	addTask(protocol.Task{ID: "procurement-authority", Mode: protocol.DomainAuthority})
	// The task catalog exceeds one protocol response, even in this short listing.
	for i := range 42 {
		addTask(protocol.Task{
			ID: fmt.Sprintf("more-%02d", i), Mode: protocol.ResourcePreauth,
			Rights: protocol.Rights{Resources: []string{strings.Repeat("x", 8192)}},
		})
	}
	// Exercise real wallet pagination. The remaining endpoints supply public projections only.
	peers := &procurement.DomainHTTP{Token: protocol.GenerateNonce(), Client: procurement.LocalHTTPClient()}
	a := &procurement.Scene{Local: framework.Node{Domain: "A", Wallet: wallet, Registry: registry}, Peers: peers}
	mux := http.NewServeMux()
	mux.Handle("/scene/tasks", procurement.HTTPDomain("A", a, nil, peers.Token))
	mux.HandleFunc("/scene/grants", func(w http.ResponseWriter, r *http.Request) {
		var page framework.GrantPage
		if r.URL.Query().Get("task") == "procurement-resource" {
			parent := ""
			for i := range 3 {
				id := fmt.Sprintf("%s-G%d", "procurement-resource", i)
				page.Grants = append(page.Grants, protocol.Grant{
					GrantClaims: protocol.GrantClaims{ID: id, ParentID: parent},
					State:       protocol.State{Status: protocol.Active, Revision: 1},
				})
				parent = id
			}
			if r.URL.Query().Get("after") == "" {
				page.Next = page.Grants[1].ID
				page.Grants = page.Grants[:2]
			} else {
				page.Grants = page.Grants[2:]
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
	if strings.Contains(rendered, "bft-probe") {
		t.Error("ledger-only probe in business task list")
	}
	cmd.SetOut(brokenWriter{})
	if err := inspect(cmd, &lifecycle.App{Scene: cluster}, nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if strings.Contains(rendered, "B2") {
		t.Fatal("default instance exposed the second buyer")
	}
	for _, want := range []string{
		"T\n+-- IA\n",
		"|   +-- A1 did:web:127.0.0.1%3A18101:subjects:A1\n",
		"+-- IB\n",
		"|   +-- B1 did:web:127.0.0.1%3A18102:subjects:B1\n",
		"+-- IC\n",
		"|   +-- C0 did:web:127.0.0.1%3A18103:subjects:C0\n",
		"procurement-resource RESOURCE_PREAUTH CANCELLED\n",
		"procurement-authority DOMAIN_AUTHORITY ACTIVE\n",
		"more-00 RESOURCE_PREAUTH ACTIVE\n",
		"more-41 RESOURCE_PREAUTH ACTIVE\n",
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
	if strings.Contains(persistentOut.String(), "#operator=") {
		t.Fatal("operator session in startup summary")
	}
	for _, want := range []string{
		"实例 demo | authchannel | Fabric 17000-17007\n",
		"T  http://127.0.0.1:18100\n",
		"C  http://127.0.0.1:18103\n",
		"控制台 http://127.0.0.1:18104\n",
		"控制台操作会话 grad console --name demo\n",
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
	for _, summary := range []string{persistentOut.String(), ephemeralOut.String()} {
		if strings.Contains(strings.ToLower(summary), "mcp") || !strings.Contains(summary, "grad scenario run --name") {
			t.Fatalf("unexpected startup summary: %s", summary)
		}
	}
}

func TestScenarioAndGrantCommands(t *testing.T) {
	root := command(lifecycle.Manager{Root: t.TempDir()})
	for _, path := range []string{"scenario run", "grant suspend", "grant resume", "grant revoke"} {
		cmd, args, err := root.Find(strings.Fields(path))
		found := err == nil && len(args) == 0 && cmd.CommandPath() == "grad "+path
		if !found {
			t.Errorf("missing command %s", path)
		}
	}
	for _, path := range []string{"sync-mcp", "grant replace", "risk ste task BLOCKED", "scenario rnu"} {
		root := command(lifecycle.Manager{Root: t.TempDir()})
		root.SetArgs(strings.Fields(path))
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Errorf("%s: expected unknown command, got %v", path, err)
		}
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

func TestExperimentAllocatesItsBuyerRoster(t *testing.T) {
	for suite, want := range map[string]procurement.Roster{
		"Exp-1": procurement.SingleBuyer, "Exp-2": procurement.TwoBuyers,
		"Exp-3": procurement.TwoBuyers, "Exp-4": procurement.SingleBuyer, "all": procurement.TwoBuyers,
	} {
		t.Run(suite, func(t *testing.T) {
			// An empty workspace stops at the missing binary after reservation,
			// before any Fabric service can start.
			m := lifecycle.Manager{Root: t.TempDir()}
			cmd := command(m)
			cmd.SetArgs([]string{"exp", "--suite", suite, "--keep-instance"})
			if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "build/authregistry") {
				t.Fatalf("unexpected startup result: %v", err)
			}
			entries, err := os.ReadDir(m.Dir(""))
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected one allocation: %v", err)
			}
			i, err := m.Load(entries[0].Name())
			if err != nil || !i.Ephemeral || i.Roster != want {
				t.Fatalf("experiment allocation = %+v, %v", i, err)
			}
		})
	}
}

type brokenWriter struct{ short bool }

func (w brokenWriter) Write(p []byte) (int, error) {
	if w.short {
		return len(p) - 1, nil
	}
	return 0, io.ErrClosedPipe
}

func TestOutputFailureAndGroupHelp(t *testing.T) {
	m := lifecycle.Manager{Root: t.TempDir()}
	for _, group := range []string{"grant", "risk", "scenario"} {
		for _, args := range [][]string{{group}, {group, "--help"}} {
			cmd := command(m)
			cmd.SetArgs(args)
			cmd.SetOut(io.Discard)
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatal(args, err)
			}
		}
	}
	for _, short := range []bool{false, true} {
		w := brokenWriter{short}
		want := io.ErrClosedPipe
		if short {
			want = io.ErrShortWrite
		}
		err := writeUpSummary(w, m, lifecycle.Instance{Name: "verify-x"})
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "verify-x") {
			t.Fatal(err)
		}
		cmd := command(m)
		cmd.SetOut(w)
		if err := printResult(cmd, "sample"); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
}

func TestInventoryReportsBrokenOutput(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, short := range []bool{false, true} {
		cmd := command(lifecycle.Manager{Root: dir})
		cmd.SetArgs([]string{"ps"})
		cmd.SetOut(brokenWriter{short})
		want := io.ErrClosedPipe
		if short {
			want = io.ErrShortWrite
		}
		if err := cmd.ExecuteContext(t.Context()); !errors.Is(err, want) {
			t.Fatalf("short %v: %v", short, err)
		}
	}
}

func TestRetiredLifecycleCommandsPreserveData(t *testing.T) {
	m := lifecycle.Manager{Root: t.TempDir()}
	for _, name := range []string{"demo", "demo2"} {
		if err := os.MkdirAll(m.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(m.Dir(name), "instance.json"), []byte("preserve"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range []string{"clean", "clean --ephemeral", "clean --all", "up --name demo2", "up --open --name demo2", "up --ephemeral --name demo", "destroy --name demo", "up --upgrade-chaincode"} {
		root := command(m)
		root.SetArgs(strings.Fields(args))
		if err := root.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	for _, name := range []string{"demo", "demo2"} {
		if raw, err := os.ReadFile(filepath.Join(m.Dir(name), "instance.json")); err != nil || string(raw) != "preserve" {
			t.Fatalf("changed %s: %s, %v", name, raw, err)
		}
	}
	if _, err := os.Stat(filepath.Join(m.Root, ".local", "locks")); !os.IsNotExist(err) {
		t.Fatal("retired commands entered lifecycle")
	}
}
