# 统一审计核验

| 维度 | 结果 |
| --- | --- |
| 完整性 | 5/5 项任务. 核对 5 项修改. |
| 正确性 | 对照 14 项场景检查代码路径与回归依据. 真实运行范围见下文. |
| 一致性 | 管理端取页, 买家只持有执行所需能力, 原始查账与页面证据分开. |

## 验证依据与边界

- `internal/lifecycle/manager.go` 中 reserve 与 adminToken 绑定分配. TestOperatorCannotReadReplacementTokens, TestFreshAllocationHasOnlyScopedControlCredentials, TestExistingAllocationCannotReissueAdmin 验证权限, 旧格式和重试. 旧凭据不会自动转换. 发布前被强制杀死可能遗留未采用的隐藏暂存目录.
- `internal/procurement/http.go`, `observation.go`, `commerce_sql.go` 和 `internal/store/store.go` 统一管理入口和续读. TestManagementAuditRoutes, TestIncompleteOrderPageIsNotProofOfNoOrders, TestAuditHistoryKeepsOlderRowsReachableDuringNewWrites 及存储回归检查权限, 超限, 空页, 并发写入和下一页. 复查还覆盖终页含空订单对象或缺少报价 ID 时的拒绝. CLI 按需续页取最近 10 条.
- `internal/exp/audit.go` 统一遍历. TestPairedOrderAuditWalksAllPages, TestSecurityAuditReadsAllThreeDecisionsPast200Rows, TestRevocationAuditFailureKeepsUncertaintyAndPositiveEvidence 覆盖较早记录, 无法确认与部分读取. TestChallengeQuotaRequiresActorCredential 和域间交付回归通过.
- 临时分配 verify-6f7e16423f4e 执行 all, samples=3, revocation-rounds=2. 在 `.local/experiments/run-1746311044` 核对 CSV 和汇总, 4 例功能, 36 例安全, 10 步动态, 2 轮撤销无漏放和未确认, 24 条样本, 4 组深度. 自动回收后盘点为空. 此次未调用外部模型, 未替换论文正式批次.
- mise run test, mise run build, git diff --check, OpenSpec 严格校验 17/17 通过. 对未部署预留实例的 Open 拒绝由离线测试覆盖.

## 结论

本阶段未发现阻塞项. 保留活动变更, 不归档.
