package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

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

func command(manager lifecycle.Manager) *cobra.Command {
	root := &cobra.Command{Use: "grad", Short: "跨域采购与 Fabric 实验", SilenceUsage: true, SilenceErrors: true}
	up := &cobra.Command{Use: "up", Short: "启动隔离实例", Args: cobra.NoArgs}
	var upName string
	var ephemeral bool
	up.Flags().StringVar(&upName, "name", "", "实例名, 缺省为 demo")
	up.Flags().BoolVar(&ephemeral, "ephemeral", false, "生成临时验证实例")
	up.RunE = func(cmd *cobra.Command, _ []string) error {
		i, err := manager.Up(cmd.Context(), upName, ephemeral)
		if err != nil {
			if i.Ephemeral {
				return errors.Join(err, manager.Destroy(context.WithoutCancel(cmd.Context()), i.Name))
			}
			return err
		}
		writeUpSummary(cmd.OutOrStdout(), manager, i)
		return nil
	}
	root.AddCommand(up, withName("down", "停止实例并保留数据", manager.Down),
		withName("destroy", "删除指定实例及其托管资源", manager.Destroy),
		withName("serve", "前台运行实例 HTTP/MCP 服务", func(ctx context.Context, name string) error {
			i, err := manager.Load(name)
			if err != nil {
				return err
			}
			app, err := manager.Open(ctx, i)
			if err != nil {
				return err
			}
			defer app.Close()
			return app.Serve(ctx)
		}))
	ps := &cobra.Command{Use: "ps", Short: "盘点托管实例", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		rows, err := manager.List(cmd.Context())
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "NAME\tSTATE\tEPHEMERAL\tCONTAINERS")
		for _, row := range rows {
			fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%t\t%d\n", row.Name, row.State, row.Ephemeral, row.Containers)
		}
		return nil
	}}
	clean := &cobra.Command{Use: "clean", Short: "清理托管实例", Args: cobra.NoArgs}
	var all, tempOnly bool
	clean.Flags().BoolVar(&all, "all", false, "清理包括命名演示在内的全部托管实例")
	clean.Flags().BoolVar(&tempOnly, "ephemeral", false, "仅清理临时实例, 默认行为")
	clean.MarkFlagsMutuallyExclusive("all", "ephemeral")
	clean.RunE = func(cmd *cobra.Command, _ []string) error { return manager.Clean(cmd.Context(), all) }
	root.AddCommand(ps, clean)
	root.AddCommand(appCommand(manager, "inspect", "检视当前信任链与委托树", cobra.NoArgs, inspect))
	scenario := &cobra.Command{Use: "scenario", Short: "演练采购和动态授权"}
	scenario.AddCommand(appCommand(manager, "run", "演练两种根授权模式", cobra.NoArgs, runScenario))
	scenario.AddCommand(appCommand(manager, "fault", "演练 SmartBFT 排序节点容错与恢复", cobra.NoArgs,
		func(cmd *cobra.Command, app *lifecycle.App, _ []string) error {
			return exp.FaultTolerance(cmd.Context(), manager, app, cmd.OutOrStdout())
		}))
	root.AddCommand(scenario)
	grant := &cobra.Command{Use: "grant", Short: "调整注册委托"}
	for _, change := range []struct{ name, state string }{{"suspend", protocol.Suspended}, {"resume", protocol.Active}, {"revoke", protocol.Revoked}} {
		grant.AddCommand(appCommand(manager, change.name+" <grantId>", "更新委托状态", cobra.ExactArgs(1),
			func(cmd *cobra.Command, app *lifecycle.App, args []string) error {
				if err := app.Cluster.GrantStatus(cmd.Context(), args[0], change.state); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), args[0], change.state)
				return nil
			}))
	}
	grant.AddCommand(appCommand(manager, "replace <taskId> <oldActor> <newActor> <maxCents>", "原子改派", cobra.ExactArgs(4),
		func(cmd *cobra.Command, app *lifecycle.App, args []string) error {
			amount, err := strconv.ParseInt(args[3], 10, 64)
			if err != nil {
				return err
			}
			id, err := app.Cluster.Replace(cmd.Context(), "A1", args[0], args[1], args[2], amount)
			if err == nil {
				fmt.Fprintln(cmd.OutOrStdout(), id)
			}
			return err
		}))
	risk := &cobra.Command{Use: "risk", Short: "查询和调整任务风控"}
	risk.AddCommand(appCommand(manager, "get <taskId>", "查询风控等级", cobra.ExactArgs(1), func(cmd *cobra.Command, app *lifecycle.App, args []string) error {
		level, err := app.Cluster.GatewayStore.Risk(cmd.Context(), args[0])
		if err == nil {
			fmt.Fprintln(cmd.OutOrStdout(), args[0], level)
		}
		return err
	}))
	risk.AddCommand(appCommand(manager, "set <taskId> <NORMAL|ELEVATED|BLOCKED>", "设置风控等级", cobra.ExactArgs(2),
		func(cmd *cobra.Command, app *lifecycle.App, args []string) error {
			return app.SetRisk(cmd.Context(), args[0], args[1])
		}))
	root.AddCommand(grant, risk)
	options := exp.Options{}
	experiment := &cobra.Command{Use: "exp", Short: "运行隔离论文实验", Args: cobra.NoArgs}
	experiment.Flags().StringVar(&options.Suite, "suite", "all", "Exp-1, Exp-2, Exp-3, Exp-4 或 all")
	experiment.Flags().StringVar(&options.Out, "out", ".local/experiments", "输出目录, 相对仓库根")
	experiment.Flags().BoolVar(&options.Keep, "keep-instance", false, "保留临时实例以便排障")
	experiment.Flags().StringVar(&options.Endpoint, "openai-endpoint", "", "可选 OpenAI 兼容聊天入口")
	experiment.Flags().StringVar(&options.Model, "model", "", "可选 OpenAI 兼容模型名")
	experiment.RunE = func(cmd *cobra.Command, _ []string) error { return exp.Run(cmd.Context(), manager, options) }
	root.AddCommand(experiment)
	return root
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
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	fmt.Fprintln(out, "T")
	for _, org := range []struct {
		issuer string
		actors []string
	}{{"IA", []string{"A0", "A1"}}, {"IB", []string{"B0", "B1", "B2"}}, {"IC", []string{"C0"}}} {
		fmt.Fprintf(out, "+-- %s\n", org.issuer)
		for _, actor := range org.actors {
			view, err := app.Cluster.WalletView(ctx, actor)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "|   +-- %s %s\n", actor, view.DID)
		}
	}
	tasks, err := app.Cluster.ListTasks(ctx)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		fmt.Fprintln(out, task.ID, task.Mode)
		grants, err := app.Cluster.GrantTree(ctx, task.ID)
		if err != nil {
			return err
		}
		var branch func(string, string)
		branch = func(parent, indent string) {
			for _, grant := range grants {
				if grant.ParentID != parent {
					continue
				}
				fmt.Fprintf(out, "%s+-- %s %s rev=%d %s\n", indent, grant.ID, grant.Status, grant.Revision, grant.Subject)
				branch(grant.ID, indent+"    ")
			}
		}
		branch("", "")

	}
	decisions, err := app.Cluster.GatewayStore.Decisions(ctx, "")
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "ACTOR\tACTION\tCODE")
	for i, decision := range decisions {
		if i == 10 {
			break
		}
		fmt.Fprintf(out, "%s\t%s\t%s\n", decision.Actor, decision.Action, decision.Code)
	}
	return nil
}

func runScenario(cmd *cobra.Command, app *lifecycle.App, _ []string) error {
	return exp.Demonstrate(cmd.Context(), app, cmd.OutOrStdout())
}

func writeUpSummary(out io.Writer, manager lifecycle.Manager, i lifecycle.Instance) {
	fmt.Fprintf(out, "实例 %s | %s | Fabric %d-%d\n", i.Name, i.Channel, i.FabricBase, i.FabricBase+7)
	for _, domain := range []string{"T", "A", "B", "C"} {
		fmt.Fprintf(out, "%s  http://127.0.0.1:%d\n", domain, i.Ports()[domain])
	}
	if !i.Ephemeral {
		fmt.Fprintf(out, "控制台 http://127.0.0.1:%d\n", i.ConsolePort())
	}
	fmt.Fprintf(out, "MCP 配置 %s\n演练 grad scenario run --name %s\n日志 %s\n",
		filepath.Join(manager.Dir(i.Name), "mcp.json"), i.Name, filepath.Join(manager.Dir(i.Name), "serve.log"))
}
