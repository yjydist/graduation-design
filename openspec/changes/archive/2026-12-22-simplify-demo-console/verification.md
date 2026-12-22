# 单任务采购演示核验

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | 5/5 项任务完成. 11 项新增或修改要求及 8 项被替代或删除的旧要求已核对. |
| 正确性 | 11/11 项映射到实现. 按 25 个场景核对实现和测试, 本阶段未用真实账本和真实模型联调. |
| 一致性 | 单页按任务查询, 运行归 B, 证据归 C. 保留独立实验查账和 Fabric 监听. |

## 证据

- `internal/web/server.go:63-185` 和 `server_test.go:92-262` 覆盖单任务隔离, 事件区块, 点路径, 金额, 管理边界及重签. 审核同源, 重复请求头和操作者凭据的拒绝测试.
- `internal/procurement/commerce_sql.go:120-172` 与 `TestTaskEvidenceRequiresMatchingQuoteDecisionAndOrder` 核实报价归属, 决策与订单摘要, 跨任务和冲突记录. 该轮验收时任务索引和长委托路径保留域间分页, 钱包路径缺失先于挑战失败. 后续已改为[按 ID 检视](../2026-12-22-focus-task-inspection/verification.md)并保留单任务委托分页.
- `internal/web/static/app.js` 的预设, 事件等待, 运行轮询和核对流程由 `node --test internal/web/demo.test.mjs` 覆盖. 16 项通过, 包括两种根授权各三种演练, 干预, 过期, 迟到响应, 取消与成交并存, 多次询价和未知订单.
- 对照原控制台规范, 全局概览, SSE, 日志转发, 历史翻页, 通用管理, 同一委托跨轮重试及其旧页面已移除. `internal/lifecycle/console_test.go` 验证旧路由不可用, 实例关闭和临时端口隔离.
- `mise run build`, `mise run test`, `openspec validate simplify-demo-console --strict` 和 `git diff --check` 通过. 在无头 Chrome 中用模拟只读接口核对 1440px 与 390px 初始页面, 两种宽度均无横向溢出.

## 结论

未发现阻塞项. 真实采购操作和实际模型效果由最终隔离验收另行记录. 本阶段测试结果不作为论文实测数据.
