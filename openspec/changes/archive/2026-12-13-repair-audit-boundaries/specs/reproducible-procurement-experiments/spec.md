## ADDED Requirements

### Requirement: 撤权异常轮次可追溯

Exp-3 SHALL 保存已观测的撤权轮次, 包括异常放行, 并以实际结果计算汇总. `request_to_result_ms` 记录客户端收到下一次下单结果的时刻与发起撤销之间的间隔.

#### Scenario: 撤权事件后意外放行

- **WHEN** 撤权事件已观测但样本返回放行
- **THEN** 明细和汇总记录该结果, 实验命令返回失败.
