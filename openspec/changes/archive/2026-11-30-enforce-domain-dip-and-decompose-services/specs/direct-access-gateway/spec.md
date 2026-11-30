# Spec Delta

## ADDED Requirements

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

## MODIFIED Requirements

### Requirement: 策略包完整性校验与确定性 OPA 求值

C 网关 SHALL 加载包含 `manifest.json`, Rego v1, `input.schema.json` 及角色/资源配置的策略包, 按文件名排序校验 SHA-256 与 `JCS(manifest)` 摘要, 实质校验 `input.schema.json` 必需结构并强制 `trustRoots` 与部署 `RootRecord` 一致; 根权源与服务角色核验 SHALL 以已校验策略包为单一事实源. 求值 SHALL 禁用网络与 `time.now_ns()`, 计算 `supplierAcceptance` 并按 `quote.read` 与 `order.create` 风险及额度边界执行确定性求值.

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
- **THEN** `quote.read` 在 `NORMAL`/`ELEVATED` 下允许而在 `BLOCKED` 下返回 `403 POLICY_DENIED`; `order.create` 仅在 `NORMAL` 且未超 `path.maxAmountMinor` 时允许, 在 `ELEVATED` 或 `BLOCKED` 下返回 `403 POLICY_DENIED`; C 独立准入拒绝时返回 `403 SUPPLIER_POLICY_DENIED` 且不自动降级切换模式
- **AND** 不采信客户端自报的 `verified=true`, `NORMAL` 或 `supplierAcceptance=true`, 求值异常或 `undefined` 一律拒绝
