## ADDED Requirements

### Requirement: Exp-1 采购结果断言

Exp-1 的确定性客户端和模型客户端 SHALL 核对 P1 与 P2 的商品及报价金额, P1 对应报价的成交回执, 以及 P2 的 `AMOUNT_LIMIT_EXCEEDED` 拒绝原因.

#### Scenario: 工具返回空回执或其他拒绝原因
- **WHEN** P1 缺少成交回执或 P2 返回其他拒绝原因
- **THEN** Exp-1 报告失败
