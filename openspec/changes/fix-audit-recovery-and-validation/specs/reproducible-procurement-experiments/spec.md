## ADDED Requirements

### Requirement: 采购样本与模型工具回传

Exp-4 配对样本与演示命令 SHALL 核对 P1 和 P2 报价, P1 成交回执及 P2 超额拒单原因. Exp-1 模型客户端 SHALL 校验并保留函数工具类型和调用 ID.

#### Scenario: 过期报价
- **WHEN** P2 返回 QUOTE_EXPIRED
- **THEN** 判定失败, 排除该样本.

#### Scenario: 回传询价结果
- **WHEN** 模型以 function 类型调用询价
- **THEN** 下一轮保留原类型和调用 ID, 工具响应引用同一 ID.
