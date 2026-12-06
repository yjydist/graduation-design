package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func (m Manager) ready(ctx context.Context, i Instance) bool {
	return protocolsReady(ctx, i) && (i.Ephemeral || portReady(ctx, i.Name, i.ConsolePort()))
}

func protocolsReady(ctx context.Context, i Instance) bool {
	for _, port := range i.Ports() {
		if !portReady(ctx, i.Name, port) {
			return false
		}
	}
	return true
}

func portReady(ctx context.Context, name string, port int) bool {
	client := http.Client{Timeout: 500 * time.Millisecond,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK && resp.Header.Get("X-Grad-Instance") == name
}

func (m Manager) startService(ctx context.Context, i Instance) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	logfile, err := os.OpenFile(filepath.Join(m.Dir(i.Name), "serve.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer logfile.Close()
	cmd := exec.Command(executable, "serve", "--name", i.Name)
	cmd.Dir = m.Root
	cmd.Stdout, cmd.Stderr = logfile, logfile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	defer cmd.Process.Release()
	if err := writeFile(filepath.Join(m.Dir(i.Name), "serve.pid"), []byte(strconv.Itoa(pid)), 0o600); err != nil {
		cmd.Process.Signal(syscall.SIGTERM)
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for !m.ready(wait, i) {
		select {
		case <-wait.Done():
			cmd.Process.Signal(syscall.SIGTERM)
			return fmt.Errorf("service did not become ready, see %s: %w", logfile.Name(), wait.Err())
		case <-ticker.C:
		}
	}
	return nil
}

func (m Manager) stopService(ctx context.Context, name string) error {
	path := filepath.Join(m.Dir(name), "serve.pid")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid < 2 {
		return fmt.Errorf("invalid service PID for %s", name)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer process.Release()
	current, err := m.run(ctx, "ps", []string{"-p", strconv.Itoa(pid), "-o", "command="})
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(current)), " serve --name "+name) {
		return os.Remove(path)
	}
	if err = process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err = m.run(wait, "ps", []string{"-p", strconv.Itoa(pid), "-o", "command="})
		if err != nil || !strings.HasSuffix(strings.TrimSpace(string(current)), " serve --name "+name) {
			return os.Remove(path)
		}
		select {
		case <-wait.Done():
			return wait.Err()
		case <-ticker.C:
		}
	}
}
