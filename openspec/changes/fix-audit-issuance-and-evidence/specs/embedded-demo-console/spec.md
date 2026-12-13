## ADDED Requirements

### Requirement: 报价与观察一致性

控制台 SHALL 在切换商品时作废旧报价. 总览仅返回任务摘要, 事件读取失败 SHALL 标注缺失.

#### Scenario: 商品切换
- **WHEN** 获得 P1 报价后切换至 P2
- **THEN** 重新询价前不能下单.

## MODIFIED Requirements

### Requirement: 单一全系统只读聚合快照接口
控制台 SHALL 提供单一只读聚合接口 (`GET /api/state`), 返回商品目录, `T`/`A`/`B`/`C` 域链上状态, 10 个主体 DID 与密钥版本, 最多 20 条任务摘要与当前风控等级, C 网关决策与成交订单的首页, 近期 Fabric `RegistryChanged` 事件与实时活动缓冲. 决策包含规范码, 已记录的 `reason`, `failedObject`, `blockNumber`, `cacheHit`, `requestHash`, `chainHash` 及三维耗时. `verifiedDisclosures` 只记录逐笔验证通过的 SD-JWT 披露字段名. 委托树和完整约束通过任务详情按需读取. 辅助区 SHALL 通过 `GET /api/history/{section}` 按游标浏览完整审计和订单历史.

#### Scenario: 一次请求获取完整系统观测状态
- **WHEN** 浏览器加载页面或收到变更信号后请求 `GET /api/state`
- **THEN** 服务端返回 `200 OK` JSON 快照, 完整覆盖商品目录, 信任层级, 任务状态与金额上限, 任务风控, 网关决策三维耗时与协议证据字段, 订单及链码事件

#### Scenario: 账本瞬时不可用时优雅降级返回错误说明
- **WHEN** Fabric 共识暂时不可用导致链上状态读取失败, 浏览器请求 `GET /api/state`
- **THEN** 服务端返回结构化降级状态或清晰错误信息而不崩溃进程, 前端保留既有可观测信息并展示异常提示

#### Scenario: 翻阅超过首批快照范围的审计和订单
- **WHEN** 用户在决策或订单辅助面板沿游标查看早期记录, 且同时有新记录写入
- **THEN** 当前历史页保持稳定, 用户可依序访问更早记录直到最旧一条
