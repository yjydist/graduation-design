package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Run returns only stdout. Diagnostics must never become input to another
// command. Short-lived wrappers and their children share one cancellation.
func (r Root) Run(ctx context.Context, program string, args []string, env ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = string(r)
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Cmd.Cancel stops watching as soon as the wrapper exits. Keep watching
	// its group while Wait drains any pipes inherited by children.
	cmd.Cancel = nil
	cmd.WaitDelay = 300 * time.Millisecond
	var output, diagnostics bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &diagnostics
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	group := cmd.Process.Pid
	terminate := func(cause error) error {
		signalErr := syscall.Kill(-group, syscall.SIGKILL)
		if errors.Is(signalErr, syscall.ESRCH) {
			return cause
		}
		return fmt.Errorf("%w, recheck instance state with grad ps", errors.Join(cause, signalErr))
	}
	cancelled := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { cancelled <- terminate(ctx.Err()) })
	err := cmd.Wait()
	if !stop() {
		err = <-cancelled
	} else if err != nil {
		// WaitDelay closes pipes but does not stop their writers. A nonzero
		// wrapper exit takes precedence over ErrWaitDelay in Cmd.Wait.
		err = terminate(err)
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			exit.Stderr = diagnostics.Bytes()
		}
		return output.Bytes(), fmt.Errorf("%s: %w: %s", program, err, strings.TrimSpace(diagnostics.String()+"\n"+output.String()))
	}
	return output.Bytes(), nil
}
