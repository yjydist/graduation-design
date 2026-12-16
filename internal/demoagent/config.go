// Package demoagent runs one bounded procurement session in the buyer domain.
package demoagent

import (
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Capability is the only model configuration visible outside B.
type Capability struct {
	Available bool     `json:"available"`
	Model     string   `json:"model,omitempty"`
	Missing   []string `json:"missing,omitempty"`
	Issue     string   `json:"issue,omitempty"`
}

type config struct {
	Capability
	base, key string
}

func readConfig(root string) config {
	values := map[string]string{}
	names := []string{"LLM_BASE_URL", "LLM_MODEL", "LLM_API_KEY"}
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			values[name] = strings.TrimSpace(value)
		}
	}
	var c config
	if len(values) < len(names) {
		if err := readLocal(filepath.Join(root, ".env"), values); err != nil {
			c.Issue = "CONFIG_UNREADABLE"
			return c
		}
	}
	for _, name := range names {
		if values[name] == "" {
			c.Missing = append(c.Missing, name)
		}
	}
	if len(c.Missing) != 0 {
		return c
	}
	c.base = strings.TrimRight(values["LLM_BASE_URL"], "/")
	u, err := url.Parse(c.base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(c.base, " ?#") || strings.HasSuffix(u.Host, ":") || strings.HasSuffix(u.Path, "/chat/completions") {
		c.Issue = "INVALID_ENDPOINT"
		return c
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			c.Issue = "INVALID_ENDPOINT"
			return c
		}
	}
	model := values["LLM_MODEL"]
	if len(model) > 200 || strings.ContainsAny(model, " \r\n\t\x00") || strings.HasPrefix(model, "-") || model == values["LLM_API_KEY"] {
		c.Issue = "INVALID_MODEL"
		return c
	}
	c.Model, c.key = model, values["LLM_API_KEY"]
	c.Available = true
	return c
}

// Read only literal assignments. An explicitly empty process value disables
// fallback for that key, including when restarting to run without a model.
func readLocal(path string, values map[string]string) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	const maxSize = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return err
	}
	if len(data) > maxSize {
		return errors.New("model configuration exceeds 1 MiB")
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		name, value, ok := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		if !ok || (name != "LLM_BASE_URL" && name != "LLM_MODEL" && name != "LLM_API_KEY") {
			continue
		}
		if _, exists := values[name]; exists {
			continue
		}
		value = strings.TrimSpace(value)
		if n := len(value); n >= 2 && (value[0] == '"' || value[0] == '\'') && value[0] == value[n-1] {
			value = value[1 : n-1]
		}
		values[name] = value
	}
	return nil
}
