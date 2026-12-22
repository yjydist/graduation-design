package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"grad/internal/exp"
	"grad/internal/lifecycle"
	"grad/internal/workspace"

	"github.com/spf13/cobra"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root, err := workspace.FindRoot()
	if err == nil {
		err = command(lifecycle.Manager{Root: root, Progress: os.Stderr}).ExecuteContext(ctx)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Discard launcher diagnostics since some launchers echo the operator URL.
func openBrowser(ctx context.Context, address string) error {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, program, address).Run()
}

func announceConsole(ctx context.Context, out io.Writer, address string, open bool) error {
	message := "控制台已就绪, 按 Ctrl+C 退出并清理本次会话.\n"
	if !open || openBrowser(ctx, address) != nil {
		message += "请在本机浏览器打开以下操作链接, 请勿分享.\n" + address + "\n"
	}
	n, err := io.WriteString(out, message)
	if err == nil && n < len(message) {
		return io.ErrShortWrite
	}
	return err
}

func command(manager lifecycle.Manager) *cobra.Command {
	root := &cobra.Command{Use: "grad", Short: "跨域采购与 Fabric 实验", SilenceUsage: true, SilenceErrors: true}
	root.CompletionOptions.DisableDefaultCmd = true
	up := &cobra.Command{Use: "up", Short: "前台启动演示, 退出后自动清理", Args: cobra.NoArgs}
	var ephemeral, open bool
	up.Flags().BoolVar(&ephemeral, "ephemeral", false, "无界面验证两种授权模式后退出")
	up.Flags().BoolVar(&open, "open", false, "就绪后用默认浏览器打开本机操作会话")
	up.MarkFlagsMutuallyExclusive("ephemeral", "open")
	up.RunE = func(cmd *cobra.Command, _ []string) error {
		return manager.Run(cmd.Context(), !ephemeral, false, func(ctx context.Context, app *lifecycle.App) error {
			if ephemeral {
				return exp.Demonstrate(ctx, app.Client, cmd.OutOrStdout())
			}
			if err := announceConsole(ctx, cmd.OutOrStdout(), app.ConsoleURL(), open); err != nil {
				return err
			}
			<-ctx.Done()
			return nil
		})
	}

	options := exp.Options{}
	experiment := &cobra.Command{Use: "exp", Short: "运行隔离论文实验", Args: cobra.NoArgs}
	experiment.Flags().StringVar(&options.Suite, "suite", "all", "Exp-1, Exp-2, Exp-3, Exp-4 或 all")
	experiment.Flags().StringVar(&options.Endpoint, "openai-endpoint", "", "可选 OpenAI 兼容聊天入口")
	experiment.Flags().StringVar(&options.Model, "model", "", "可选 OpenAI 兼容模型名")
	experiment.Flags().IntVar(&options.Samples, "samples", exp.DefaultSamples, "Exp-4 每组预热后的有效采样数")
	experiment.Flags().IntVar(&options.RevocationRounds, "revocation-rounds", exp.DefaultRevocationRounds, "Exp-3 撤销延迟实测轮次")
	experiment.RunE = func(cmd *cobra.Command, _ []string) error { return exp.Run(cmd.Context(), manager, options) }
	root.AddCommand(up, experiment)
	return root
}
