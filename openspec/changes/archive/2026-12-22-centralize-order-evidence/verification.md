# 成交证据与最终回归核验

| 维度 | 结果 |
| --- | --- |
| 完整性 | 4/4 项任务. 核对 1 项修改. |
| 正确性 | 对照 6 项场景检查代码路径与回归依据. 真实运行范围见下文. |
| 一致性 | C 核实订单, B 独立核验钱包请求, 页面只关联本轮, 原始实验查账独立. |

## 验证依据与边界

- `internal/procurement/commerce_sql.go` 的 TaskEvidence 以决策为主体. TestTaskEvidenceRequiresMatchingQuoteDecisionAndOrder 覆盖报价金额, 商品, 数量, 到期, 幂等键, 买家, 双方摘要一起被改错, 缺失决策与重试. 201 条其他任务记录不挤掉本任务证据. TestOrderReceiptHashOnCommitAndReplay 核对原始回执.
- `internal/web/server.go` 的 taskDetails 保持任务边界和精确金额. TestConsoleKeepsEvidenceOnTheSelectedTask 与 TestConsoleRejectsUnsafeAmountsAndUnrelatedEvidence 覆盖事件归属及越界. `internal/web/static/app.js` 由 validExecution 和 reconcileOrder 处理即时回执及待核对状态. 22 项 Node 回归通过, 包括丢失响应, 跨轮, 钱包摘要冲突, 拒绝夹带订单和重复刷新.
- 在新工作区用真实 Fabric 和无头 Chrome 核对 6 项预设. 另用本机模拟的 Chat Completions 服务驱动 B1, 检查 P1, P2 两次成交与一次查目录后停止. 这 3 项验证工具集成, 没有评估真实模型选品. 重启后检视输出一致, 只清理了该隔离工作区的新演示.
- 最终构建在 verify-fe4c2f8f29fa 复核双根演练, 全局概要, 指定任务与未知任务. 在 verify-a8178dfe3f7d 执行[四组实验](../../../../experiments/README.md#精简后的回归验证). 核对 4 例功能, 36 例安全, 10 步动态, 10 轮撤权后零漏放且无未确认, 160 条下单样本. 从明细复算 32 行性能和 4 行撤权统计. 1/2/4/8 跳各 20 个样本, 文件只有深度汇总, 无法独立复算深度分位数. 全部临时分配已回收, grad ps 盘点为空.
- mise run build, mise run test, go test -count=1 ./..., go vet ./..., node --test internal/web/demo.test.mjs, git diff --check 与 OpenSpec 全量严格校验通过. TestArchitecture, TestForbiddenImports 和 TestIndependentGateway 核对核心依赖方向与独立业务准入. 未更改协议格式或引入新依赖.

## 本轮规模

统计 cmd 和 internal 下的物理行, 含注释与空行. 以本轮实施前的工作树为基线. 测试增长单列.

| 范围 | 实施前 | 完成后 | 净变化 |
| --- | ---: | ---: | ---: |
| Go 生产代码 | 14762 | 14426 | -336 |
| Go 测试 | 13135 | 13231 | +96 |
| 控制台 app.js | 1149 | 1110 | -39 |
| Node 测试 | 336 | 418 | +82 |

核心框架从 518 行降至 446 行. 运行环境与工作区从 3039 行降至 2877 行. 采购和实验仍有较多代码, 保留凭证恢复, 隔离, 原始查账及双解耦验证. 当前适合冻结功能范围.

## 结论

本阶段未发现阻塞项. 保留活动变更, 不归档.
