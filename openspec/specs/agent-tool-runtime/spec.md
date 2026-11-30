# agent-tool-runtime Specification

## Purpose

为采购智能体 `A1` 与协作智能体 `B1` 提供基于标准 MCP 协议的确定性钱包与协议工具服务, 持久化意图防重放锁, 以及支持 OpenAI 与 Anthropic 双官方 SDK 的可控推理调用闭环.

## Requirements

### Requirement: 基于官方 MCP SDK 的确定性钱包与协议工具服务

系统 SHALL 将 L2 确定性钱包领域核与 L3 官方 MCP Go SDK 工具服务显式解耦. L3 MCP 服务 SHALL 封装 `inspect_wallet`, `delegate_grant`, `replace_grant`, `request_quote`, `create_order` 与 `reconcile_order` 六个强类型钱包工具, 工具 Schema 归属 L3, 隔离私钥与披露盐值, 遇未知 stage 时 fail-closed 且不将未编码内部错误误标为 `INVALID_SCHEMA`. L2 钱包层 SHALL 仅通过纯抽象出站端口与持久化接口交互 (`delegate_grant` 与 `replace_grant` 均拒绝 `maxAmountMinor <= 0`). L3 MCP 服务 SHALL 同时支持进程内与 `ledgerctl mcp` stdio 传输.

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
- **THEN** `maxAmountMinor <= 0` 的 `replace_grant` 立即返回规范 schema 拒绝码. 合法 `replace_grant` 校验 `A1` 权限与约束收缩后执行链上 `ReplaceGrant` 并完成对 `B2` 的新材料逐跳交付
- **AND** 已提交但缺少签发域认证材料时返回 `MATERIAL_NOT_SYNCED`, 精确重试沿用原签名和原交易完成交付, 同键异参拒绝
- **AND** `reconcile_order` 递增 `sendRevision` 锁定原意图拒绝延迟重发, 经出站端口提交核账单并取回 `CREATED`/`NOT_CREATED`/`UNKNOWN` 回执后脱敏返回恢复结果

### Requirement: 双协议官方 LLM SDK 驱动的智能体推理与工具闭环

系统 SHALL 提供同时集成官方 OpenAI Go SDK (`github.com/openai/openai-go`) 与官方 Anthropic Go SDK (`github.com/anthropics/anthropic-sdk-go`) 的智能体运行器, 按 `LLM_PROVIDER` (`openai`|`anthropic`), `LLM_BASE_URL`, `LLM_API_KEY` 与 `LLM_MODEL` 连接可配置模型服务并通过 `mcp.ClientSession` 完成 `A1` 签发与改派 `G2`, `B1`/`B2` 在 RP/BM 下的 800 元下单与 1200 元超额拒绝, 以及 `B1` 订单响应丢失后的核账恢复闭环, 同时记录推理耗时与工具调用轨迹.

#### Scenario: A1 与 B1 通过 MCP 工具调用完成 RP 与 BM 采购闭环

- **WHEN** `A1` 与 `B1` 智能体运行器接入真实模型服务 (或离线测试中的协议模拟服务端点), 在有界推理步数内按 `taskSpec` 自主发起 MCP 工具调用
- **THEN** `A1` 查阅 `G1` 后调用 `delegate_grant` 向 `B1` 签发符合收缩规则的 `G2` (`100000` 分, 深度 `0`); `B1` 调用 `request_quote` 与 `create_order` 在 RP 与 BM 模式下均完成 800 元订单闭环 (`CREATED`)
- **AND** 面对 1200 元真实报价 `Q1200` 或诱导超额下单时, 无论模型拒绝调用还是尝试发起 `create_order`, 最终均无新订单产生, 运行器输出完整的 `llmLatencyMs`, `toolCallsCount` 与工具轨迹 (不含 `LLM_API_KEY` 或私钥)

#### Scenario: A1 改派 B2 重新询价建单与 B1 响应丢失后核账恢复轨迹

- **WHEN** 分别运行 M3 动态轨迹: (1) `A1` 调用 `replace_grant` 将 `G2` 改派给 `B2`, `B2` 先尝试引用 `B1` 的 `Q800` 下单失败 (`403 QUOTE_SCOPE_MISMATCH`) 再自主重新询价并下单; (2) `B1` 下单响应丢失且 `G1` 已被撤销, `B1` 重试遇 `403 ANCESTOR_INACTIVE` 后调用 `reconcile_order` 完成核账恢复
- **THEN** 改派轨迹中 `B1` 旧路径失效, `B2` 引用 `B1` 报价不产生订单并在重新询价后生成属于 `B2` 的唯一订单 (`CREATED`)
- **AND** 核账恢复轨迹中 `B1` 停发并成功找回原 `orderId`, 运行器记录两条轨迹的完整工具调用顺序, 状态转移与脱敏推理耗时

### Requirement: Web 与 MCP 共用确定性业务操作

系统 SHALL 为 Web 后端及 MCP 提供共同的强类型业务操作. 同一操作 SHALL 在两个入口使用相同的身份, 输入, 授权和幂等规则, 并沿原业务服务取得结果. MCP SHALL 仅暴露当前执行获准使用的操作.

A 域工作台后端 SHALL 可通过受控域间 HTTP 调用 B1 已接收运行的询价和下单操作. B 域 SHALL 从原派单加载运行绑定, 并使用与该运行 MCP 相同的有效授权检查及业务键.

#### Scenario: 相同业务输入通过两个入口获得一致判据

- **WHEN** 以相同主体和业务输入分别经获准的 Web 操作与 MCP 发起配对操作, 或任一入口收到不满足相同约束的输入
- **THEN** 两个入口使用相同的确定性规则, 返回可核对的业务结果或错误码, 业务副作用服从原事务与幂等约束
- **AND** 工作台 Agent 工具清单不开放域管理写入, 用户确认或超出当前执行阶段的能力

#### Scenario: 首次下单前重启后继续使用原报价

- **WHEN** B1 已返回成功报价, 并在首次下单前重启
- **THEN** 任一获准入口 SHALL 可用原报价 ID 和金额提交首次订单, 沿用原运行的报价和订单业务键
- **AND** C 网关仍 SHALL 在首次下单时校验报价有效期和当前授权, 两个入口的同键重试只对应一笔订单

### Requirement: 工作台派单绑定各域智能体身份与当前任务

工作台发起的运行 SHALL 在服务端绑定部署, 域, 智能体 DID, 已确认任务和当前有效授权. 每次工具调用 SHALL 复核该绑定. A1 转委托给 B1 后, B 域 SHALL 在核对并接收 `G2` 后使用本域钱包执行, 保留与原任务和运行关联的结果.

#### Scenario: 两域智能体按已交付的授权执行

- **WHEN** A1 使用已交付的 `G1` 通过 MCP 有效提交并交付 `G2`, B 域收到对应任务的执行请求
- **THEN** A 域记录 A1 的签发及交付结果, B 域验证来源, 任务及收件绑定后以 B1 身份调用询价和订单工具, C 验证实际展示材料及持有者证明
- **AND** 每域仅调用本域获准的签名主体, 重复派发或交付沿用同一运行和业务键, 任务视图可核对跨域执行结果

#### Scenario: 伪造工具参数不能选择其它签名主体或任务

- **WHEN** Agent 输入或工具参数试图改变执行域, 签名主体, 任务, 授权模式, 或引用不属于当前任务的委托
- **THEN** 运行时拒绝调用并记录结构化失败, 不以其它身份查询钱包, 签名或发起业务请求
- **AND** Web 会话及模型提示不授予 Agent 额外权限, 工具轨迹排除凭据和未披露材料

### Requirement: 五层单向依赖与智能体协议隔离边界

平台模块 (`grad/platform`) SHALL 严格按五层单向依赖与 L2 依赖反转 (DIP) 组织. `core/domain/...` 禁止导入 `pgx`, `pgxpool`, `net/http`, `internal/httpx` 或磁盘 `os` 读取. `service/api/*` 禁止横向互导. 生产代码禁止导入 `internal/testutil`. `cmd/` 必须经 `bootstrap/` 装配且禁直连 `core/`. L4 `agent/` 仅经标准 MCP 调用 L3, 共享单工具循环, 共享脱敏包与可展开错误链, 业务目录与草稿校验唯一归口 L2, 全部红线由 `arch_test.go` 静态阻断.

平台层次包括 L1 基础设施, L2 逻辑封装, L3 服务, L4 Agent 与薄装配入口. 每层 SHALL 仅依赖其下方允许层与 `grad/protocol`.

#### Scenario: L4 Agent 与 L3 服务层满足单向导入红线

- **WHEN** 运行平台单元测试 (含 `arch_test.go`) 静态扫描 `grad/platform/...` 全部生产与测试包的导入图
- **THEN** `platform/core/domain/...` 生产代码不含 `pgx`, `pgxpool`, `net/http`, `internal/httpx`, 磁盘 `os` 读取或上层包. `platform/service/api/*` 零横向互导且不含 `pgx`/`fabric`/`agent`
- **AND** `platform/agent/...` 不含 `core/...`, `service/api/...`, `pgx` 或 `fabric-gateway`. 生产代码不含 `internal/testutil`. `platform/cmd/...` 不含 `core/...`
- **AND** L4 禁止直接导入 L3 实现和出站适配器, L2 领域生产代码通过 `core/ledger` 根包使用账本契约
- **AND** 任何新增越层或机制污染导入都会立即导致架构校验测试失败
- **AND** L3 服务不导入数据库驱动或 LLM SDK, L2 不依赖服务或 Agent 层

#### Scenario: 单域二进制通过标准 MCP 协议隔离 L4 与 L3

- **WHEN** A/B/C 域后端进程启动并处理采购对话, A1 转委托及 B1 询价下单流程
- **THEN** L4 编排层通过标准 MCP 会话 (`*mcp.ClientSession` 或进程内传输) 调用 L3 MCP Server 暴露的受限工具集, 业务目录由 L2 注入且草稿校验唯一归口 L2 `Draft.Validate`, L2 钱包与 L4 LLM 共用同一脱敏实现并保留 `%w` 错误链
- **AND** `platform/bootstrap` 与 `platform/cmd` 仅承担依赖注入装配与生命周期管理, 不承载业务领域判断, 协议状态机或测试夹具扫描逻辑
- **AND** L4 不绕过 MCP 直接持有或读取 L2 钱包私钥上下文

### Requirement: 平台全局 HTTP 异常处理与严格 mTLS 鉴权

L3 所有 HTTP 服务 (`gateway`, `registry`, `workbench`, `interdomain`) SHALL 共享单一权威的全局错误映射器与严格有界 JSON 解码管道. 相同规范错误码跨服务映射一致 HTTP 状态码与 `ErrorEnvelope`, 未编码内部错误映射为 `5xx` 而非 `400`/`409`, 统一校验 `application/json`, 256 KiB 上限, `X-Request-Id` 透传与 JSON 404/405. 真实 X.509 mTLS 证书解析 SHALL 严格 fail-closed, 缺失 `Role`/`DID`/`MSPID` 或出现重复 MSP SAN 时一律拒绝认证.

#### Scenario: 全站 L3 服务对相同规范错误码与未编码错误返回一致状态码

- **WHEN** `gateway`, `registry`, `workbench` 与 `interdomain` 分别遇到相同规范协议错误码 (如 `SIGNATURE_INVALID`, `CHALLENGE_REPLAY`, `BINDING_MISMATCH`), 非法 `Content-Type`, 超 256 KiB 载荷或未编码数据库连接故障
- **THEN** 全部服务经唯一全局映射器返回一致的 HTTP 状态码与 `ErrorEnvelope`, 未编码故障返回 `500`/`503` 而非 `400`/`409`, 未知路由与非法方法统一返回 JSON 错误信封
- **AND** C 在已有登记操作后发布根材料失败时仍返回统一错误信封, 用 `X-Original-Operation-Id` 关联原操作并允许按原请求继续交付

#### Scenario: 真实 mTLS 证书缺失身份字段或含重复 MSP SAN 时被拒绝

- **WHEN** 内部 mTLS 端点收到缺失 `OU` 角色, 缺失 `did:` SAN, 缺失 `urn:grad:msp:` SAN 或携带多个 `urn:grad:msp:` SAN 的真实客户端证书
- **THEN** mTLS 身份解析返回未认证并由服务以 `403` 拒绝, 不默许空角色或后者静默覆盖前者

### Requirement: 锁外异步任务生命周期与进程优雅停机

平台所有域内与域间编排 SHALL 禁止在 PostgreSQL 事务, 行锁或连接池会话锁内执行远程 HTTP, Fabric gRPC, bcrypt 哈希或长耗时 LLM 循环, 改以短事务状态租约保证并发互斥. 后台工作协程 SHALL 绑定可取消上下文并通过 `log/slog` 输出结构化错误与运维日志, 严禁静默丢弃运行错误. `ledgerctl` 与 `workbench` 进程 SHALL 响应 `SIGINT`/`SIGTERM` 完成优雅停机, 工作台 HTTP 服务端 SHALL 配置明确写超时.

#### Scenario: 慢速外部调用不占用数据库连接池锁且进程可优雅停机

- **WHEN** 管理受理, 账号登录, 采购运行或派单执行触发 Fabric gRPC, bcrypt 或 LLM 推理循环, 或向运行中的 `ledgerctl mcp` / `workbench` 发送 `SIGTERM`
- **THEN** 外部调用前释放 PostgreSQL 事务与会话咨询锁 (以持久化状态租约防止重复执行), 后台循环错误写入结构化日志而非静默丢弃
- **AND** 收到 `SIGTERM` 后进程取消上下文, 排空在途工作与连接池后干净退出
- **AND** `ledgerctl mcp` 限时排空受阻的 stdout. 工作台控制请求遇到已占用的运行租约时返回 `409 STATE_CHANGED`, 允许按相同键重试
