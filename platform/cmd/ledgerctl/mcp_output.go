package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const mcpOutputDrainTime = 250 * time.Millisecond

// mcpCommandOutput gives the process-owned stdout stream a bounded drain after
// cancellation. A pipe inherited as stdout starts in blocking mode, without Go
// write deadlines. Use a separately owned pollable descriptor and restore the
// shared status flags when the command exits.
func mcpCommandOutput(ctx context.Context, out io.Writer) (io.Writer, func(), error) {
	stdout, ok := out.(*os.File)
	if !ok || stdout != os.Stdout {
		return out, func() {}, nil
	}
	info, err := stdout.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("stat MCP stdout: %w", err)
	}
	if info.Mode()&(os.ModeNamedPipe|os.ModeSocket) == 0 {
		return out, func() {}, nil
	}
	fd := stdout.Fd()
	flags, err := unix.FcntlInt(fd, unix.F_GETFL, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("read MCP stdout flags: %w", err)
	}
	duplicate, err := unix.FcntlInt(fd, unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		return nil, nil, fmt.Errorf("duplicate MCP stdout: %w", err)
	}
	if err := unix.SetNonblock(duplicate, true); err != nil {
		_ = unix.Close(duplicate)
		return nil, nil, fmt.Errorf("make MCP stdout pollable: %w", err)
	}
	pollable := os.NewFile(uintptr(duplicate), "MCP stdout")
	release := func() {
		_ = pollable.Close()
		_, _ = unix.FcntlInt(fd, unix.F_SETFL, flags)
	}
	if err := pollable.SetWriteDeadline(time.Time{}); err != nil {
		release()
		return nil, nil, fmt.Errorf("set up MCP stdout deadline: %w", err)
	}
	drained := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(drained)
		_ = pollable.SetWriteDeadline(time.Now().Add(mcpOutputDrainTime))
	})
	return pollable, func() {
		if !stop() {
			<-drained
		}
		release()
	}, nil
}
