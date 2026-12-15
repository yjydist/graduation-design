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
