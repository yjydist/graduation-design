## ADDED Requirements

### Requirement: 撤权查账与回执确认
实验 SHALL 在成功计数前验证报价和成交回执. Exp-3 明细用 order_check 标出查账结果, 汇总用 unconfirmed 单列未确认样本.

#### Scenario: 撤权后无法核实成交
- **WHEN** 未观测到明确放行且查询订单失败
- **THEN** order_check 为 ERROR, allowed_after_event 留空并报告实验失败, 不计作已核实拒绝.

#### Scenario: 观察到的回执与本次请求不符
- **WHEN** 钱包提交摘要与决策不符, 或撤权后响应为空, 任务或动作错配
- **THEN** 报告实验失败, 不把空响应计作明确放行.
