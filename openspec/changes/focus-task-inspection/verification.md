# 定向检视核验

| 维度 | 结果 |
| --- | --- |
| 完整性 | 4/4 项任务. 核对 6 项修改, 确认移除 2 项. |
| 正确性 | 对照 31 项场景检查代码路径与回归依据. 真实运行范围见下文. |
| 一致性 | 删除任务枚举与钱包任务副本, 保留签发和登记边界. |

## 验证依据与边界

- `cmd/grad/main.go` 和 `internal/exp/demo.go` 实现按 ID 检视与演练输出. TestInspectTrustChainGrantTreeAndDecisions 和 TestRejectIncompleteCommandsBeforeSetup 验证作用域, 跨页委托, 10 条上限和无效输入. GrantTree 拒绝其他任务的委托, 避免错误归属. CLI 仅为呈现决策引用框架类型, 核心不反向引用 CLI.
- `internal/procurement/delegation.go`, `observation.go`, `http.go` 按当前登记签发和读取. TestBootstrapDeliversIdentitiesWithoutTasks, TestConcurrentTaskReservation, TestMaterialDeliveryWaitsForCommittedAnchors, TestCancelledTaskWithPagedGrants 与集成回归核对签发绑定, 延迟, 取消, 风控与缺失路径. 独立 GET 风险无可用响应. 新库无 tasks_local, 不迁移或删除原有数据库.
- verify-c26c84f32d88 完成两种根模式, 各验证 ALLOW, POLICY_DENIED, ANCESTOR_INACTIVE. 两次定向检视仅见目标树, G1 为 REVOKED 且修订号 2. 无参检视无树, 未知任务失败, 临时实例已回收.
- 同步三份主规范并更新上一轮活动变更中相同的条款. mise run test, mise run build, git diff --check, OpenSpec 严格校验 17/17 通过.

## 结论

本阶段未发现阻塞项. 保留活动变更, 不归档.
