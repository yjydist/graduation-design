# Spec Delta

## ADDED Requirements

### Requirement: 通用未知动作核账与审计权限隔离

框架钱包侧在发送有副作用动作前 SHALL 在 `client_actions` 持久化意图锁 (`OUTCOME_UNKNOWN`), 响应丢失且原路径撤销或超时时 SHALL 递增 `sendRevision` 停发延迟工作进程, 并经角色绑定通道向资源方 `POST /internal/reconciliation-cases` (无 `/v1`) 登记通用核账案 (同 `caseId` 不可变). `POST /audit/reconciliations` SHALL 仅允许获准审计员执行, 非审计员返回 `403 AUDIT_FORBIDDEN` 且不泄露结果是否存在.

#### Scenario: 写操作响应丢失且祖先撤销后经通用核账找回原结果并复核历史 h 小于 r

- **WHEN** 叶子主体提交合法写操作后网关已提交但响应截断, 随后祖先委托在块 `r` 被撤销, 请求方停发后发起通用核账单与审计请求
- **THEN** 审计员锁定挑战并集与通用 `business_keys` 确认原结果存在, 返回 `CREATED` 与原结果标识, 对创建决策 `d1` 复核 `h < r` 与原探针期限得出 `MATCHED`
- **AND** 网关原子持久化审计记录与回执并经 `POST /internal/reconciliation-receipts` 幂等投递, 迟到的 `UNKNOWN` 回执不重开已完结意图

#### Scenario: 非授权审计员调用核账接口被拒绝且并发过期挑战被安全拦截

- **WHEN** 非审计员直接调用 `POST /audit/reconciliations`, 或同键并发的两个挑战其一在等锁时恰达 `expiresAt` 而另一挑战仍有效
- **THEN** 非审计员调用返回 `403 AUDIT_FORBIDDEN` 且不泄露业务状态; 等锁后过期的挑战按锁后 `clock_timestamp()` 返回 `401 CHALLENGE_EXPIRED` 且不被消费, 另一有效挑战完成唯一执行

## MODIFIED Requirements

### Requirement: 挑战签发, 原值绑定与一次性消费

通用资源网关 (`framework/gateway`) SHALL 通过 `POST /auth/challenges` (无 `/v1`) 为提交 `{actor, taskId, requestHash}` 的客户端签发唯一 `challengeId`, 43 字符无填充 base64url `nonce`, 服务 `audience` 及 30 秒有效期限. 客户端提交 `POST /access/execute` 时 SHALL 原样绑定该 `nonce` 与通用请求摘要; 挑战至多一次终态消费.

#### Scenario: 原样绑定挑战并完成消费

- **WHEN** 客户端申请新挑战并在 30 秒有效期内提交与 `actor`, `taskId`, `requestHash` 和原样 `nonce` 字符串一致的合法 `KB-JWT`
- **THEN** 网关在事务提交时原子写入 `consumedAt` 并生成关联该挑战的终态 `decisionId`
- **AND** 后续再次提交相同 `challengeId` 返回 `409 CHALLENGE_REPLAY`, 无新增业务行或终态决策

#### Scenario: 拒绝未知, 替换绑定或已过期挑战

- **WHEN** 客户端分别提交不存在的 `challengeId`, 替换了合法 `nonce` 或 `requestHash` 的绑定, 或在 `now >= expiresAt` 时使用未消费挑战
- **THEN** 网关依次返回 `401 CHALLENGE_UNKNOWN`, `401 CHALLENGE_MISMATCH` 或 `401 CHALLENGE_EXPIRED` 且 `decisionId` 为 `null`
- **AND** 上述拒绝均不消费原未用挑战且不写入 `business_keys` 或业务表

#### Scenario: 钱包在首次发送的挑战过期后复用原请求

- **WHEN** 网关以无决策 ID 的 `CHALLENGE_EXPIRED` 明确拒绝首次发送
- **THEN** 钱包 SHALL 保留原意图为 `PENDING`, 允许用原请求和业务键申请新挑战后重试
- **AND** 若过期拒绝发生在已有不确定发送的重试中, 钱包 SHALL 保留原意图的 `OUTCOME_UNKNOWN` 状态

### Requirement: 策略包完整性校验与确定性 OPA 求值

通用网关 SHALL 通过 `framework/policy` 加载由框架基线策略与业务扩展 Rego 模块组成的确定性策略包, 校验 SHA-256, `JCS(manifest)`, `input.schema.json` 与部署 `RootRecord` 绑定. 求值 SHALL 禁用网络与 `time.now_ns()`, 框架基线规则核验身份, 委托链, 通用 `Constraints` 与风险等级, 业务扩展 Rego 规则判定领域准入.

#### Scenario: 拒绝篡改策略包或替换根的策略配置

- **WHEN** 策略包正文的 `.rego` 或配置发生未更新版本的修改, `input.schema.json` 缺失必需约束或结构不合规, 或 `trustRoots` 尝试将预置 T 根替换为其他根密钥或 DID
- **THEN** 策略包加载与预检立即拒绝该策略包, 网关不进入就绪状态且不采用该策略执行任何访问决策
- **AND** 自定义包在注入时也核对当前部署, 服务主体和实际可信根, 后续访问及历史复核使用同一绑定检查

#### Scenario: 按可信风险环境执行 quote.read 策略求值

- **WHEN** 采购扩展策略挂载在框架基线上且其余条件合法, 任务风险环境 `riskLevel` 分别为 `NORMAL`, `ELEVATED` 或 `BLOCKED`
- **THEN** `NORMAL` 与 `ELEVATED` 下的 `quote.read` 均由 OPA 返回唯一布尔 `true`
- **AND** `BLOCKED` 下返回 `403 POLICY_DENIED`, 不采信客户端自报字段, 求值异常一律拒绝

#### Scenario: 按可信风险环境与 C 独立准入执行 OPA 策略求值

- **WHEN** 分别在 `NORMAL`/`ELEVATED`/`BLOCKED` 下发起 `quote.read` 或 `order.create`, 或在采购扩展策略拒绝对应买方域, 商品, 角色或 `DOMAIN_AUTHORITY` 模式时提交合法请求
- **THEN** `order.create` 仅在 `NORMAL` 且未超 `Constraints` 上限时允许, `ELEVATED`/`BLOCKED` 下返回 `403 POLICY_DENIED`, 业务独立准入拒绝返回对应拒绝码且不自动降级切换模式

### Requirement: 锁后状态复核与到期当秒拒绝

通用资源网关执行 `POST /access/execute` (无 `/v1`) 时 SHALL 在 `READ COMMITTED` 事务中依次锁定 `challenges`, 协调 `business_keys` 占位, 共享锁定 `trusted_contexts`, 由 `ActionHandler.Prepare` 读取所需业务事实, 再共享锁定状态源检查点并复核块高/版本, 原探针期限与全部业务截止, 重跑 OPA 求值. 准备阶段可锁定业务行, 仅执行本地读取. 到达截止当秒 (`now == deadline`) SHALL 拒绝. 最终允许且需执行新业务动作时, SHALL 在同一事务调用 `PreparedAction.Execute`.

#### Scenario: 初验通过但锁后环境变为 BLOCKED 时拒绝且无业务效果

- **WHEN** 请求在 `NORMAL` 状态下通过初验, 但在网关取得 `trusted_contexts` 共享锁前观测器已提交 `BLOCKED`
- **THEN** 锁后最终 OPA 求值读取 `BLOCKED` 副本并拒绝放行, 返回 `403 POLICY_DENIED`
- **AND** 网关撤销暂存的 `business_keys` 占位, 跳过 `PreparedAction.Execute`, 仅提交挑战消费及记录包含锁后 `contextVersion` 的拒绝 `decisions`, 业务表无新增或修改

#### Scenario: 探针到期与业务期限到期当秒拒绝

- **WHEN** 本进程原探针到达单调期限 (`nowMono >= probe.deadlineMono`), 或锁后 `clock_timestamp()` 恰等于 `challenge.expiresAt`, `context.accessDeadline`, `policyDeadline`, `task.validUntil`, 域认证/凭证/委托 `exp`
- **THEN** 探针到期返回 `503 STATE_STALE`, 其余到期当秒在各自校验点拒绝放行, 无业务写入产生

### Requirement: 直接访问询价生成与业务键幂等

采购示范应用 (`apps/procurement`) SHALL 向 `framework/gateway` 注册 `quote.read` `ActionHandler`, 在通过框架锁后复核后按采购目录基准单价生成不可变报价行 (`quotes`), 设置 `validUntil = min(decision_at + 300, task.validUntil)`, 并由框架原子提交挑战消费, 审计决策与通用业务键.

#### Scenario: U 持 RP G0 直接询价成功及同键幂等重试

- **WHEN** 持有效授权链与真实凭证的采购主体经 `POST /access/execute` 发起 `quote.read` 并提交成功
- **THEN** 网关返回 `200` 及 `{decisionId, code:"ALLOW", result}` (包含报价), 数据库同时可见已消费挑战, 一条 `ALLOW` 决策与一份报价
- **AND** 有效期内使用新挑战与同键同摘要重试返回同一 `quoteId` 与新 `decisionId`, 同键异摘要返回 `409 IDEMPOTENCY_CONFLICT`

#### Scenario: 错误叶子私钥签名被拒绝

- **WHEN** 请求使用与登记 `appKeyId` 不匹配的错误 P-256 私钥签发 `KB-JWT`
- **THEN** 网关在验证持有者阶段返回 `401 SIGNATURE_INVALID` 且 `decisionId` 为 `null`, 原挑战未消费且无报价或业务键写入

#### Scenario: 拒绝历史资源短别名

- **WHEN** 请求使用非规范资源短别名发起 `quote.read`
- **THEN** 网关以统一结构化错误信封返回 `400 INVALID_SCHEMA` 且 `decisionId` 为 `null`, 原挑战未消费且无报价或业务键写入

#### Scenario: 原报价响应丢失或已确认过期

- **WHEN** 已提交报价的响应丢失, 或其有效期在任务继续执行前结束
- **THEN** 钱包 SHALL 先以原动作键和原入参重新授权. 原报价仍有效时返回同一报价. 收到含决策 ID 的 `QUOTE_EXPIRED` 后, 使用下一尝试键申请新报价
- **AND** 原请求与报价或订单响应一致时才完成意图. 无法确认的订单继续保留可核账状态

#### Scenario: 订单被明确拒绝后换用新报价

- **WHEN** C 已记录可重试的无副作用拒绝, B 在任务仍有效时提交新报价
- **THEN** 钱包 SHALL 保留原请求及拒绝决定, 封存原动作键, 并使用新的持久化键发送新尝试
- **AND** 响应丢失且业务结果未确认时, 钱包 SHALL 保留原请求, 原动作键及全部候选挑战用于核账

### Requirement: 模拟订单创建与双实例唯一订单约束

采购示范应用 (`apps/procurement`) SHALL 向 `framework/gateway` 注册 `order.create` `ActionHandler`, 在锁后复核中核验 `quoteId` 归属, 有效期与真实总额, 并由框架通用 `Constraints` (`amountMinor <= max`) 检查委托上限, 在共享主库上保证跨多个网关实例对同一 `(deployment_id, actor, task_id, action, idempotency_key)` 至多创建一笔不可变订单.

#### Scenario: RP 与 BM 模式下 800 元下单成功及 1200 元超额拒绝

- **WHEN** `B1` 持有效多跳委托 (`amountMinor` 约束为 `max 100000`) 分别在 `RESOURCE_PREAUTH` (RP) 与 `DOMAIN_AUTHORITY` (BM) 模式下取得 800 元与 1200 元报价并提交 `order.create`
- **THEN** 800 元订单提交成功返回 `200 {decisionId, code:"ALLOW", result}` (`status="CREATED"`), 数据库可见消费挑战, `ALLOW` 决策与唯一订单行
- **AND** 1200 元订单触发 `403 AMOUNT_LIMIT_EXCEEDED` 且无新订单行; 篡改金额触发 `409 AMOUNT_MISMATCH`; 引用他人或他任务报价返回 `403 QUOTE_SCOPE_MISMATCH`; 报价到期当秒返回 `409 QUOTE_EXPIRED`

#### Scenario: 锁后风险升级为 ELEVATED/BLOCKED 或采用 G1 撤销块后拒绝建单

- **WHEN** 持有有效报价的合法 `order.create` 在初验时满足条件, 但锁后可信环境变为 `ELEVATED`/`BLOCKED`, 或所采用的固定高度检查点已包含 `G1` 撤销块 `r`
- **THEN** 锁后风险为 `ELEVATED` 或 `BLOCKED` 时拒绝建单并返回 `403 POLICY_DENIED`; 采用 `G1` 撤销块后拒绝旧路径并返回 `403 ANCESTOR_INACTIVE`; 两种拒绝均不产生订单行

#### Scenario: 双网关实例同键并发仅产生一笔订单

- **WHEN** 两个共享同一业务主库的网关实例同时收到不同有效挑战但相同 `(actor, taskId, "order.create", idempotencyKey)` 与相同摘要的合法订单请求, 或随后收到同键异摘要请求
- **THEN** 同摘要并发仅创建一笔不可变订单并均返回同一 `orderId` (各自关联自己的 `decisionId`); 同键异摘要返回 `409 IDEMPOTENCY_CONFLICT` 且不新增订单

### Requirement: 网关锁外回执投递与平台只读观测契约

框架网关核账回执投递 SHALL 在短事务认领待送回执后释放 `FOR UPDATE` 行锁再发起远程 HTTP 投递, 获确认后再短事务标记完成. `framework/` 提供业务无关的强类型只读观测与上下文控制接口, 采购专属观测接口由 `apps/procurement` 提供, 使上层无需直查内部表或手写 Fabric Protobuf 解码.

#### Scenario: 回执投递不在数据库行锁内阻塞远程调用

- **WHEN** 核账服务向请求方投递待发回执且远端接收端延迟或超时
- **THEN** 投递逻辑在短事务认领回执后立即释放 PostgreSQL 行锁与连接再发 HTTP 请求, 不阻塞主库其他并发事务
- **AND** 远端返回确认后幂等标记已送达, 失败时保留原序号可供后续安全重投

#### Scenario: 并发投递和崩溃恢复沿用原回执序号

- **WHEN** 多个投递者同时选择同一待发回执, 或已有投递者在记录确认前中断
- **THEN** 独立的持久化租约保证同一回执仅有一个有效认领, 只有持有当前未过期令牌的投递者可以确认送达
- **AND** 后续投递者在租约到期后重新认领, 复用原回执内容, `sendRevision` 和 `checkNo`, 由接收端幂等处理

#### Scenario: 通过平台公开只读观测接口获取核对数据

- **WHEN** 运维或实验模块查询某次部署下的决策, 挑战, 业务键, 采购记录或更新任务可信风险上下文
- **THEN** 调用方直接经 `framework/` 与 `apps/procurement` 的公开观测接口获取强类型结果 (不含 `nonce` 等敏感字段), 不依赖 `pgx` 直查内部表
- **AND** 调用方可按部署检查点枚举已应用区块及提议写集, 按高度读取有效版本与原交易坐标

## REMOVED Requirements

### Requirement: 两实例未知订单核账与审计权限隔离

**Reason**: 原需求将通用未知动作核账契约与采购订单及 `/v1/` 路由耦合.
**Migration**: 迁移至新增的 `通用未知动作核账与审计权限隔离` 需求.
