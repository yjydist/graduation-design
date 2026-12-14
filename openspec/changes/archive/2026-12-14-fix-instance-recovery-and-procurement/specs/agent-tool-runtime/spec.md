## ADDED Requirements

### Requirement: 已提交材料交付与改派结果确认

交付已登记材料时 SHALL 对接收方 Peer 暂不可见的锚点进行有界重试. 改派 SHALL 区分查无记录与查询失败.

#### Scenario: 接收方稍后同步
- **WHEN** 任务已提交, 接收方 Peer 在第一次查询时还没有此记录
- **THEN** 随后的查询可完成交付, 摘要或其他校验失败仍被拒绝.

#### Scenario: 并发改派的提交结果未知
- **WHEN** 改派提交冲突且无法查询新委托
- **THEN** 返回可重试的 STATE_UNAVAILABLE, 使用原操作 ID 继续确认和交付.

### Requirement: 多跳出示包容量校验

采购场景 SHALL 在绑定创建请求及写入账本前按路径深度核对任务和每跳签名共同占用的完整出示包预算.

#### Scenario: 约束重复编码导致超限
- **WHEN** 合法约束在多跳路径上使出示包超过 256 KiB
- **THEN** 返回 INVALID_SCHEMA, 同一任务 ID 仍可用容量合规的参数创建.
