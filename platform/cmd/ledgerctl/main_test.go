package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"grad/platform/internal/testutil/fabricfixture"
	platformseed "grad/platform/seed"
	"grad/protocol/registry"
)

func TestLedgerctlHelpListsAllSevenSubcommands(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := newRootCmd(strings.NewReader(""), &out, &errOut)

	expected := []string{"deploy", "seed", "check", "inspect", "invoke", "operation", "mcp"}
	var registered []string
	for _, sub := range cmd.Commands() {
		registered = append(registered, sub.Name())
	}
	assert.ElementsMatch(t, expected, registered)

	cmd.SetArgs([]string{"--help"})
	require.NoError(t, cmd.Execute())

	help := out.String()
	for _, sub := range expected {
		assert.Contains(t, help, sub)
	}
}

func TestLedgerctlFlagValidationAndErrors(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "unknown subcommand",
			args:    []string{"nonexistent"},
			wantErr: "unknown command",
		},
		{
			name:    "invalid non-positive timeout",
			args:    []string{"--timeout", "0s", "seed"},
			wantErr: "invalid --timeout",
		},
		{
			name:    "invoke missing required flags",
			args:    []string{"invoke", "--key", "op-1"},
			wantErr: `required flag(s) "input", "method", "role" not set`,
		},
		{
			name:    "operation missing key",
			args:    []string{"operation"},
			wantErr: `required flag(s) "key" not set`,
		},
		{
			name:    "inspect missing block",
			args:    []string{"inspect"},
			wantErr: `required flag(s) "block" not set`,
		},
		{
			name:    "inspect negative block",
			args:    []string{"inspect", "--block", "-5"},
			wantErr: "inspect requires --block",
		},
		{
			name:    "deploy rejects unexpected positional arg",
			args:    []string{"deploy", "extra"},
			wantErr: "unknown command",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			cmd := newRootCmd(strings.NewReader(""), &out, &errOut)
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			assert.Empty(t, out.String())
		})
	}
}

func TestLedgerctlPartialReportUsesDiagnosticStream(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := newRootCmd(strings.NewReader(""), &out, &errOut)
	cause := errors.New("operation interrupted")
	report := struct{ TxID string }{TxID: "original-tx"}
	require.ErrorIs(t, writeCommandReport(cmd, &report, cause), cause)
	assert.Empty(t, out.String())
	assert.JSONEq(t, `{"TxID":"original-tx"}`, errOut.String())
}

func TestLedgerctlMCPStdioHandshakeInProcessAndCommandTransport(t *testing.T) {
	inst, deployment := fabricfixture.NewOfflineInstance(t)
	f, err := platformseed.PrepareFixtures(inst, deployment, nil)
	require.NoError(t, err)
	dir := inst.Dir()
	expectedTools := []string{
		"inspect_wallet",
		"delegate_grant",
		"replace_grant",
		"request_quote",
		"create_order",
		"reconcile_order",
	}
	var pipeSchemas map[string]any
	var pipeInspection []byte

	t.Run("in-process io.Pipe stdio loop", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		c2sR, c2sW := io.Pipe()
		s2cR, s2cW := io.Pipe()
		var errOut bytes.Buffer

		cmd := newRootCmd(c2sR, s2cW, &errOut)
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"mcp", "--dir", dir, "--offline", "--gateway", "https://c.local"})

		done := make(chan error, 1)
		go func() {
			defer s2cW.Close()
			done <- cmd.Execute()
		}()

		client := mcp.NewClient(&mcp.Implementation{Name: "ledgerctl-test", Version: "v1.0.0"}, nil)
		session, err := client.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
		require.NoError(t, err)

		toolsResp, err := session.ListTools(ctx, &mcp.ListToolsParams{})
		require.NoError(t, err)
		var got []string
		pipeSchemas = make(map[string]any, len(toolsResp.Tools))
		for _, tool := range toolsResp.Tools {
			got = append(got, tool.Name)
			pipeSchemas[tool.Name] = tool.InputSchema
		}
		assert.ElementsMatch(t, expectedTools, got)

		callRes, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "inspect_wallet",
			Arguments: map[string]any{"actor": "B1"},
		})
		require.NoError(t, err)
		raw, err := json.Marshal(callRes)
		require.NoError(t, err)
		assert.Contains(t, string(raw), f.Identities["B1"].ID)
		assert.NotContains(t, string(raw), "PRIVATE KEY")
		pipeInspection = raw

		require.NoError(t, session.Close())
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("ledgerctl mcp goroutine did not terminate")
		}
	})

	t.Run("real subprocess CommandTransport", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		bin := filepath.Join(t.TempDir(), "ledgerctl")
		buildOut, err := exec.CommandContext(ctx, "go", "build", "-o", bin, ".").CombinedOutput()
		require.NoError(t, err, "build ledgerctl: %s", buildOut)

		client := mcp.NewClient(&mcp.Implementation{Name: "ledgerctl-cmd-test", Version: "v1.0.0"}, nil)
		session, err := client.Connect(ctx, &mcp.CommandTransport{
			Command: exec.CommandContext(ctx, bin, "mcp", "--dir", dir, "--offline", "--gateway", "https://c.local"),
		}, nil)
		require.NoError(t, err)

		toolsResp, err := session.ListTools(ctx, &mcp.ListToolsParams{})
		require.NoError(t, err)
		var got []string
		for _, tool := range toolsResp.Tools {
			got = append(got, tool.Name)
			assert.Equal(t, pipeSchemas[tool.Name], tool.InputSchema)
		}
		assert.ElementsMatch(t, expectedTools, got)
		inspection, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "inspect_wallet", Arguments: map[string]any{"actor": "B1"},
		})
		require.NoError(t, err)
		raw, err := json.Marshal(inspection)
		require.NoError(t, err)
		assert.JSONEq(t, string(pipeInspection), string(raw))
		invalid, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "delegate_grant",
			Arguments: map[string]any{
				"issuerActor": "A1", "parentGrantId": "G1", "maxAmountMinor": 0, "remainingDepth": 0,
			},
		})
		require.NoError(t, err)
		require.True(t, invalid.IsError)
		raw, err = json.Marshal(invalid)
		require.NoError(t, err)
		assert.Contains(t, string(raw), registry.ErrCodeInvalidSchema)
		require.NoError(t, session.Close())

		t.Run("SIGTERM with stdin open", func(t *testing.T) {
			childCtx, stop := context.WithTimeout(t.Context(), 10*time.Second)
			defer stop()
			child := exec.CommandContext(childCtx, bin, "mcp", "--dir", dir, "--offline")
			stdin, err := child.StdinPipe()
			require.NoError(t, err)
			stdout, err := child.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, child.Start())
			done := make(chan struct{})
			defer func() {
				stop()
				<-done
			}()
			var waitErr error
			go func() {
				waitErr = child.Wait()
				close(done)
			}()

			signalClient := mcp.NewClient(&mcp.Implementation{Name: "ledgerctl-signal-test", Version: "v1"}, nil)
			signalSession, err := signalClient.Connect(childCtx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
			require.NoError(t, err)
			defer signalSession.Close()
			_, err = signalSession.ListTools(childCtx, nil)
			require.NoError(t, err)
			require.NoError(t, child.Process.Signal(syscall.SIGTERM))

			select {
			case <-done:
				require.NoError(t, waitErr)
			case <-time.After(4 * time.Second):
				t.Fatal("ledgerctl did not shut down while stdin remained open")
			}
		})
		t.Run("SIGTERM while stdout is backpressured", func(t *testing.T) {
			testMCPSignalWhileOutputBlocked(t, bin, dir)
		})
	})
}

func testMCPSignalWhileOutputBlocked(t *testing.T, bin, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stdout, writer, err := os.Pipe()
	require.NoError(t, err)
	defer stdout.Close()
	defer writer.Close()
	fd := writer.Fd()
	child := exec.CommandContext(ctx, bin, "mcp", "--dir", dir, "--offline")
	child.Stdout = writer
	stdin, err := child.StdinPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = child.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	requests := json.NewEncoder(stdin)
	require.NoError(t, requests.Encode(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "ledgerctl-backpressure-test", "version": "1"},
		},
	}))
	require.NoError(t, stdout.SetReadDeadline(time.Now().Add(5*time.Second)))
	line, err := bufio.NewReader(stdout).ReadBytes('\n')
	require.NoError(t, err)
	var response map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(line, &response))
	require.NotEmpty(t, response["result"])
	require.NoError(t, requests.Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}))

	// Fill the same OS pipe the child uses and leave its read end open.
	flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	require.NoError(t, err)
	require.NoError(t, unix.SetNonblock(int(fd), true))
	var fill [512]byte
	for {
		if _, err := unix.Write(int(fd), fill[:]); err != nil {
			require.ErrorIs(t, err, unix.EAGAIN)
			break
		}
	}
	_, err = unix.FcntlInt(fd, unix.F_SETFL, flags)
	require.NoError(t, err)
	require.NoError(t, requests.Encode(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}))
	time.Sleep(250 * time.Millisecond)
	require.NoError(t, child.Process.Signal(syscall.SIGTERM))
	select {
	case <-done:
		require.NoError(t, waitErr)
	case <-time.After(3 * time.Second):
		t.Fatal("ledgerctl did not shut down while stdout was blocked")
	}
}
