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

	"grad/internal/demoagent"
)

func (m Manager) ready(ctx context.Context, i Instance) bool {
	return protocolsReady(ctx, i) && (i.Ephemeral || portHealth(ctx, i, i.ConsolePort(), true))
}

// Recheck health against this allocation before ConsoleURL reads its credentials.
// A failed desktop launch leaves the ready service available for manual use.
func (m Manager) openConsole(ctx context.Context, i Instance) error {
	if !m.ready(ctx, i) {
		return fmt.Errorf("实例 %s 尚未就绪或控制台归属不匹配", i.Name)
	}
	app := App{manager: m, Instance: i}
	address, err := app.ConsoleURL()
	if err != nil {
		return err
	}
	if m.OpenBrowser(ctx, address) != nil {
		m.say(fmt.Sprintf("实例 %s 已就绪, 浏览器未打开. 请手动执行 ./build/grad console --name %s", i.Name, i.Name))
	} else {
		m.say(fmt.Sprintf("实例 %s 已就绪, 已请求浏览器打开操作会话", i.Name))
	}
	return nil
}

func protocolsReady(ctx context.Context, i Instance) bool {
	for _, port := range i.Ports() {
		if !portHealth(ctx, i, port, true) {
			return false
		}
	}
	return true
}

func portHealth(ctx context.Context, i Instance, port int, requireReady bool) bool {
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
	return resp.Header.Get("X-Grad-Allocation") == i.AllocationID() && (!requireReady || resp.StatusCode == http.StatusOK)
}

func (m Manager) startService(ctx context.Context, i Instance) error {
	existing, err := m.servicePID(ctx, i)
	if err != nil {
		return err
	}
	if existing != 0 {
		return m.waitReady(ctx, i)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	logfile, err := os.OpenFile(filepath.Join(m.Dir(i.Name), "serve.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer logfile.Close()
	cmd := exec.Command(executable, "serve", "--name", i.Name, "--allocation", i.AllocationID())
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
	if err := m.waitReady(ctx, i); err != nil {
		cmd.Process.Signal(syscall.SIGTERM)
		return err
	}
	return nil
}

func (m Manager) waitReady(ctx context.Context, i Instance) error {
	wait, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for !m.ready(wait, i) {
		select {
		case <-wait.Done():
			return fmt.Errorf("service did not become ready, see %s: %w", filepath.Join(m.Dir(i.Name), "serve.log"), wait.Err())
		case <-ticker.C:
		}
	}
	return nil
}

// stopInstanceService also guards against foreground processes started by an older binary.
func (m Manager) stopInstanceService(ctx context.Context, i Instance) error {
	if err := m.requireNoForeground(i); err != nil {
		return err
	}
	if err := m.stopService(ctx, i); err != nil {
		return err
	}
	for port := i.HTTPBase; port <= i.ConsolePort(); port++ {
		if portHealth(ctx, i, port, false) {
			return fmt.Errorf("stop foreground domain processes for instance %s first", i.Name)
		}
	}
	return ctx.Err()
}

// servicePID verifies allocation ownership independently of HTTP or Fabric health.
func (m Manager) servicePID(ctx context.Context, i Instance) (int, error) {
	path := filepath.Join(m.Dir(i.Name), "serve.pid")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid < 2 {
		return 0, fmt.Errorf("invalid service PID for %s", i.Name)
	}
	running, err := m.serviceMatches(ctx, i, pid)
	if err != nil {
		return 0, err
	}
	if !running {
		return 0, os.Remove(path)
	}
	return pid, nil
}

func (m Manager) stopService(ctx context.Context, i Instance) error {
	pid, err := m.servicePID(ctx, i)
	if err != nil || pid == 0 {
		return err
	}
	path := filepath.Join(m.Dir(i.Name), "serve.pid")
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	defer process.Release()
	if err = process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	if err := waitServiceExit(ctx, func(ctx context.Context) (bool, error) {
		return m.serviceMatches(ctx, i, pid)
	}); err != nil {
		return err
	}
	return os.Remove(path)
}

// Wait for confirmed exit before removing the PID or stopping Fabric.
func waitServiceExit(ctx context.Context, running func(context.Context) (bool, error)) error {
	// B drains its order and HTTP first, then A/C/T drain in parallel.
	// Leave time for wallet cleanup and the final process check.
	const grace = demoagent.OrderTimeout + 2*httpShutdownTimeout + 5*time.Second
	wait, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		active, err := running(wait)
		if err != nil || !active {
			return err
		}
		select {
		case <-wait.Done():
			return wait.Err()
		case <-ticker.C:
		}
	}
}

// serviceMatches treats an empty ps result with exit status 1 as a missing process.
func (m Manager) serviceMatches(ctx context.Context, i Instance, pid int) (bool, error) {
	raw, err := m.run(ctx, "ps", []string{"-ww", "-p", strconv.Itoa(pid), "-o", "command="})
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	command := strings.TrimSpace(string(raw))
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 && command == "" {
			return false, nil
		}
		return false, err
	}
	return strings.HasSuffix(command, " serve --name "+i.Name+" --allocation "+i.AllocationID()), nil
}
