## MODIFIED Requirements

### Requirement: 撤权查账与回执确认
实验 SHALL 在成功计数前验证报价和成交回执. 四组实验按同一分页契约独立核对原始订单, 不依赖控制台成交筛选. Exp-2 核对完整订单增量与所需决策, Exp-3 在计时外查账. Exp-3 明细用 order_check 标出查账结果, 汇总用 unconfirmed 单列未确认样本.

#### Scenario: 撤权后无法核实成交
- **WHEN** 未观测到明确放行且查询订单失败
- **THEN** order_check 为 ERROR, allowed_after_event 留空并报告实验失败, 不计作已核实拒绝.

#### Scenario: 观察到的回执与本次请求不符
- **WHEN** 钱包提交摘要与决策不符, 或撤权后响应为空, 任务或动作错配
- **THEN** 报告实验失败, 不把空响应计作明确放行.

#### Scenario: 意外订单早于最近 200 笔
- **WHEN** 较早一页存在被拒报价的订单, 或遍历中断, 游标不能前进
- **THEN** 实验不能通过. 撤权查账失败保留未确认明细, 不把截断结果用作成功依据.
