// Command grad-clean can run even when the application or chaincode is broken.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"grad/internal/workspace"
)

func clean(ctx context.Context) error {
	if len(os.Args) != 1 {
		return errors.New("mise run clean 不接受参数")
	}
	root, err := workspace.FindRoot()
	if err != nil {
		return err
	}
	if err := workspace.Root(root).Reset(ctx); err != nil {
		return fmt.Errorf("临时会话清理未完成. %w. 请排查后重试 mise run clean", err)
	}
	_, err = fmt.Fprintln(os.Stderr, "已清理本工作区的闲置会话, 历史实例和实验报告保留.")
	return err
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := clean(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
