# direct-access-gateway Specification

## Purpose

为供应商 C 访问网关提供持有者绑定挑战与一次性消费, 通过 Fabric 原生事件维持核验缓存, 并在 SQLite 原子事务内结合可信时钟, 风险上下文与 OPA/Rego 策略完成询价, 幂等下单及决策审计.

## Requirements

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

### Requirement: 一次性挑战签发与防重放消费
C 网关 SHALL 通过 `POST /auth/challenges` 签发包含 32 字节无填充 base64url 随机 `nonce` 与 30 秒有效期的一次性挑战, 绑定 `actor`, `taskId`, `requestHash` 与受众 `aud`. 持有者 `KB-JWT` 验证通过后, 挑战 SHALL 在 SQLite 事务内原子标记为已消费, 重复使用返回 `CHALLENGE_REPLAY`.

#### Scenario: 已消费挑战重放被拦截
- **WHEN** 客户端携带已被消费的 `challengeId` 再次提交 `POST /access/execute`
- **THEN** C 网关拒绝执行并返回 `CHALLENGE_REPLAY`, 不产生业务副作用

### Requirement: 内嵌 OPA 动态准入与 SQLite 原子提交
C 网关 SHALL 内嵌 OPA/Rego 策略引擎, 在 SQLite `BEGIN IMMEDIATE` 原子事务内结合当前任务风控等级 (`NORMAL`/`ELEVATED`/`BLOCKED`), 锁定报价总额, 委托上限与网关统一注入的可信时钟源 (到期当秒拒绝) 完成最终策略求值, 并同事务提交挑战消费, 业务写入与 `decisions` 审计记录. `NORMAL` 允许额度内询价与下单, `ELEVATED` 仅允许询价, `BLOCKED` 全拒绝.

#### Scenario: 风险升级为 ELEVATED 后拒单但允许询价
- **WHEN** 任务风控等级更新为 `ELEVATED`, B1 持有效委托先后发起 `quote.read` 与 `order.create`
- **THEN** 询价通过, 下单被 OPA 策略拒绝并返回 `POLICY_DENIED`

#### Scenario: 到期当秒在最终事务内拒绝执行
- **WHEN** 请求进入最终事务时网关统一时钟已到达或超过委托或报价的 `exp`
- **THEN** C 网关返回 `GRANT_EXPIRED` 或 `QUOTE_EXPIRED`, 不写入订单

### Requirement: 不可变报价, 额度核验与唯一幂等下单
C 网关 SHALL 按本地商品目录 (P1=80000 分, P2=120000 分) 为授权通过的 `quote.read` 生成绑定 `actor`, `taskId` 与商品的不可变报价; 处理 `order.create` 时锁定原报价核对归属与真实总额 (800 元通过, 1200 元超额返回 `AMOUNT_LIMIT_EXCEEDED`), 并以 `(actor, taskId, action, idempotencyKey)` 唯一约束保障同请求幂等复用原结果, 同键异摘要返回 `IDEMPOTENCY_CONFLICT`, 且支持 `GET /decisions` 与 `GET /orders` 只读审计查询.

#### Scenario: 800 元成单与 1200 元超额拒单
- **WHEN** `G2` 单笔上限为 1000 元, B1 分别凭有效报价提交 800 元 (P1) 与 1200 元 (P2) 下单请求
- **THEN** 800 元订单成功落库并记录 `ALLOW` 决策; 1200 元订单返回 `AMOUNT_LIMIT_EXCEEDED` 且无订单写入

#### Scenario: 相同业务键重试保持幂等
- **WHEN** B1 使用相同 `idempotencyKey` 与相同请求摘要持新挑战重试下单
- **THEN** C 网关返回已创建的原 `orderId` 且不生成重复订单
