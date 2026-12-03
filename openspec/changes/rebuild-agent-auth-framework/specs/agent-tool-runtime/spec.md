# Spec Delta

## ADDED Requirements

### Requirement: 框架零 MCP 隔离钱包与业务自建 Scoped MCP 服务

框架 `framework/wallet` SHALL 作为纯 Go 隔离密钥钱包 SDK (`AgentWallet` + `ExecutionScope`), 零 MCP SDK 与零 LLM SDK 依赖且不提供 `mcpkit`, 负责隔离私钥与披露盐值, 通用委托签发/替换, 通用 `InvokeAction` (先写 `client_actions` 意图锁) 与 `ReconcileAction`. 业务应用 (`apps/procurement/mcp`) SHALL 自行使用官方 MCP SDK 暴露 Streamable HTTP `/mcp`, 以 `USER`/`ACTOR` Scoped Bearer Token 绑定身份并按 Scope 裁剪 `tools/list`, 自动脱敏落库 `ToolTrace`. `fwctl` 不再包含 `mcp` 子命令.

#### Scenario: 框架钱包零 MCP 耦合且业务自建 Scoped MCP 服务隔离私钥

- **WHEN** 外部 MCP 客户端携带 `ACTOR` 或 `USER` Scoped Bearer Token 连接 `apps/procurement` 的 `/mcp` 并调用业务工具或委托工具
- **THEN** 服务端仅凭 Token 确定身份与可见工具集 (拒绝参数伪造 `actor`), 工具调用经 `framework/wallet` 完成签名与发送前意图锁持久化
- **AND** 工具输出与报错不含私钥, 披露盐值或令牌明文, 每次调用自动记录脱敏 `ToolTrace`

#### Scenario: 任意外部标准 MCP 客户端平权接入

- **WHEN** 独立参考 Agent (`grad-agent`) 或第三方标准 MCP 客户端通过 Streamable HTTP URL 与 Bearer Token 连接同一 `/mcp` 端点
- **THEN** 两类客户端获得一致的 Schema, 鉴权判据, 执行结果与服务端轨迹审计, 不存在同进程特权通道

### Requirement: 独立零依赖参考 Agent 运行时与统一配置

独立智能体模块 `agent/` (`grad/agent`) SHALL 零依赖本仓其他 Go 模块, 集成官方 OpenAI/Anthropic SDK 与 MCP Client SDK, 提供独立二进制 `build/grad-agent` (`worker`, `serve`, `doctor`) 与统一配置模板 `agent.example.yaml` (本地 `.local/agent.yaml`, 支持 `llm.default` + 按角色覆盖及环境变量/密钥文件优先级), 完成 BaseURL `/v1` 规范化, 超时控制与输出脱敏.

#### Scenario: 独立 grad-agent 通过统一配置与标准 MCP 完成采购中间流程

- **WHEN** 操作者准备 `.local/agent.yaml`, 运行 `grad-agent doctor` 校验连通性与鉴权, 再启动 `grad-agent worker` 连接 A/B 域 `/mcp`
- **THEN** `doctor` 输出清晰诊断, `worker` 自主认领待办任务完成 `A1` 签发/改派 `G2` 与 `B1` 询价, 800 元成单, 1200 元拒单及响应丢失后核账恢复, 全程零私钥/数据库/Fabric 接触

#### Scenario: 更换模型配置无需触碰链或工作台后端

- **WHEN** 演示运行期间修改 `.local/agent.yaml` 切换模型或服务地址并仅重启 `grad-agent`
- **THEN** 新模型配置秒级生效, Fabric 账本, 三域数据库, 域挂载摘要与工作台后端进程均保持运行

### Requirement: 六模块单向依赖与零镜像 DTO 整洁边界

仓库 SHALL 采用六模块单向依赖架构: `framework/` 内部遵循外向内依赖反转 (DIP), 核心深模块 (`ledger`, `identity`, `delegation`, `policy`, `gateway`, `wallet`) 禁止导入 `pgx`, `fabric-gateway`, `net/http`, MCP SDK, LLM SDK 或采购业务类型, 彻底消除全部 `internal/*model` 镜像 DTO 包与单文件微适配器包; `apps/procurement/` 禁导 LLM SDK; `agent/` 零本仓模块依赖; 全部红线由 `arch_test.go` 与 `infra/check_go_dependencies.py` 静态阻断.

#### Scenario: 六模块与框架内部依赖红线静态校验全绿

- **WHEN** 运行 `mise run test:arch` 静态扫描全部 Go 模块与包导入图
- **THEN** `protocol/`, `chaincode/`, `framework/` 零采购硬编码, 零 MCP SDK 与零 LLM SDK 导入; `framework/` 领域包零驱动导入且无 `*model` 镜像包
- **AND** `apps/procurement` 零 LLM SDK 导入, `agent/` 零本仓其他模块导入, 任一越层导入即刻失败

## MODIFIED Requirements

### Requirement: Web 与 MCP 共用确定性业务操作

业务应用 (`apps/procurement`) SHALL 让工作台, 工作台助手 (`/api/assistant/chat`) 与外部 MCP 客户端通过同一套领域服务执行各入口共同开放的查询, 使用一致的身份, 授权和对象归属判据. 采购表单写入由已登录采购员在浏览器显式确认. 助手通过当前会话权限子集内的短命 `USER` Token 查询, 独立 worker 使用自己的 `ACTOR` Token 认领派单并经 `framework/wallet` 的 `ExecutionScope` 执行授权动作, 服从领域约束与幂等规则. 未挂载助手时返回未挂载状态并保持手动操作可用.

#### Scenario: 相同业务输入通过两个入口获得一致判据

- **WHEN** 同一主体经浏览器, 工作台助手及持有相应 `USER` Token 的外部 MCP 客户端读取共同开放的采购证据或决策, 包括查询不属于该主体的对象
- **THEN** 各入口通过同一领域服务核对同一主体及对象归属, 返回对应的业务证据或基于同一规则拒绝访问
- **AND** 助手与外部 `USER` Token 的工具清单仅包含获准查询, 采购表单确认由采购员经浏览器完成

#### Scenario: 首次下单前重启后继续使用原报价

- **WHEN** `B1` 已取得有效报价并在首次下单前重启业务后端或独立 Agent
- **THEN** 恢复后仍可用原报价与原运行固定业务键提交首次订单, 网关继续校验报价有效期与当前授权, 同键重试仅对应一笔订单

#### Scenario: 网关在最终决定前观察到暂停

- **WHEN** 钱包完成本地授权检查后, 网关因祖先暂停返回无决策 ID 的 `ANCESTOR_INACTIVE`
- **THEN** 钱包 SHALL 保留原动作意图及发送记录, 恢复授权后可用新挑战和原请求重试
- **AND** 先前发送结果不明的订单仍按原意图核账

### Requirement: 工作台派单绑定各域智能体身份与当前任务

业务应用发起的运行 SHALL 在服务端维护持久化任务/派单状态与租约, 并将本域 `ACTOR` Token 与任务认领绑定到部署, 域, 智能体 DID, 已确认任务与当前有效授权 (`ExecutionScope`). 每次 MCP 调用复核该绑定. `A1` 经 MCP 交付 `G2` 后, B 域核对并入队, 由持 B1 `ACTOR` Token 的独立 Agent 认领执行.

#### Scenario: 两域智能体按已交付的授权执行

- **WHEN** `A1` 独立 Agent 使用已交付的 `G1` 通过 A 域 `/mcp` 签发并交付 `G2`, B 域接收并生成待执行派单供 `B1` 独立 Agent 认领
- **THEN** A 域记录 `A1` 的签发交付结果, B 域验证来源, 任务与收件绑定后由 `B1` 经本域钱包向 C 询价下单, C 网关验证展示材料与持有者证明
- **AND** 任一域暂未挂载 Agent 时任务清晰停留在待接入态, 可随时挂载独立 Agent 或第三方 MCP 客户端接管

#### Scenario: 伪造工具参数不能选择其它签名主体或任务

- **WHEN** 外部 Agent 在 MCP `tools/call` 参数中试图改变签名主体, 跨任务引用不属于当前认领运行的委托或越出 Token Scope 调用未授权工具
- **THEN** MCP 服务与 `ExecutionScope` 拒绝调用并记录结构化审计轨迹, 不以其他身份查询钱包, 签名或发起跨域请求

#### Scenario: 旧租约失效且授权状态发生变化

- **WHEN** 同一主体重新认领了已过期租约, 或队列中先出现暂停, 到期或撤销的授权
- **THEN** 认领后的动作, 完成及释放调用 SHALL 与当前认领返回的 `leaseId` 精确匹配, 延迟提交的旧租约不能作用于当前派单. 独立 Agent 在模型之外为每次调用附加该租约
- **AND** 暂停工作延后检查, 到期或撤销工作停止新发动作, 已发出且结果不明的订单仍可按原意图核账, 后续派单可继续认领

#### Scenario: 原报价已提交且响应丢失

- **WHEN** 已认领的智能体未收到询价响应, 并在有效授权下再次调用 `request_quote`
- **THEN** 钱包 SHALL 保留原业务键, 请求摘要和报价参数, 使用新挑战请求原报价或完成尚未提交的原请求
- **AND** 订单意图的未知结果仍通过 `reconcile_order` 核账

### Requirement: 平台全局 HTTP 异常处理与严格 mTLS 鉴权

框架与业务应用的所有 HTTP 服务 (通用网关, 登记管理, 采购工作台与域间 mTLS) SHALL 共享 `framework/transport/httpx` 单一全局错误映射器与有界 JSON 解码管道, 去除全部自研路由的 `/v1` 前缀. 相同规范错误码跨服务映射一致状态码与 `ErrorEnvelope`, 未编码错误映射为 `5xx`, 真实 X.509 mTLS 证书解析严格 fail-closed.

#### Scenario: 全站 L3 服务对相同规范错误码与未编码错误返回一致状态码

- **WHEN** 网关 (`/auth/challenges`, `/access/execute`), 管理 (`/registry/management/{method}`), 工作台 (`/api/*`) 与域间 mTLS 接口分别遇到相同规范错误码, 非法 `Content-Type`, 超 256 KiB 载荷或未编码数据库故障
- **THEN** 全部服务经唯一全局映射器返回一致 HTTP 状态码与 `ErrorEnvelope`, 未编码故障返回 `500`/`503`, 未知路由与非法方法统一返回 JSON 错误信封

#### Scenario: 真实 mTLS 证书缺失身份字段或含重复 MSP SAN 时被拒绝

- **WHEN** 内部 mTLS 端点收到缺失 `OU` 角色, 缺失 `did:` SAN, 缺失 MSP SAN 或携带多个 MSP SAN 的真实客户端证书
- **THEN** mTLS 身份解析返回未认证并由服务以 `403` 拒绝

### Requirement: 锁外异步任务生命周期与进程优雅停机

框架与业务应用的所有域内与域间编排 SHALL 禁止在 PostgreSQL 事务, 行锁或会话锁内执行远程 HTTP, Fabric gRPC 或 bcrypt 哈希, 改以短事务状态租约保证互斥. 后台协程绑定可取消上下文并经 `log/slog` 输出结构化日志. `fwctl`, `procurement-node` 与 `grad-agent` SHALL 响应 `SIGINT`/`SIGTERM` 优雅停机.

#### Scenario: 慢速外部调用不占用数据库连接池锁且进程可优雅停机

- **WHEN** 管理受理, 账号登录, 任务推进或独立 Agent 调用触发 Fabric gRPC, bcrypt 或远程 LLM/MCP 调用, 或向运行中的 `fwctl` / `procurement-node` / `grad-agent` 发送 `SIGTERM`
- **THEN** 外部调用前释放 PostgreSQL 事务与会话咨询锁, 后台错误写入结构化日志
- **AND** 收到 `SIGTERM` 后各进程取消上下文, 排空在途请求与连接池后干净退出

## REMOVED Requirements

### Requirement: 基于官方 MCP SDK 的确定性钱包与协议工具服务

**Reason**: 原需求将六个采购专属 MCP 工具和 `ledgerctl mcp` 绑定在单体平台内部, 违背框架零业务零 MCP 耦合原则.
**Migration**: 迁移至新增的 `框架零 MCP 隔离钱包与业务自建 Scoped MCP 服务` 需求.

### Requirement: 双协议官方 LLM SDK 驱动的智能体推理与工具闭环

**Reason**: 原需求将 LLM 运行器耦合于单体平台 `platform/agent` 且仅支持分散的 `LLM_*` 环境变量.
**Migration**: 迁移至新增的 `独立零依赖参考 Agent 运行时与统一配置` 需求.

### Requirement: 五层单向依赖与智能体协议隔离边界

**Reason**: 原需求针对单体 `grad/platform` 五层结构定义, 已被更彻底的六模块整洁架构取代.
**Migration**: 迁移至新增的 `六模块单向依赖与零镜像 DTO 整洁边界` 需求.
