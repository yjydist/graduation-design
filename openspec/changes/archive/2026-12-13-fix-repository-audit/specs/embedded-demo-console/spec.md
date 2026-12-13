## MODIFIED Requirements

### Requirement: 单一全系统只读聚合快照接口
控制台 SHALL 提供单一只读聚合接口 (`GET /api/state`), 返回商品目录, `T`/`A`/`B`/`C` 域链上状态, 10 个主体 DID 与密钥版本, 一页任务及其当前风控等级, C 网关决策与成交订单的首页, 近期 Fabric `RegistryChanged` 事件与实时活动缓冲. 决策包含规范码, 已记录的 `reason`, `failedObject`, `blockNumber`, `cacheHit`, `requestHash`, `chainHash` 及三维耗时. `verifiedDisclosures` 只记录逐笔验证通过的 SD-JWT 披露字段名. 辅助区 SHALL 用 `tasksBefore` 翻阅任务, 并通过 `GET /api/tasks/{id}` 按需读取单个任务的委托树. 查询 SHALL 在访问账本前按任务筛选委托记录. 辅助区 SHALL 通过 `GET /api/history/{section}` 按游标浏览完整审计和订单历史.

#### Scenario: 一次请求获取完整系统观测状态
- **WHEN** 浏览器加载页面或收到变更信号后请求 `GET /api/state`
- **THEN** 服务端返回 `200 OK` JSON 快照, 提供商品目录, 信任层级, 有界任务页与任务风控, 网关决策三维耗时与协议证据字段, 订单及链码事件

#### Scenario: 账本瞬时不可用时优雅降级返回错误说明
- **WHEN** Fabric 共识暂时不可用导致链上状态读取失败, 浏览器请求 `GET /api/state`
- **THEN** 服务端返回结构化降级状态或清晰错误信息而不崩溃进程, 前端保留既有可观测信息并展示异常提示

#### Scenario: 翻阅超过首批快照范围的审计和订单
- **WHEN** 用户在决策或订单辅助面板沿游标查看早期记录, 且同时有新记录写入
- **THEN** 当前历史页保持稳定, 用户可依序访问更早记录直到最旧一条

#### Scenario: 持久化实例含大量历史任务

- **WHEN** 操作者打开控制台
- **THEN** 状态响应包含有限任务页, 旧任务可分页访问, 委托查询不扫描其他任务的账本记录.

## ADDED Requirements

### Requirement: 按创建参数重试采购任务

任务创建 SHALL 拒绝与已有任务或委托路径不匹配的重试. 采购方权威模式 SHALL 至少两跳.

#### Scenario: 以现有任务 ID 提交不同额度

- **WHEN** 操作者重新提交任务 ID 并改变签名额度
- **THEN** 返回 STATE_CONFLICT, 原任务保持原有额度.
