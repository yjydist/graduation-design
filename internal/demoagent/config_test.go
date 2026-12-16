package demoagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setModel(t *testing.T) {
	t.Helper()
	t.Setenv("LLM_BASE_URL", "http://127.0.0.1:1/v1/")
	t.Setenv("LLM_MODEL", "local-model")
	t.Setenv("LLM_API_KEY", "private-example-value")
}

func TestLocalModelConfiguration(t *testing.T) {
	root := t.TempDir()
	setModel(t)
	os.Unsetenv("LLM_BASE_URL")
	os.Unsetenv("LLM_API_KEY")
	if c := readConfig(root); c.Available || strings.Join(c.Missing, ",") != "LLM_BASE_URL,LLM_API_KEY" {
		t.Fatal("missing settings not reported")
	}
	local := "LLM_BASE_URL='https://example.invalid/v1/'\nLLM_API_KEY=private-example-value\nLLM_MODEL=file\nOTHER=$(touch injected)\n"
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte(local), 0600); err != nil {
		t.Fatal(err)
	}
	c := readConfig(root)
	raw, _ := json.Marshal(c)
	if !c.Available || c.Model != "local-model" || c.base != "https://example.invalid/v1" || c.key != "private-example-value" ||
		strings.Contains(string(raw), "private") || strings.Contains(string(raw), "invalid") {
		t.Fatal("environment precedence or public capability incorrect")
	}
	t.Setenv("LLM_API_KEY", "")
	if readConfig(root).Available {
		t.Fatal("explicit empty key used a local fallback")
	}
}

func TestConfigRejectsInvalidEndpoint(t *testing.T) {
	setModel(t)
	root := t.TempDir()
	for _, base := range []string{"not-a-url", "ftp://x", "https://user:x@example.org/", "http://x/v1/chat/completions",
		"http://x/?k=1", "http://:3", "http://x:/v1", "http://x:65536/v1", "http://x:0/v1", "http://x/v 1"} {
		t.Setenv("LLM_BASE_URL", base)
		if readConfig(root).Issue != "INVALID_ENDPOINT" {
			t.Fatal("accepted malformed root")
		}
	}
	setModel(t)
	t.Setenv("LLM_MODEL", "not valid")
	if readConfig(root).Issue != "INVALID_MODEL" {
		t.Fatal("invalid model accepted")
	}
}

func TestLocalConfigRejectsPartialFile(t *testing.T) {
	root := t.TempDir()
	setModel(t)
	if err := os.Unsetenv("LLM_MODEL"); err != nil {
		t.Fatal(err)
	}
	const assignment = "\nLLM_MODEL=from-file"
	data := "#" + strings.Repeat("x", (1<<20)-1-len(assignment)) + assignment
	path := filepath.Join(root, ".env")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if c := readConfig(root); !c.Available || c.Model != "from-file" {
		t.Fatal("valid configuration at size limit was rejected")
	}
	if err := os.WriteFile(path, []byte(data+"-extended"), 0600); err != nil {
		t.Fatal(err)
	}
	if c := readConfig(root); c.Available || c.Model != "" || c.Issue != "CONFIG_UNREADABLE" {
		t.Fatal("accepted partial model name")
	}
	setModel(t)
	if c := readConfig(root); !c.Available || c.Model != "local-model" {
		t.Fatal("unexpected fallback to local file")
	}
}
