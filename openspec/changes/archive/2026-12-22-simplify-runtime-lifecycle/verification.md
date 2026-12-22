# 运行管理核验

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | 已完成 7/7 项任务. 四个能力的 16 项新增或修改要求及 7 项移除要求已逐项对照. |
| 正确性 | 已检查 60 个场景的实现与验证依据. 本次真实部署覆盖双模式演练, 检视, 手动销毁和实验回收. 环境异常由离线测试覆盖. |
| 一致性 | 演示可恢复, 临时分配只新建. 实验固定创建独立批次. 四域共用进程, 各自持有钱包并通过 HTTP 协作. |

## 证据

- `internal/workspace/reset.go` 和 `mounts.go` 限制回收及输出位置. `TestResetPreservesPreviousLayouts`, `TestResetRejectsContradictoryLabels`, `TestResetRetriesAfterEachStage`, `TestRunDirectoryRejectsRedirectedOutput`, `TestExperimentOutputBindMounts` 核对旧资料, 标签, 重试, 链接和挂载. Linux 挂载用构造的挂载表测试, 未改变主机挂载.
- `internal/lifecycle/manager.go`, `inventory.go`, `app.go` 处理启动, 核实和有序停机. 启动失败回收, 回收同时失败, 同名替换, 错误分配, 钱包链接和订单排空均有离线回归. `internal/exp/run_test.go` 核对 B2 名册, 取消, 清理错误和保留现场.
- `cmd/grad/main_test.go` 核对未知命令和无效参数在进入生命周期前失败. 已检查公开帮助与五个 mise 任务. 前台分域, 任意报告路径, 恢复指定临时名, 故障演练和手工管理命令均已移除. 四节点 SmartBFT 保留, 本阶段未注入排序故障.
- 新建 `verify-5a662d76624a` 运行 `scenario run` 和 `inspect`. 两种根授权下 P1 为 ALLOW, P2 为 POLICY_DENIED, G1 撤销后为 ANCESTOR_INACTIVE. 两棵委托树的 G1 均为 REVOKED 且修订号为 2. 定向销毁后盘点为空.
- `grad exp --suite Exp-1` 新建 `verify-644d39673977`. `.local/experiments/run-1548440216/functional.csv` 共 4 行数据, 观察值全与预期一致. 退出后盘点为空且报告仍可读.
- 旧接口测试及增量规范场景标题已修正. `mise run test`, `mise run build`, 前端测试 16 项, `openspec validate simplify-runtime-lifecycle --strict` 和 `git diff --check` 均通过.

## 结论

未发现阻塞项. 未重置原工作区的演示. 隔离工作区的停机, 恢复与重置在最终验收执行.
