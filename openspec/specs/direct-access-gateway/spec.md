# direct-access-gateway Specification

## Purpose

为供应商 C 访问网关提供挑战签发与一次性消费, OPA 策略包校验与确定性求值, 可信风险上下文管控, 锁后固定高度与时钟边界复核, 以及直接访问询价与业务键幂等事务.

## Requirements

### Requirement: 挑战签发, 原值绑定与一次性消费

C 网关 SHALL 通过 `POST /v1/auth/challenges` 为提交 `{actor, taskId, requestHash}` 的客户端签发唯一 `challengeId` 与 32 字节随机数编码的 43 字符无填充 base64url `nonce`, 固定服务配置 `audience` 及 30 秒有效期限. 客户端提交 `POST /v1/access/execute` 时 SHALL 原样绑定该 `nonce` 字符串与对应请求摘要; 挑战未消费前允许并发检查竞争且至多一次终态消费.

#### Scenario: 原样绑定挑战并完成消费

- **WHEN** 客户端申请新挑战并在 30 秒有效期内提交与 `actor`, `taskId`, `requestHash` 和原样 `nonce` 字符串一致的合法 `KB-JWT`
- **THEN** 网关在事务提交时原子写入 `consumedAt` 并生成关联该挑战的终态 `decisionId`
- **AND** 后续再次提交相同 `challengeId` 返回 `409 CHALLENGE_REPLAY`, 无新增业务行或终态决策

#### Scenario: 拒绝未知, 替换绑定或已过期挑战

- **WHEN** 客户端分别提交不存在的 `challengeId`, 替换了合法 `nonce` 或 `requestHash` 的绑定, 或在 `now >= expiresAt` 时使用未消费挑战
- **THEN** 网关依次返回 `401 CHALLENGE_UNKNOWN`, `401 REQUEST_BINDING_MISMATCH` 或 `401 CHALLENGE_EXPIRED` 且 `decisionId` 为 `null`
- **AND** 上述拒绝均不消费原未用挑战且不写入 `business_keys` 或 `quotes`

### Requirement: 策略包完整性校验与确定性 OPA 求值

C 网关 SHALL 加载包含 `manifest.json`, Rego v1, `input.schema.json` 及角色/资源配置的策略包, 按文件名排序校验 SHA-256 与 `JCS(manifest)` 摘要, 实质校验 `input.schema.json` 必需结构并强制 `trustRoots` 与部署 `RootRecord` 一致. 根权源与服务角色核验 SHALL 以已校验策略包为单一事实源. 求值 SHALL 禁用网络与 `time.now_ns()`, 计算 `supplierAcceptance` 并按 `quote.read` 与 `order.create` 风险及额度边界执行确定性求值.

Rego 模块 SHALL 使用 `package procurement` 且启用严格 built-in 错误处理. `supplierAcceptance` SHALL 根据已核验的 `authorizationMode`, `principalDomain`, `productId`, `quantity` 与当前策略接受列表计算.

#### Scenario: 拒绝篡改策略包或替换根的策略配置

- **WHEN** 策略包正文的 `.rego` 或配置发生未更新版本的修改, `input.schema.json` 缺失必需约束或结构不合规, 或 `trustRoots` 尝试将预置 T 根替换为其他根密钥或 DID
- **THEN** 策略包加载与预检立即拒绝该策略包, 网关不进入就绪状态且不采用该策略执行任何访问决策
- **AND** 自定义包在注入时也核对当前部署, C 服务和实际可信根, 后续访问及历史复核使用同一绑定检查

#### Scenario: 按可信风险环境执行 quote.read 策略求值

- **WHEN** 其余密码学, 身份路径与范围条件均合法时, 任务可信环境 `riskLevel` 分别为 `NORMAL`, `ELEVATED` 或 `BLOCKED`
- **THEN** `NORMAL` 与 `ELEVATED` 下的 `quote.read` 均由 OPA 返回唯一布尔 `true`
- **AND** `BLOCKED` 下 OPA 返回拒绝 (`403 POLICY_DENIED`), 不采信客户端自报的 `verified=true`, `NORMAL` 或 `supplierAcceptance=true`, 求值异常或 `undefined` 一律拒绝

#### Scenario: 按可信风险环境与 C 独立准入执行 OPA 策略求值

- **WHEN** 其余密码学, 身份路径与范围条件均合法时, 分别在 `NORMAL`/`ELEVATED`/`BLOCKED` 下发起 `quote.read` 或 `order.create`, 以及在 C 策略拒绝对应买方域, 商品, 角色或 `BUYER_MANDATE` 模式时提交合法 `PA` 根或 `C` 根请求
- **THEN** `quote.read` 在 `NORMAL`/`ELEVATED` 下允许而在 `BLOCKED` 下返回 `403 POLICY_DENIED`. `order.create` 仅在 `NORMAL` 且未超 `path.maxAmountMinor` 时允许, 在 `ELEVATED` 或 `BLOCKED` 下返回 `403 POLICY_DENIED`. C 独立准入拒绝时返回 `403 SUPPLIER_POLICY_DENIED` 且不自动降级切换模式
- **AND** 不采信客户端自报的 `verified=true`, `NORMAL` 或 `supplierAcceptance=true`, 求值异常或 `undefined` 一律拒绝

### Requirement: 锁后状态复核与到期当秒拒绝

C 网关执行 `POST /v1/access/execute` 时 SHALL 在 `READ COMMITTED` 事务中依次锁定 `challenges` 行, 协调 `business_keys` 占位, 共享锁定 `trusted_contexts` 行并共享锁定 `fabric_head` 检查点. 取得全部锁后, 网关 SHALL 比对初验块高/哈希, 使用 PostgreSQL `clock_timestamp()` 与单调钟复核原探针及全部业务截止并重跑 OPA 求值; 任一期限到达截止当秒 (`now == deadline`) SHALL 拒绝.

#### Scenario: 初验通过但锁后环境变为 BLOCKED 时拒绝且无业务效果

- **WHEN** `U` 持合法 `C -> U` 根授权在 `NORMAL` 状态下通过初验, 但在网关取得 `trusted_contexts` 共享锁前观测器已提交 `BLOCKED`
- **THEN** 锁后最终 OPA 求值读取 `BLOCKED` 副本并拒绝放行, 返回 `403 POLICY_DENIED`
- **AND** 网关撤销暂存的 `business_keys` 占位, 不生成 `quotes` 行, 仅提交挑战消费及记录包含锁后 `contextVersion` 的拒绝 `decisions`

#### Scenario: 探针到期与业务期限到期当秒拒绝

- **WHEN** 本进程原探针到达单调期限 (`nowMono >= probe.deadlineMono`), 或锁后 `clock_timestamp()` 恰等于 `challenge.expiresAt`, `context.accessDeadline`, `policyDeadline`, `task.validUntil`, 域认证/凭证/`G0` `exp`
- **THEN** 探针到期返回 `503 STATE_STALE`, 其余到期当秒在各自校验点拒绝放行, 无 `quotes` 行产生

### Requirement: 直接访问询价生成与业务键幂等

当 `U` 或受托主体持有效授权链与真实身份凭证, 以规范资源 URI `urn:grad:resource:C:quotes` 发起 `quote.read` 并通过锁后复核与 OPA 求值时, C 网关 SHALL 按目录基准单价 (`80000` 分) 生成不可变报价行 (`quotes`), 设置 `validUntil = min(decision_at + 300, task.validUntil)`, 并将挑战消费, 审计决策和 `(actor, taskId, action, idempotencyKey)` 业务键在同一事务提交. 网关 SHALL 拒绝非规范资源短别名, 并使用平台统一的结构化 REST 错误信封返回错误.

#### Scenario: U 持 RP G0 直接询价成功及同键幂等重试

- **WHEN** `U` 出示绑定当前部署的 `C -> U` `G0`, `U`/`C` 凭证, T 域认证与 `KB-JWT`, 以 `resource="urn:grad:resource:C:quotes"` 发起 `quote.read` 询价并提交成功
- **THEN** 网关返回 `200` 及 `{decisionId, code:"ALLOW", quote}` (`unitPriceMinor=80000`), 数据库同时可见已消费挑战, 一条 `ALLOW` 决策与一份报价
- **AND** 在报价有效期内使用新挑战与同一 `(actor, taskId, "quote.read", idempotencyKey)` 和相同请求摘要重试返回同一 `quoteId` 与新的 `decisionId`, 同键异摘要返回 `409 IDEMPOTENCY_CONFLICT`

#### Scenario: 错误叶子私钥签名被拒绝

- **WHEN** 请求使用与 `U` 登记 `appKeyId` 不匹配的错误 P-256 私钥签发 `KB-JWT`
- **THEN** 网关在验证持有者阶段返回 `401 SIGNATURE_INVALID` 且 `decisionId` 为 `null`, 原挑战未消费且无报价或业务键写入

#### Scenario: 拒绝历史资源短别名

- **WHEN** 请求使用旧资源别名 (如 `"quotes"` 或 `"urn:grad:resource:quotes"`) 发起 `quote.read`
- **THEN** 网关以统一结构化错误信封返回 `400 INVALID_SCHEMA` 且 `decisionId` 为 `null`, 原挑战未消费且无报价或业务键写入

### Requirement: 模拟订单创建与双实例唯一订单约束

C 网关 SHALL 扩展 `POST /v1/access/execute` 支持以规范资源 URI `urn:grad:resource:C:orders` 发起 `order.create`, 在锁后复核中核验 `quoteId` 归属, 有效期与真实总额, 检查整条委托链状态与 `path.maxAmountMinor` 上限, 并在共享业务主库上保证跨多个网关实例对同一 `(deployment_id, actor, task_id, idempotency_key)` 至多创建一笔不可变订单.

#### Scenario: RP 与 BM 模式下 800 元下单成功及 1200 元超额拒绝

- **WHEN** `B1` 持有效 `G0 -> G1 -> G2` (`G2` 单笔上限 `100000` 分) 分别在 RP 与 BM 模式下先取得有效报价 (`Q800` 为 `80000` 分, `Q1200` 为 `120000` 分), 再以 `resource="urn:grad:resource:C:orders"` 提交真实总额匹配的 `order.create` 请求
- **THEN** 800 元订单提交成功返回 `200 {decisionId, code:"ALLOW", order}` (`status="CREATED"`), 数据库可见消费挑战, `ALLOW` 决策与唯一订单行
- **AND** 1200 元真实订单触发 `403 AMOUNT_LIMIT_EXCEEDED` 且无新订单行; 篡改 `Q1200` 金额为 `80000` 分先触发 `409 AMOUNT_MISMATCH`; 引用其他主体或任务报价返回 `403 QUOTE_SCOPE_MISMATCH`; 报价到期当秒返回 `409 QUOTE_EXPIRED`

#### Scenario: 锁后风险升级为 ELEVATED/BLOCKED 或采用 G1 撤销块后拒绝建单

- **WHEN** 持有有效 `Q800` 的合法 `order.create` 在初验时满足条件, 但锁后可信环境变为 `ELEVATED`/`BLOCKED`, 或所采用的固定高度检查点已包含 `G1` 撤销块 `r`
- **THEN** 锁后风险为 `ELEVATED` 或 `BLOCKED` 时拒绝建单并返回 `403 POLICY_DENIED`; 采用 `G1` 撤销块后拒绝旧路径并返回 `403 ANCESTOR_INACTIVE`; 两种拒绝均不产生订单行

#### Scenario: 双网关实例同键并发仅产生一笔订单

- **WHEN** 两个共享同一业务主库的 C 网关实例同时收到不同有效挑战但相同 `(actor, taskId, "order.create", idempotencyKey)` 与相同摘要的合法订单请求, 或随后收到同键异摘要请求
- **THEN** 同摘要并发仅创建一笔不可变订单并均返回同一 `orderId` (各自关联自己的 `decisionId`); 同键异摘要返回 `409 IDEMPOTENCY_CONFLICT` 且不新增订单

### Requirement: 两实例未知订单核账与审计权限隔离

智能体侧恢复服务在发送 `order.create` 前 SHALL 在其独立维护的本地意图存储 (`client_actions`) 持久化意图锁 (`OUTCOME_UNKNOWN`), 当响应丢失且原路径被撤销或超时无法确认时 SHALL 递增 `sendRevision` 停发延迟工作进程, 并经角色绑定通道向网关 `POST /v1/internal/order-outcome-cases` 登记 `{caseId, sendRevision, deploymentId, request, requestHash, challengeIds}` (同一 `caseId` 内容不可变). C 网关数据边界 SHALL 仅维护服务端核账案例, 决策证据, 回执发件箱及业务主库表, 不承担智能体本地意图持久化. `POST /v1/audit/order-outcomes` SHALL 仅允许 `C` 审计员角色执行, 非审计员 (如 `B1` 或 `A` 域管理员) 调用 SHALL 返回 `403 AUDIT_FORBIDDEN` 且不得泄露订单是否存在.

#### Scenario: 订单响应丢失且 G1 撤销后经核账找回原订单并复核历史 h 小于 r

- **WHEN** `B1` 提交合法 `order.create` 后网关已成功提交但响应在返回前截断, 随后 `G1` 在块 `r` 被撤销, `B1` 重试触发 `403 ANCESTOR_INACTIVE` 并锁定本地意图停发后发起核账单与审计请求
- **THEN** `C` 审计员锁定挑战并集与业务键后确认订单与 `business_keys` 双向匹配, 返回 `CREATED` 与原 `orderId`, 并对创建决策 `d1` 复核 `h < r` 与原探针期限得出 `MATCHED`
- **AND** `C` 原子持久化审计记录与回执并投递至 `B` 端完结意图, 不新建第二笔订单且不改动原订单或原挑战行

#### Scenario: 非 C 审计员调用核账接口被拒绝且不泄露订单状态

- **WHEN** 分别以 `B1` 或 `A` 域管理员身份直接调用 `POST /v1/audit/order-outcomes`, 对照以 `C` 审计员身份查询同一提交记录
- **THEN** 非 `C` 审计员调用返回 `403 AUDIT_FORBIDDEN`, 响应体不泄露目标订单是否存在
- **AND** `C` 审计员调用正常返回核账与历史复核结果, 且原有报价, 订单, 业务键与挑战行均无变更

#### Scenario: 并发挑战其一在等锁时过期而另一有效挑战完成唯一建单

- **WHEN** `G1` 合法且 `Q800` 有效, 在不同秒签发两个挑战后并发提交同键同订单请求, 通过屏障使较早挑战在最终获锁时恰达 `expiresAt` 而另一挑战仍有效
- **THEN** 等锁后过期的请求按锁后 `clock_timestamp()` 返回 `401 CHALLENGE_EXPIRED` 且不消费该过期挑战
- **AND** 另一有效挑战完成 `order.create`, 业务主库恰存在一笔订单和一条 `ALLOW` 终态决策

#### Scenario: 未创建或未决订单与重复回执的确定性处理

- **WHEN** 核账服务收到已停发意图, 挑战清单或重复及迟到回执
- **THEN** 核账时 C 审计员 SHALL 按 `(actor, taskId, requestHash)` 枚举主库相关挑战并与请求 `challengeIds` 取并集按 ID 排序加锁, 随后锁定读取 `business_keys` 与 `orders`, 依主库事实返回 `CREATED` (附原 `orderId` 并执行历史 `h`/`r` 复核), `NOT_CREATED` (已验证停发与清单完整, 所有挑战均已消费拒绝或按锁后 `clock_timestamp()` 已过期且无待提交事务) 或 `UNKNOWN`; 读库或锁等待失败 SHALL 返回 `503` 以保持 B 端未知状态. 核账审计记录与回执 SHALL 原子持久化并经 `POST /v1/internal/order-outcome-receipts` 幂等交付 B 恢复服务, 同代次同序号同内容仅入库一次, 迟到的 `UNKNOWN` 回执不得重开已完结意图.
- **AND** 并发使用不同有效挑战提交同一订单键时, 若较早挑战在等锁时恰到 `expiresAt`, 该请求 SHALL 在不消费该挑战的前提下被拒绝, 另一有效挑战 SHALL 完成唯一建单.

### Requirement: 网关锁外回执投递与平台只读观测契约

C 网关核账回执投递 SHALL 采用单一权威实现, 在短事务认领待送回执后释放 `FOR UPDATE` 行锁再发起远程 HTTP 投递, 获确认后再短事务标记完成. 平台 SHALL 为运维核查与实验驱动提供强类型公开只读观测与上下文控制接口 (覆盖决策, 脱敏挑战, 报价, 订单, 业务键, 目录定价, 可信上下文与已应用块/版本视图), 使上层调用方无需直查 PostgreSQL 内部表或手写 Fabric Protobuf 解码.

#### Scenario: 回执投递不在数据库行锁内阻塞远程调用

- **WHEN** 核账服务向 B 端投递 `order_outcome_outbox` 回执且远端接收端延迟或超时
- **THEN** 投递逻辑在短事务读取/认领回执后立即释放 PostgreSQL 行锁与连接再发 HTTP 请求, 不阻塞同一主库上其他并发核账或订单事务
- **AND** 远端返回确认后幂等标记已送达, 失败时保留原序号可供后续安全重投

#### Scenario: 并发投递和崩溃恢复沿用原回执序号

- **WHEN** 多个投递者同时选择同一待发回执, 或已有投递者在记录确认前中断
- **THEN** 独立的持久化租约保证同一回执仅有一个有效认领, 只有持有当前未过期令牌的投递者可以确认送达
- **AND** 后续投递者在租约到期后重新认领, 复用原回执内容, `sendRevision` 和 `checkNo`, 由接收端幂等处理已收到的回执

#### Scenario: 通过平台公开只读观测接口获取核对数据

- **WHEN** 外部运维或实验模块查询某次部署下的决策, 挑战, 报价, 订单, 业务键或更新任务可信风险上下文
- **THEN** 调用方直接经平台公开观测与上下文接口获取强类型结果 (不含 `nonce` 等敏感字段), 不依赖 `pgx` 直查网关表或通过 `httptest` 绕道 HTTP 路由
- **AND** 调用方可按部署检查点枚举已应用区块及提议写集, 按高度读取有效版本与原交易坐标, 区分删除标记和缺失记录
