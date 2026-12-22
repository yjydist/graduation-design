// Package demoagent runs one bounded procurement session in the buyer domain.
package demoagent

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

// Capability is the only model configuration visible outside B.
type Capability struct {
	Available bool   `json:"available"`
	Model     string `json:"model,omitempty"`
}

// Config is loaded before deploying Fabric. Credentials stay private to B.
type Config struct {
	base, model, key string
}

func Load(root string) (Config, error) {
	values := map[string]string{}
	names := []string{"LLM_BASE_URL", "LLM_MODEL", "LLM_API_KEY"}
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			values[name] = strings.TrimSpace(value)
		}
	}
	var c Config
	if len(values) < len(names) {
		if err := readLocal(filepath.Join(root, ".env"), values); err != nil {
			return c, errors.New("请检查仓库根目录的 .env 是否可读且不超过 1 MiB")
		}
	}
	var missing []string
	for _, name := range names {
		if values[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return c, fmt.Errorf("演示缺少 %s, 请设置环境变量或填写仓库根目录的 .env, 再运行 mise run demo", strings.Join(missing, ", "))
	}
	if strings.IndexFunc(values["LLM_API_KEY"], func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return c, errors.New("请检查 LLM_API_KEY, 密钥不能包含空白或控制字符")
	}
	c.base = strings.TrimRight(values["LLM_BASE_URL"], "/")
	u, err := url.Parse(c.base)
	invalidEndpoint := errors.New("请检查 LLM_BASE_URL, 例如 http://127.0.0.1:8080/v1, 不要附加 /chat/completions")
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(c.base, " ?#") || strings.HasSuffix(u.Host, ":") || strings.HasSuffix(u.Path, "/chat/completions") {
		return Config{}, invalidEndpoint
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return Config{}, invalidEndpoint
		}
	}
	model := values["LLM_MODEL"]
	if len(model) > 200 || strings.ContainsAny(model, " \r\n\t\x00") || strings.HasPrefix(model, "-") || model == values["LLM_API_KEY"] {
		return Config{}, errors.New("请检查 LLM_MODEL, 使用模型服务的模型标识")
	}
	c.model, c.key = model, values["LLM_API_KEY"]
	return c, nil
}

// Read only literal assignments. Even an empty process value takes precedence.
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
