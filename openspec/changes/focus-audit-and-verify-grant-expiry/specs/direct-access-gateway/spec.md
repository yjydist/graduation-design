## ADDED Requirements

### Requirement: 页面有界观测与会话内定向查账

网关 SHALL 限制未经验证的审计标识. 页面按任务及体积上限读取, 实验按订单总量, 任务或决策标识直接读取完整所需记录. 不暴露原始审计 HTTP.

#### Scenario: 展示上限外的记录

- **WHEN** 存在早于最近 200 条的订单或所需决策
- **THEN** 实验仍能核对原始记录. 无法完成查账须报错, 不得推断无成交.

## REMOVED Requirements

### Requirement: 有界准入审计读取

**Reason** 演示只需有界证据, 实验按目标查询, 无需传输游标.

**Migration** 保留单任务观测, 实验通过会话内只读操作核对.
