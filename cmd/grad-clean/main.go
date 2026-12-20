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
	root, err := workspace.FindRoot(".")
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(os.Stderr, "即将重置本工作区的 demo, 永久删除演示钱包, 账本, 订单和审计历史. 临时实例和独立实验报告保留."); err != nil {
		return err
	}
	if err := workspace.Root(root).Reset(ctx); err != nil {
		return fmt.Errorf("重置未完成. %w. 请检查阻塞资源, Docker 和访问权限后重试 mise run clean", err)
	}
	_, err = fmt.Fprintln(os.Stderr, "演示已重置并复查, 可运行 mise run demo.")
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
