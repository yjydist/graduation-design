## ADDED Requirements

### Requirement: 委托操作身份与交付恢复

MCP 委托 SHALL 接收 `operationId`. 同一任务内重复使用同一操作 ID 时复用原签发, 不同操作 ID 可在原授权撤销后按相同条款签发新委托. 已提交的改派在钱包交付失败时 SHALL 返回 `DELIVERY_PENDING` 和新委托 ID.

#### Scenario: 相同条款重新签发

- **WHEN** 原委托已撤销, A 使用新操作 ID 再次提交同一组参数
- **THEN** 登记新委托并保留原委托的撤销状态.

#### Scenario: 改派先提交后交付失败

- **WHEN** 改派提交成功, 新钱包暂时无法接收
- **THEN** 返回待交付状态和已登记 ID, 相同请求可恢复交付.

### Requirement: 钱包任务保留提交态

域钱包 SHALL 保存账本确认后的任务状态及修订号.

#### Scenario: 首次创建任务

- **WHEN** 新任务登记完成
- **THEN** 注册域和接收域的本地任务均包含提交态.
