package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"grad/internal/exp"
	"grad/internal/lifecycle"
	"grad/internal/protocol"

	"github.com/spf13/cobra"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cwd, err := os.Getwd()
	if err == nil {
		var root string
		root, err = lifecycle.FindRoot(cwd)
		if err == nil {
			err = command(lifecycle.Manager{Root: root, Progress: os.Stderr}).ExecuteContext(ctx)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Only the desktop launcher receives the session URL. Discard its output even
// on failure, since some launchers echo the address in their diagnostics.
func openBrowser(ctx context.Context, address string) error {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, program, address).Run()
}

func command(manager lifecycle.Manager) *cobra.Command {
	root := &cobra.Command{Use: "grad", Short: "跨域采购与 Fabric 实验", SilenceUsage: true, SilenceErrors: true}
	up := &cobra.Command{Use: "up", Short: "启动隔离实例", Args: cobra.NoArgs}
	var upName string
	var ephemeral, upgradeChaincode, open bool
	up.Flags().StringVar(&upName, "name", "", "实例名, 缺省为 demo")
	up.Flags().BoolVar(&ephemeral, "ephemeral", false, "生成临时验证实例")
	up.Flags().BoolVar(&open, "open", false, "就绪后用默认浏览器打开持久实例的操作会话")
	up.Flags().BoolVar(&upgradeChaincode, "upgrade-chaincode", false, "为已停止的实例更新链码并保留账本")
	up.RunE = func(cmd *cobra.Command, _ []string) error {
		startup := manager
		if open {
			startup.OpenBrowser = openBrowser
		}
		i, created, err := startup.Up(cmd.Context(), upName, ephemeral, upgradeChaincode)
		if err != nil {
			if created && i.Ephemeral {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(cmd.Context()), 45*time.Second)
				defer cancel()
				return errors.Join(err, manager.DestroyCreated(cleanup, i))
			}
			return err
		}
		return writeUpSummary(cmd.OutOrStdout(), manager, i)
	}
	var serveDomain string
	var allocation string
	serve := withName("serve", "前台运行实例 HTTP 服务", func(ctx context.Context, name string) error {
		i, err := manager.Load(name)
		if err != nil {
			return err
		}
		if allocation != "" && i.AllocationID() != allocation {
			return fmt.Errorf("instance %s allocation changed", name)
		}
		if allocation == "" {
			return manager.ServeForeground(ctx, i, serveDomain)
		}
		return manager.Serve(ctx, i, serveDomain)
	})
	serve.Flags().StringVar(&serveDomain, "domain", "", "仅运行指定域节点 T/A/B/C")
	serve.Flags().StringVar(&allocation, "allocation", "", "托管进程所属的实例分配")
	_ = serve.Flags().MarkHidden("allocation")
	// Destructive operations must never inherit the default demo target.
	var target string
	destroy := &cobra.Command{Use: "destroy", Short: "删除指定实例及其托管资源", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if target == "" {
				return errors.New("destroy 需要显式指定 --name <instance>")
			}
			return manager.Destroy(cmd.Context(), target)
		}}
	destroy.Flags().StringVar(&target, "name", "", "要删除的实例名 (必填)")
	root.AddCommand(up, serve, withName("down", "停止实例并保留数据", manager.Down), destroy)
	ps := &cobra.Command{Use: "ps", Short: "盘点托管实例", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		rows, err := manager.List(cmd.Context())
		if err != nil {
			return err
		}
		out := bufio.NewWriter(cmd.OutOrStdout())
		fmt.Fprintln(out, "NAME\tHTTP\tEPHEMERAL\tRUNNING\tCONTAINERS")
		for _, row := range rows {
			temporary := strconv.FormatBool(row.Ephemeral)
			if row.State == lifecycle.MissingMetadata || row.State == lifecycle.InvalidMetadata {
				temporary = "-"
			}
			fmt.Fprintf(out, "%s\t%s\t%s\t%d\t%d\n", row.Name, row.State, temporary, row.RunningContainers, row.Containers)
		}
		return out.Flush()
	}}
	clean := &cobra.Command{Use: "clean", Short: "清理托管实例", Args: cobra.NoArgs}
	var all, tempOnly bool
	clean.Flags().BoolVar(&all, "all", false, "清理包括命名演示在内的全部托管实例")
	clean.Flags().BoolVar(&tempOnly, "ephemeral", false, "仅清理临时实例, 默认行为")
	clean.MarkFlagsMutuallyExclusive("all", "ephemeral")
	clean.RunE = func(cmd *cobra.Command, _ []string) error { return manager.Clean(cmd.Context(), all) }
	root.AddCommand(ps, clean)
	root.AddCommand(appCommand(manager, "inspect", "检视信任链与 A 域钱包业务任务的委托树, 不含链上容错探针", cobra.NoArgs, inspect))
	root.AddCommand(appCommand(manager, "console", "输出控制台操作会话地址", cobra.NoArgs,
		func(cmd *cobra.Command, app *lifecycle.App, _ []string) error {
			address, err := app.ConsoleURL(cmd.Context())
			if err != nil {
				return err
			}
			return printResult(cmd, address)
		}))
	group := func(name, description string) *cobra.Command {
		return &cobra.Command{Use: name, Short: description, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	}
	scenario := group("scenario", "演练采购和动态授权")
	scenario.AddCommand(appCommand(manager, "run", "演练两种根授权模式", cobra.NoArgs, runScenario))
	scenario.AddCommand(appCommand(manager, "fault", "演练 SmartBFT 排序节点容错与恢复", cobra.NoArgs,
		func(cmd *cobra.Command, app *lifecycle.App, _ []string) error {
			return exp.FaultTolerance(cmd.Context(), manager, app, cmd.OutOrStdout())
		}))
	root.AddCommand(scenario)
	grant := group("grant", "调整注册委托")
	for _, change := range []struct{ name, state string }{{"suspend", protocol.Suspended}, {"resume", protocol.Active}, {"revoke", protocol.Revoked}} {
		grant.AddCommand(appCommand(manager, change.name+" <grantId>", "更新委托状态", cobra.ExactArgs(1),
			func(cmd *cobra.Command, app *lifecycle.App, args []string) error {
				if err := app.Scene.GrantStatus(cmd.Context(), args[0], change.state); err != nil {
					return err
				}
				if err := printResult(cmd, args[0], change.state); err != nil {
					return fmt.Errorf("委托 %s 已更新为 %s, 输出失败, 请用 grad inspect 核对: %w", args[0], change.state, err)
				}
				return nil
			}))
	}
	risk := group("risk", "查询和调整任务风控")
	risk.AddCommand(appCommand(manager, "get <taskId>", "查询本地风控等级, 无记录时为 NORMAL, 不核实任务是否存在", cobra.ExactArgs(1), func(cmd *cobra.Command, app *lifecycle.App, args []string) error {
		level, err := app.Scene.Risk(cmd.Context(), args[0])
		if err == nil {
			return printResult(cmd, args[0], level)
		}
		return err
	}))
	risk.AddCommand(appCommand(manager, "set <taskId> <NORMAL|ELEVATED|BLOCKED>", "设置风控等级", cobra.ExactArgs(2),
		func(cmd *cobra.Command, app *lifecycle.App, args []string) error {
			return app.Scene.SetTaskRisk(cmd.Context(), args[0], args[1])
		}))
	root.AddCommand(grant, risk)
	options := exp.Options{}
	experiment := &cobra.Command{Use: "exp", Short: "运行隔离论文实验", Args: cobra.NoArgs}
	experiment.Flags().StringVar(&options.Suite, "suite", "all", "Exp-1, Exp-2, Exp-3, Exp-4 或 all")
	experiment.Flags().StringVar(&options.Out, "out", ".local/experiments", "输出根目录, 每次运行创建独立子目录")
	experiment.Flags().BoolVar(&options.Keep, "keep-instance", false, "保留临时实例以便排障")
	experiment.Flags().StringVar(&options.Endpoint, "openai-endpoint", "", "可选 OpenAI 兼容聊天入口")
	experiment.Flags().StringVar(&options.Model, "model", "", "可选 OpenAI 兼容模型名")
	experiment.Flags().IntVar(&options.Samples, "samples", exp.DefaultSamples, "Exp-4 每组预热后的有效采样数")
	experiment.Flags().IntVar(&options.RevocationRounds, "revocation-rounds", exp.DefaultRevocationRounds, "Exp-3 撤销延迟实测轮次")
	experiment.RunE = func(cmd *cobra.Command, _ []string) error { return exp.Run(cmd.Context(), manager, options) }
	root.AddCommand(experiment)
	return root
}

func printResult(cmd *cobra.Command, values ...any) error {
	out := bufio.NewWriter(cmd.OutOrStdout())
	fmt.Fprintln(out, values...)
	return out.Flush()
}

func withName(name, summary string, run func(context.Context, string) error) *cobra.Command {
	var instance string
	cmd := &cobra.Command{Use: name, Short: summary, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		return run(cmd.Context(), instance)
	}}
	cmd.Flags().StringVar(&instance, "name", "demo", "实例名")
	return cmd
}

func appCommand(manager lifecycle.Manager, name, summary string, args cobra.PositionalArgs, run func(*cobra.Command, *lifecycle.App, []string) error) *cobra.Command {
	var instance string
	cmd := &cobra.Command{Use: name, Short: summary, Args: args, RunE: func(cmd *cobra.Command, args []string) error {
		i, err := manager.Load(instance)
		if err != nil {
			return err
		}
		app, err := manager.Open(cmd.Context(), i)
		if err != nil {
			return err
		}
		defer app.Close()
		return run(cmd, app, args)
	}}
	cmd.Flags().StringVar(&instance, "name", "demo", "实例名")
	return cmd
}

func inspect(cmd *cobra.Command, app *lifecycle.App, _ []string) error {
	ctx, out := cmd.Context(), bufio.NewWriter(cmd.OutOrStdout())
	fmt.Fprintln(out, "T")
	for _, domain := range []string{"A", "B", "C"} {
		issuer := "I" + domain
		fmt.Fprintf(out, "+-- %s\n", issuer)
		for _, actor := range app.Scene.Actors(domain) {
			if actor == issuer {
				continue
			}
			view, err := app.Scene.WalletView(ctx, actor)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "|   +-- %s %s\n", actor, view.DID)
		}
	}
	for before := ""; ; {
		page, err := app.Scene.TaskIndex(ctx, before)
		if err != nil {
			return err
		}
		for _, task := range page.Tasks {
			fmt.Fprintln(out, task.ID, task.Mode, task.Status)
			grants, err := app.Scene.GrantTree(ctx, task.ID)
			if err != nil {
				return err
			}
			children := make(map[string][]protocol.Grant)
			for _, grant := range grants {
				children[grant.ParentID] = append(children[grant.ParentID], grant)
			}
			var branch func(string, string)
			branch = func(parent, indent string) {
				for _, grant := range children[parent] {
					fmt.Fprintf(out, "%s+-- %s %s rev=%d %s\n", indent, grant.ID, grant.Status, grant.Revision, grant.Subject)
					branch(grant.ID, indent+"    ")
				}
			}
			branch("", "")
			if err := out.Flush(); err != nil {
				return err
			}
		}
		if page.Before == "" {
			break
		}
		before = page.Before
	}
	decisions, err := app.Scene.AuditDecisions(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "ACTOR\tACTION\tCODE\tREASON")
	for i, decision := range decisions {
		if i == 10 {
			break
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", decision.Actor, decision.Action, decision.Code, decision.Reason)
	}
	return out.Flush()
}

func runScenario(cmd *cobra.Command, app *lifecycle.App, _ []string) error {
	return exp.Demonstrate(cmd.Context(), app, cmd.OutOrStdout())
}

func writeUpSummary(w io.Writer, manager lifecycle.Manager, i lifecycle.Instance) error {
	out := bufio.NewWriter(w)
	fmt.Fprintf(out, "实例 %s | %s | Fabric %d-%d\n", i.Name, i.Channel, i.FabricBase, i.FabricBase+7)
	for _, domain := range []string{"T", "A", "B", "C"} {
		fmt.Fprintf(out, "%s  http://127.0.0.1:%d\n", domain, i.Ports()[domain])
	}
	if !i.Ephemeral {
		fmt.Fprintf(out, "控制台 http://127.0.0.1:%d\n", i.ConsolePort())
		fmt.Fprintf(out, "控制台操作会话 grad console --name %s\n", i.Name)
	}
	fmt.Fprintf(out, "演练 grad scenario run --name %s\n日志 %s\n", i.Name, filepath.Join(manager.Dir(i.Name), "serve.log"))
	if err := out.Flush(); err != nil {
		return fmt.Errorf("实例 %s 已就绪, 摘要输出失败, 请用 grad ps 核对: %w", i.Name, err)
	}
	return nil
}
