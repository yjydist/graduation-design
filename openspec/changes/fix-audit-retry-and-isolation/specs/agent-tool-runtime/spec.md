## ADDED Requirements

### Requirement: 改派来源绑定

A 钱包 SHALL 按任务与 operationId 绑定首次改派的入参, 源委托与修订号, 同键异参返回 STATE_CONFLICT. 查询委托时 SHALL 保留账本不可用错误.

#### Scenario: 原买家已获得新授权

- **WHEN** 同一改派交付后原买家又取得新委托, 随后重试原操作
- **THEN** 返回原改派 ID, 保留新委托.
