## ADDED Requirements

### Requirement: 创建任务前检查派生标识长度

采购任务创建 SHALL 在账本写入前检查 UTF-8 ID 字节数, 为后续委托和改派的派生 ID 预留空间.

#### Scenario: 超长任务 ID

- **WHEN** 提交的任务 ID 超过 236 字节
- **THEN** 返回 INVALID_SCHEMA, 不登记任务.
