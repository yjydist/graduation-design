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
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "LLM_BASE_URL, LLM_API_KEY") {
		t.Fatal("missing settings not reported")
	}
	local := "LLM_BASE_URL='https://example.invalid/v1/'\nLLM_API_KEY=private-example-value\nLLM_MODEL=file\nOTHER=$(touch injected)\n"
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte(local), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(root)
	raw, _ := json.Marshal(c)
	if err != nil || c.model != "local-model" || c.base != "https://example.invalid/v1" || c.key != "private-example-value" ||
		strings.Contains(string(raw), "private") || strings.Contains(string(raw), "invalid") {
		t.Fatal("environment precedence or public capability incorrect")
	}
	t.Setenv("LLM_API_KEY", "")
	if _, err := Load(root); err == nil {
		t.Fatal("explicit empty key used a local fallback")
	}
}

func TestInvalidKeysFailBeforeStartup(t *testing.T) {
	setModel(t)
	root := t.TempDir()
	for _, key := range []string{"private\r\nvalue", "private\x01value", "private value"} {
		t.Setenv("LLM_API_KEY", key)
		if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "LLM_API_KEY") || strings.Contains(err.Error(), "private") {
			t.Fatal("malformed key accepted or disclosed")
		}
	}
	os.Unsetenv("LLM_API_KEY")
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte(`LLM_API_KEY="   "`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root); err == nil {
		t.Fatal("quoted whitespace accepted as key")
	}
}

func TestConfigRejectsInvalidEndpoint(t *testing.T) {
	setModel(t)
	root := t.TempDir()
	for _, base := range []string{"not-a-url", "ftp://x", "https://user:x@example.org/", "http://x/v1/chat/completions",
		"http://x/?k=1", "http://:3", "http://x:/v1", "http://x:65536/v1", "http://x:0/v1", "http://x/v 1"} {
		t.Setenv("LLM_BASE_URL", base)
		if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "LLM_BASE_URL") {
			t.Fatal("accepted malformed root")
		}
	}
	setModel(t)
	t.Setenv("LLM_MODEL", "not valid")
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "LLM_MODEL") {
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
	if c, err := Load(root); err != nil || c.model != "from-file" {
		t.Fatal("valid configuration at size limit was rejected")
	}
	if err := os.WriteFile(path, []byte(data+"-extended"), 0600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(root); err == nil || c.model != "" || !strings.Contains(err.Error(), ".env") {
		t.Fatal("accepted partial model name")
	}
	setModel(t)
	if c, err := Load(root); err != nil || c.model != "local-model" {
		t.Fatal("unexpected fallback to local file")
	}
}
