## ADDED Requirements

### Requirement: 风险拒绝与深度采样校验

实验 SHALL 校验风险拒绝的具体原因, 深度预热和计时样本 SHALL 校验 B1 的 P1 单件报价和任务.

#### Scenario: 错误证据
- **WHEN** 风险测试因报价过期而拒绝或深度采样返回空报价
- **THEN** 实验失败并给出原因.
