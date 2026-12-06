# direct-access-gateway Spec Delta

## MODIFIED Requirements

### Requirement: 原生链码事件驱动内存缓存与断流降级
C 网关 SHALL 通过官方 `fabric-gateway` SDK 订阅 `network.ChaincodeEvents(ctx, "authregistry")`, 对 `VerifyChainState` 返回的原子快照与静态验签结果维护容量有界的内存缓存, 并以具名核验结果返回快照, 缓存命中标志与最近观测区块号. 收到已提交的 `RegistryChanged` 事件后 SHALL 立即失效受影响的缓存条目并记录到容量有界的近期事件缓冲中; 事件流中断时 SHALL 立即清空缓存并自动降级直调 `VerifyChainState`, 直到事件流重连成功. C 网关 SHALL 提供受实例管理 Bearer 令牌保护的只读 `GET /events` 接口, 返回近期观测到的结构化 `RegistryChanged` 事件 (`txId`, `block`, `kind`, `id`, `status`, `observedUnixNs`).

#### Scenario: 撤销事件即时失效网关缓存
- **WHEN** `G2` 已命中 C 网关内存缓存, 随后 `RevokeGrant(G1)` 在 Fabric 提交确认
- **THEN** C 网关收到 `RegistryChanged` 事件后立即清除关联缓存, 下一次凭 `G2` 发起的请求返回 `ANCESTOR_INACTIVE`

#### Scenario: 事件流断连自动安全降级
- **WHEN** C 网关与 Peer 的 `ChaincodeEvents` 流异常断开
- **THEN** C 网关清空本地缓存并改为直接调用 `EvaluateTransaction("VerifyChainState")` 完成核验

#### Scenario: 管理令牌查询结构化链码事件观测
- **WHEN** 调用方携带有效实例管理令牌请求 `GET /events`, 或不带令牌请求该接口
- **THEN** 携带有效令牌时返回近期 `RegistryChanged` 事件 JSON 数组 (含 `txId`, `block`, `kind`, `id`, `status`, `observedUnixNs`), 缺少或令牌无效时返回 `403` 与 `UNAUTHORIZED`

### Requirement: 内嵌 OPA 动态准入与 SQLite 原子提交
C 网关 SHALL 内嵌 OPA/Rego 策略引擎, 在 SQLite `BEGIN IMMEDIATE` 原子事务内结合当前任务风控等级 (`NORMAL`/`ELEVATED`/`BLOCKED`), 锁定报价总额, 委托上限与网关统一注入的可信时钟源 (到期当秒拒绝) 完成最终策略求值, 并同事务提交挑战消费, 业务写入与 `decisions` 审计记录. `NORMAL` 允许额度内询价与下单, `ELEVATED` 仅允许询价, `BLOCKED` 全拒绝.

#### Scenario: 风险升级为 ELEVATED 后拒单但允许询价
- **WHEN** 任务风控等级更新为 `ELEVATED`, B1 持有效委托先后发起 `quote.read` 与 `order.create`
- **THEN** 询价通过, 下单被 OPA 策略拒绝并返回 `POLICY_DENIED`

#### Scenario: 到期当秒在最终事务内拒绝执行
- **WHEN** 请求进入最终事务时网关统一时钟已到达或超过委托或报价的 `exp`
- **THEN** C 网关返回 `GRANT_EXPIRED` 或 `QUOTE_EXPIRED`, 不写入订单
