# 采购调用与通用准入核验

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | 6/6 项任务完成. 4 项新增或修改要求, 10 个场景均有实现与验证依据. |
| 正确性 | 离线回归, 采购包竞态检查和两批隔离真链冒烟均通过. |
| 一致性 | 采购操作端只持有客户端能力, 签名在域内执行. 网关的通用存储只需要四项准入操作. 框架无采购, SQLite, Fabric 和 OPA 依赖. |

## 证据

- `internal/framework/store.go` 和 `TestIndependentGateway` 用四项操作和文件归档处理器验证准入与审计. `TestRiskChangeAfterChallengeAppliesAtCommit` 与存储回滚测试验证事务内风险, 审计和幂等. 架构守卫还禁止 Web 直接导入框架.
- `internal/procurement/client.go`, `domain.go`, `access.go` 与生命周期装配区分操作端和域节点. `TestRemoteWalletSignsForSelectedGateway` 与采购集成测试核对本地签名和远端挑战. 改派中断测试已改在实际签发域注入故障, 重新运行通过.
- `TestGrantStatusChecksIssuerOnceAndPreservesNewerRevision` 核对签发域一次读取, 错域拒绝和竞争修订. `TestPairedOrderAuditWalksAllPages` 在 SQLite 写入 203 笔订单核对跨页拒单和查账失败. 客户端和被测存储分别实现同一分页接口.
- `maintenance.go` 和 `identity.go` 集中身份维护与交付. 引导, 续签, 撤销, 换钥及发布指针故障测试经过真实健康与管理入口. 已移除原场景类型及测试专用的就绪和委托撤销方法.
- `mise run build`, `mise run test`, `go test ./internal/procurement -race`, 前端 16 项测试, 变更严格校验和差异检查均通过.
- `grad exp --suite all --samples 1 --revocation-rounds 1` 对应 `.local/experiments/run-2008027163` 和最终整理后的 `.local/experiments/run-666969652`. 两批各有功能 4 行, SG1-SG6 共 36 行, 动态授权 10 步, 撤权 1 轮, 性能 8 个样本及 4 个跳数. 拒绝未产生意外订单, 撤权查账为 OK. 独立复算均值与最近秩分位数符合汇总. `grad ps` 复查无残留.

## 结论

未发现阻塞项. 两批均为冒烟规模, 不用于论文性能结论. 深度报告只验证样本数与汇总字段, 无逐笔明细可复算.
