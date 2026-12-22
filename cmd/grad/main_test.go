package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"grad/internal/lifecycle"
)

func TestConsoleHandoff(t *testing.T) {
	bin := t.TempDir()
	for _, program := range []string{"open", "xdg-open"} {
		script := "#!/bin/sh\n[ \"$#\" = 1 ] && [ \"$1\" = \"$EXPECTED\" ] || exit 2\necho \"$1\" >&2\nexit \"$STATUS\"\n"
		if err := os.WriteFile(filepath.Join(bin, program), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	const address = "http://127.0.0.1:18104/#operator=test-only"
	t.Setenv("EXPECTED", address)
	for _, tc := range []struct {
		open   bool
		status string
		show   bool
	}{{true, "0", false}, {true, "1", true}, {false, "0", true}} {
		t.Setenv("STATUS", tc.status)
		var out bytes.Buffer
		if err := announceConsole(t.Context(), &out, address, tc.open); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), address) != tc.show || !strings.Contains(out.String(), "Ctrl+C") {
			t.Errorf("%+v: unexpected handoff %q", tc, out.String())
		}
	}
}

func TestDemoChecksModelBeforeAllocation(t *testing.T) {
	m := lifecycle.Manager{Root: t.TempDir()}
	t.Setenv("LLM_MODEL", "")
	t.Setenv("LLM_BASE_URL", "")
	t.Setenv("LLM_API_KEY", "absent-model-secret")
	cmd := command(m)
	cmd.SetArgs([]string{"up", "--open"})
	err := cmd.ExecuteContext(t.Context())
	if err == nil || !strings.Contains(err.Error(), "LLM_MODEL") || !strings.Contains(err.Error(), "LLM_BASE_URL") || strings.Contains(err.Error(), "absent-model-secret") {
		t.Fatalf("unexpected preflight error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.Root, ".local")); !os.IsNotExist(err) {
		t.Fatalf("invalid configuration touched workspace: %v", err)
	}
}

func TestForegroundOnly(t *testing.T) {
	m := lifecycle.Manager{Root: t.TempDir()}
	root := command(m)
	if cmds := root.Commands(); len(cmds) != 2 || cmds[0].Name() != "exp" || cmds[1].Name() != "up" {
		t.Fatalf("unexpected commands: %v", cmds)
	}
	for _, args := range []string{"up --open --ephemeral", "up --name demo", "serve", "destroy --name demo", "exp --keep-instance", "exp --out reports"} {
		cmd := command(m)
		cmd.SetArgs(strings.Fields(args))
		if err := cmd.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	if _, err := os.Stat(filepath.Join(m.Root, ".local")); !os.IsNotExist(err) {
		t.Fatalf("invalid commands touched workspace: %v", err)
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
