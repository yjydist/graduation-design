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
	return httpState(ctx, i, !i.Ephemeral, readyTimeout) == "running"
}

// Recheck health against this allocation before ConsoleURL reads its credentials.
// A failed desktop launch leaves the ready service available for manual use.
func (m Manager) openConsole(ctx context.Context, i Instance) error {
	if !m.ready(ctx, i) {
		return fmt.Errorf("实例 %s 尚未就绪或控制台归属不匹配", i.Name)
	}
	app := App{manager: m, Instance: i}
	address, err := app.ConsoleURL(ctx)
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

const readyTimeout = 3 * time.Second

// httpState probes the instance ports concurrently, with one shared budget.
// A slow ledger read or partially started set of domains is not a stopped app.
func httpState(ctx context.Context, i Instance, console bool, timeout time.Duration) string {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ports := i.Ports()
	if console {
		ports["console"] = i.ConsolePort()
	}
	results := make(chan string, len(ports))
	for _, port := range ports {
		go func() { results <- probePort(ctx, i, port) }()
	}
	states := map[string]int{}
	for range ports {
		states[<-results]++
	}
	switch {
	case states["timeout"] > 0:
		return "timeout"
	case states["stopped"] == len(ports):
		return "stopped"
	case states["stopped"] > 0:
		return "partial"
	case states["not-ready"] > 0:
		return "not-ready"
	default:
		return "running"
	}
}

func portHealth(ctx context.Context, i Instance, port int, requireReady bool) bool {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	state := probePort(ctx, i, port)
	return state == "running" || (!requireReady && state == "not-ready")
}

func probePort(ctx context.Context, i Instance, port int) string {
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/health", nil)
	if err != nil {
		return "stopped"
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return "timeout"
		}
		return "stopped"
	}
	resp.Body.Close()
	if resp.Header.Get("X-Grad-Allocation") != i.AllocationID() {
		return "stopped"
	}
	if resp.StatusCode != http.StatusOK {
		return "not-ready"
	}
	return "running"
}

func (m Manager) startService(ctx context.Context, i Instance) error {
	existing, err := m.servicePID(ctx, i)
	if err != nil {
		return err
	}
	if existing != 0 {
		return m.waitReady(ctx, i, existing)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return m.launchService(ctx, i, exec.Command(executable, "serve", "--name", i.Name, "--allocation", i.AllocationID()))
}

// A new child is detached from the CLI, but its exit interrupts the initial
// health check. Keep the PID until termination is confirmed.
func (m Manager) launchService(ctx context.Context, i Instance, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	logfile, err := os.OpenFile(filepath.Join(m.Dir(i.Name), "serve.log"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer logfile.Close()
	cmd.Dir = m.Root
	cmd.Stdout, cmd.Stderr = logfile, logfile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	startup, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
		cancel()
	}()

	path := filepath.Join(m.Dir(i.Name), "serve.pid")
	pid := strconv.Itoa(cmd.Process.Pid)
	if err := writeFile(path, []byte(pid), 0o600); err != nil {
		cmd.Process.Signal(syscall.SIGTERM)
		return err
	}
	clearPID := func() error {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) || string(data) != pid && err == nil {
			return nil
		}
		if err != nil {
			return err
		}
		return os.Remove(path)
	}
	err = m.waitReady(startup, i, 0)
	select {
	case exit := <-exited:
		if exit == nil {
			exit = errors.New("exit status 0")
		}
		return errors.Join(fmt.Errorf("service exited before readiness, see %s: %w", logfile.Name(), exit), clearPID())
	default:
	}
	if err == nil {
		return nil
	}
	cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
		return errors.Join(err, clearPID())
	case <-time.After(500 * time.Millisecond):
		return fmt.Errorf("service PID %s still pending exit: %w", pid, err)
	}
}

func (m Manager) waitReady(ctx context.Context, i Instance, existing int) error {
	wait, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	logfile := filepath.Join(m.Dir(i.Name), "serve.log")
	// A reused service is not our child. Check ownership periodically since
	// we cannot wait for its exit or read its status through cmd.Wait.
	nextCheck := time.Now().Add(time.Second)
	for !m.ready(wait, i) {
		select {
		case <-wait.Done():
			return fmt.Errorf("service did not become ready, see %s: %w", logfile, wait.Err())
		case <-ticker.C:
		}
		if existing != 0 && time.Now().After(nextCheck) {
			pid, err := m.servicePID(wait, i)
			if err != nil {
				return err
			}
			if pid != existing {
				return fmt.Errorf("service PID %d exited before readiness, see %s", existing, logfile)
			}
			nextCheck = time.Now().Add(time.Second)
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
	if err := ctx.Err(); err != nil {
		return err
	}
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
		if errors.As(err, &exit) && exit.ExitCode() == 1 && command == "" && len(exit.Stderr) == 0 {
			return false, nil
		}
		return false, err
	}
	return strings.HasSuffix(command, " serve --name "+i.Name+" --allocation "+i.AllocationID()), nil
}
