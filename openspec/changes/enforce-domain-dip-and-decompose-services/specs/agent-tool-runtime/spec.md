# Spec Delta

## ADDED Requirements

### Requirement: 平台全局 HTTP 异常处理与严格 mTLS 鉴权

L3 所有 HTTP 服务 (`gateway`, `registry`, `workbench`, `interdomain`) SHALL 共享单一权威的全局错误映射器与严格有界 JSON 解码管道: 相同规范错误码跨服务映射一致 HTTP 状态码与 `ErrorEnvelope`, 未编码内部错误映射为 `5xx` 而非 `400`/`409`, 统一校验 `application/json`, 256 KiB 上限, `X-Request-Id` 透传与 JSON 404/405. 真实 X.509 mTLS 证书解析 SHALL 严格 fail-closed, 缺失 `Role`/`DID`/`MSPID` 或出现重复 MSP SAN 时一律拒绝认证.

#### Scenario: 全站 L3 服务对相同规范错误码与未编码错误返回一致状态码

- **WHEN** `gateway`, `registry`, `workbench` 与 `interdomain` 分别遇到相同规范协议错误码 (如 `SIGNATURE_INVALID`, `CHALLENGE_REPLAY`, `BINDING_MISMATCH`), 非法 `Content-Type`, 超 256 KiB 载荷或未编码数据库连接故障
- **THEN** 全部服务经唯一全局映射器返回一致的 HTTP 状态码与 `ErrorEnvelope`, 未编码故障返回 `500`/`503` 而非 `400`/`409`, 未知路由与非法方法统一返回 JSON 错误信封
- **AND** C 在已有登记操作后发布根材料失败时仍返回统一错误信封, 用 `X-Original-Operation-Id` 关联原操作并允许按原请求继续交付

#### Scenario: 真实 mTLS 证书缺失身份字段或含重复 MSP SAN 时被拒绝

- **WHEN** 内部 mTLS 端点收到缺失 `OU` 角色, 缺失 `did:` SAN, 缺失 `urn:grad:msp:` SAN 或携带多个 `urn:grad:msp:` SAN 的真实客户端证书
- **THEN** mTLS 身份解析返回未认证并由服务以 `403` 拒绝, 不默许空角色或后者静默覆盖前者

### Requirement: 锁外异步任务生命周期与进程优雅停机

平台所有域内与域间编排 SHALL 禁止在 PostgreSQL 事务, 行锁或连接池会话锁内执行远程 HTTP, Fabric gRPC, bcrypt 哈希或长耗时 LLM 循环, 改以短事务状态租约保证并发互斥. 后台工作协程 SHALL 绑定可取消上下文并通过 `log/slog` 输出结构化错误与运维日志, 严禁静默丢弃运行错误; `ledgerctl` 与 `workbench` 进程 SHALL 响应 `SIGINT`/`SIGTERM` 完成优雅停机, 工作台 HTTP 服务端 SHALL 配置明确写超时.

#### Scenario: 慢速外部调用不占用数据库连接池锁且进程可优雅停机

- **WHEN** 管理受理, 账号登录, 采购运行或派单执行触发 Fabric gRPC, bcrypt 或 LLM 推理循环, 或向运行中的 `ledgerctl mcp` / `workbench` 发送 `SIGTERM`
- **THEN** 外部调用前释放 PostgreSQL 事务与会话咨询锁 (以持久化状态租约防止重复执行), 后台循环错误写入结构化日志而非静默丢弃
- **AND** 收到 `SIGTERM` 后进程取消上下文, 排空在途工作与连接池后干净退出
- **AND** `ledgerctl mcp` 限时排空受阻的 stdout. 工作台控制请求遇到已占用的运行租约时返回 `409 STATE_CHANGED`, 允许按相同键重试

## MODIFIED Requirements

### Requirement: 基于官方 MCP SDK 的确定性钱包与协议工具服务

系统 SHALL 将 L2 确定性钱包领域核与 L3 官方 MCP Go SDK 工具服务显式解耦. L3 MCP 服务 SHALL 封装 6 个强类型钱包工具 (MCP 工具 Schema 归属 L3), 隔离私钥与披露盐值, 遇未知 stage 时 fail-closed 且不将未编码内部错误误标为 `INVALID_SCHEMA`. L2 钱包层 SHALL 仅通过纯抽象出站端口与持久化接口交互 (`delegate_grant` 与 `replace_grant` 均拒绝 `maxAmountMinor <= 0`), 同时支持进程内与 `ledgerctl mcp` stdio 传输.

#### Scenario: 私钥隔离与发送前意图锁持久化

- **WHEN** 上层通过 MCP `tools/call` 调用 `inspect_wallet`, `delegate_grant`, `replace_grant`, `request_quote`, `create_order` 或 `reconcile_order`
- **THEN** 工具输出仅包含业务摘要, 委托约束, 报价, 订单或核账结果, 不得包含应用私钥字节或原始披露盐值
- **AND** `create_order` 在请求 C 网关前必先经 L2 持久化接口写入 `client_actions` 意图行 (`OUTCOME_UNKNOWN`, `actionId`, `requestHash`, `idempotencyKey`, `sendRevision`), 挑战 `nonce` 原样绑定与 `KB-JWT` 签名均由 L2 确定性核完成
- **AND** `inspect_wallet` 读取意图仓储失败时返回 `STATE_UNAVAILABLE`, 两种 MCP 入口均以 `INVALID_SCHEMA` 拒绝 `delegate_grant` 的非正额度

#### Scenario: 进程内与 stdio 标准 MCP 传输一致工作

- **WHEN** L4 智能体编排器通过 `mcp.NewInMemoryTransports()`, 或外部 MCP 客户端通过 `ledgerctl mcp` stdio 进程连接 L3 `mcp.Server` 并执行 `tools/list` 与 `tools/call`
- **THEN** 两类传输返回的 JSON Schema 与工具执行结果一致, L2 确定性钱包操作同时可供高频基准测试直接调用

#### Scenario: replace_grant 与 reconcile_order 工具确定性执行改派与未知订单核账

- **WHEN** 上层分别向 `replace_grant` 提交非正额度或合法改派 `B2`, 以及在 `create_order` 响应截断且上级撤销后调用 `reconcile_order` 停发并提交核账单
- **THEN** `maxAmountMinor <= 0` 的 `replace_grant` 立即返回规范 schema 拒绝码; 合法 `replace_grant` 校验 `A1` 权限与约束收缩后执行链上 `ReplaceGrant` 并完成对 `B2` 的新材料逐跳交付
- **AND** 已提交但缺少签发域认证材料时返回 `MATERIAL_NOT_SYNCED`, 精确重试沿用原签名和原交易完成交付, 同键异参拒绝
- **AND** `reconcile_order` 递增 `sendRevision` 锁定原意图拒绝延迟重发, 经出站端口提交核账单并取回 `CREATED`/`NOT_CREATED`/`UNKNOWN` 回执后脱敏返回恢复结果

### Requirement: 五层单向依赖与智能体协议隔离边界

平台模块 (`grad/platform`) SHALL 严格按五层单向依赖与 L2 依赖反转 (DIP) 组织: `core/domain/...` 禁止导入 `pgx`, `pgxpool`, `net/http`, `internal/httpx` 或磁盘 `os` 读取; `service/api/*` 禁止横向互导; 生产代码禁止导入 `internal/testutil`; `cmd/` 必须经 `bootstrap/` 装配且禁直连 `core/`. L4 `agent/` 仅经标准 MCP 调用 L3, 共享单工具循环, 共享脱敏包与可展开错误链, 业务目录与草稿校验唯一归口 L2, 全部红线由 `arch_test.go` 静态阻断.

#### Scenario: L4 Agent 与 L3 服务层满足单向导入红线

- **WHEN** 运行平台单元测试 (含 `arch_test.go`) 静态扫描 `grad/platform/...` 全部生产与测试包的导入图
- **THEN** `platform/core/domain/...` 生产代码不含 `pgx`, `pgxpool`, `net/http`, `internal/httpx`, 磁盘 `os` 读取或上层包; `platform/service/api/*` 零横向互导且不含 `pgx`/`fabric`/`agent`
- **AND** `platform/agent/...` 不含 `core/...`, `service/api/...`, `pgx` 或 `fabric-gateway`; 生产代码不含 `internal/testutil`; `platform/cmd/...` 不含 `core/...`
- **AND** L4 禁止直接导入 L3 实现和出站适配器, L2 领域生产代码通过 `core/ledger` 根包使用账本契约
- **AND** 任何新增越层或机制污染导入都会立即导致架构校验测试失败

#### Scenario: 单域二进制通过标准 MCP 协议隔离 L4 与 L3

- **WHEN** A/B/C 域后端进程启动并处理采购对话, A1 转委托及 B1 询价下单流程
- **THEN** L4 编排层通过标准 MCP 会话 (`*mcp.ClientSession` 或进程内传输) 调用 L3 MCP Server 暴露的受限工具集, 业务目录由 L2 注入且草稿校验唯一归口 L2 `Draft.Validate`, L2 钱包与 L4 LLM 共用同一脱敏实现并保留 `%w` 错误链
- **AND** `platform/bootstrap` 与 `platform/cmd` 仅承担依赖注入装配与生命周期管理, 不承载业务领域判断, 协议状态机或测试夹具扫描逻辑
