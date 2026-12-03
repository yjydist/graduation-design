# Design: 面向智能体的通用区块链跨域认证与委托授权框架重构

## Context

动机与问题背景见 [proposal.md](proposal.md). 当前仓库由 4 个 Go 模块 (`protocol`, `chaincode`, `platform`, `experiments`) 与 `web/`, `infra/` 组成, 已经完成 Fabric SmartBFT 通道, 固定高度 PostgreSQL 视图, 单调时钟探针, SD-JWT/KB-JWT 协议, OPA 锁后复核, 未知订单核账及三域 Web 工作台的实机验证, 但存在四类底层架构债:
1. 采购业务概念 (`procurement`, `ProductID`, `SupplierID`, `Quote`, `Order`, `MaxAmountMinor`, `PurchasingAuthority`, `RP`/`BM`, 硬编码 `"C"` 域) 渗透进 `protocol/`, `chaincode/`, `platform/core/domain/{gateway,wallet,policy}` 与 17 个增量 SQL 迁移文件.
2. `platform/agent/` 在运行期与工作台单体进程耦合, 通过同进程内存管道调用 MCP; 工作台后端强依赖 LLM 才能启动, 且 `infra/workbench/demo.py` 将 `llm.env` 与 `model-api-key` 计入 `material_digest`, 更换模型配置被迫清理重建整条链与三域数据库.
3. `platform/internal/{authmodel,gatewaymodel,registrymodel,walletmodel,workbenchmodel}` 等 5 个镜像 DTO 包与 4 个单文件 `adapter/` 微包违反深模块与依赖反转原则.
4. 协议, API 与实验分析器残留大量 `grad-auth-v1`, `schemaVersion`, `/v1/`, `e6-analyzer/v2` 等无意义版本冗余, 且 `E1-E8` 计划远超本科毕设合理体量.

项目尚未发布 `v1.0.0`, 按 `AGENTS.md` 允许破坏性重构, 一切以最优整洁架构与论文目标为准.

## Goals / Non-Goals

**Goals:**
- 将仓库重构为 6 个边界清晰的独立 Go 模块 (`protocol/`, `chaincode/`, `framework/`, `apps/procurement/`, `agent/`, `experiments/`), 通过 `arch_test.go` 与 `infra/check_go_dependencies.py` 在编译期与测试期强制校验单向无环依赖.
- 使核心框架 (`protocol/`, `chaincode/`, `framework/`) 达到 **零业务硬编码, 零 MCP 依赖, 零 LLM 依赖**, 同时在内核原生落实五大面向不可信多跳 AI 智能体的安全保证.
- 使授权模型与委托约束真正可扩展: 链上声明式 `AuthModeRule` + 链下 `AuthModeRegistry`, 以及内置 4 种单调收缩算子 (`max`/`min`/`in`/`eq`) + 可注册自定义算子的 `Constraints` 引擎.
- 在框架之上以极薄业务代码重建导师认可的三域协同采购示范应用 (`apps/procurement/`), 附带 1 个极简单元测试级第二业务 (`doc.read`) 硬证明框架通用性.
- 业务层按需自行包装 Streamable HTTP `/mcp` 与 `USER`/`ACTOR` Scoped Bearer Token 鉴权; 独立参考 Agent 模块 (`agent/`) 零依赖系统任何 Go 包, 统一极简配置并提供 `worker`/`serve`/`doctor`.
- 清除所有自研 `v1`/`v2`/`schemaVersion` 版本兼容字段, 折叠 17 个增量 SQL 为干净初始 `schema.sql`, 将正式实验精简为 4 组本科毕设核心实验 (`Exp-1` ~ `Exp-4`).

**Non-Goals:**
- 框架核心 **不提供 `mcpkit`**, 不导入 `modelcontextprotocol/go-sdk`, 不绑定任何特定 Agent 传输协议.
- 不构建多个带 UI 的业务系统 (示范 UI 仅保留极简三域采购工作台; 通用性由第二业务单元测试验证).
- 不引入匿名性, 零知识证明 (ZKP), 真实资金支付核验或累计预算 (沿用 `毕设要求.md` 边界).
- 不向旧 `grad-auth-v1`, `/v1/` 路由, `ledgerctl mcp`, `experiments/llm.env` 或历史运行目录格式提供任何兼容层.

## Decisions

### 1. 六模块单向依赖架构与目标目录树

```mermaid
flowchart TB
    P["protocol (grad/protocol)<br/>纯协议与密码学核: 零网络/零业务/零MCP/零LLM"]
    CC["chaincode (grad/chaincode)<br/>Fabric 通用登记链码 authregistry"]
    FW["framework (grad/framework)<br/>通用跨域认证与智能体安全委托框架<br/>(零业务/零MCP/零LLM)"]
    APP["apps/procurement (grad/procurement)<br/>极简三域采购示范应用<br/>(含业务自建 /mcp 与 Scoped Token)"]
    AG["agent (grad/agent)<br/>独立参考 AI Agent 模块<br/>(零系统 Go 包依赖, 纯 MCP Client + LLM SDK)"]
    EXP["experiments (grad/experiments)<br/>本科毕设 4 组精简实验 Exp-1 ~ Exp-4"]
    WEB["web (React 19 + TS)<br/>手动优先工作台 + 全角色助手与 MCP 中心"]

    CC --> P
    FW --> P
    APP --> FW
    APP --> P
    EXP --> P
    EXP --> FW
    EXP --> APP
    EXP --> AG
    AG -. "标准 MCP Streamable HTTP + Scoped Token" .-> APP
    WEB -. "同源 /api/* (无 v1)" .-> APP
```

**选型理由**:
- 将 `apps/procurement/` 与 `framework/` 物理拆分为两个独立 Go 模块, 可以从 `go.mod` 与 `go list` 层面彻底防止任何采购类型回流进框架核心.
- 将 `agent/` 拆分为零依赖 `protocol/`/`framework/`/`apps/procurement/` 的独立 Go 模块, 从编译期即证明系统是真正的 **Agent-Agnostic (智能体无关)**: 任何外部 Agent (Claude Code, Cursor, LangGraph 或独立 Python/Go 进程) 均可与 `grad-agent` 平权接入同一 `/mcp` 端点.
- 备选方案考虑过保留 `platform/` 单模块内部分目录隔离, 但单模块仍共用一份 `go.mod` (导致核心后端依然携带 OpenAI/Anthropic/MCP 依赖且容易通过 `internal/` 发生概念泄漏), 故采用 6 模块彻底隔离.

**目标目录细化**:
- `protocol/`:
  - `registry/{types.go, validate.go, errors.go}`: 零第三方依赖的通用链上登记模型 (`Root`, `Domain` 含 `Authorities map[string]string`, `AuthModeRule`, `Identity`, `Credential`, `Task` 仅存 `specDigest`, `Grant`, `Link`, `Probe`), 去除 `schemaVersion` 与采购常量.
  - `{codec.go, crypto.go, credential.go, constraints.go, grant.go, request.go, evidence.go, wire.go}` + `contexts/vc-v2.json`.
- `chaincode/registry/{main.go, domain.go, identity.go, grant.go}`: 通用 Fabric 合约, 按已注册 `AuthModeRule` 校验根授权, 不再硬编码 `"procurement"`, `"C"` 或 `if RP else BM`.
- `framework/`:
  - `arch_test.go`: 静态校验零采购词, 零 MCP SDK, 零 LLM SDK, 零领域层驱动污染.
  - `ledger/{port.go, closure.go}`: 状态源与账本纯抽象端口 (`StateSource`, `HistoricalStateSource`, `RegistryWriter`) 及共享依赖闭包装配器.
  - `identity/{service.go, didweb.go}`: 跨域身份生命周期, 双证明注册/恢复, 域认证同步, 受控 CA 与 `did:web` 解析.
  - `delegation/{mode.go, service.go, grants.go}`: 可扩展 `AuthModeRegistry` (内置 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY`), 委托签发/替换/逐跳交付.
  - `policy/{engine.go, base.rego}`: 确定性 OPA 引擎 (框架基线策略 + 可挂载业务 Rego 插件槽).
  - `gateway/{gateway.go, handler.go, reconcile.go, http.go}`: 通用 `AuthGateway` 中间件, `ActionHandler` 业务注册接口, 通用未知动作核账, 可选标准 HTTP 挂载器 (无 `/v1`).
  - `wallet/{wallet.go, invoke.go, scope.go}`: 隔离私钥钱包 `AgentWallet`, 通用 `InvokeAction`/`ReconcileAction` 与发送前意图锁, `ExecutionScope` 沙箱.
  - `storage/{postgres/schema.sql, fabric/, central/}`: 外围持久化与账本适配器 (直接实现领域层定义的端口, 消灭 5 个 `*model` 镜像包).
  - `transport/{mtls/, httpx/, redact/}`: 域间 mTLS, 统一错误信封与脱敏.
  - `testkit/`: 通用测试夹具及 20 行极简第二业务 (`doc.read`) 通用性回归套件.
  - `cmd/fwctl/`: 框架运维 CLI (`deploy`, `check`, `inspect`, `invoke`, `operation`; 不含 `mcp`).
- `apps/procurement/`:
  - `domain/{catalog.go, handlers.go, policy.rego, workflow.go, evidence.go}`: 极薄采购目录 (P1/P2), 报价/订单 `ActionHandler`, 采购扩展 Rego, 表单确认/派单工作流与五类证据投影.
  - `auth/`: 工作台会话与业务侧 Scoped MCP Token (`USER`/`ACTOR`) 签发, 吊销与校验.
  - `storage/postgres/schema.sql`: 采购专属单文件 Schema (`quotes`, `orders`, `drafts`, `runs`, `dispatches`, `sessions`, `mcp_tokens`).
  - `mcp/{server.go, tools.go}`: 业务层自行包装的 Streamable HTTP `/mcp` 服务, 按 Token 身份与 Scope 动态暴露工具并自动落库脱敏 `ToolTrace`.
  - `api/`: 浏览器 REST API (`/api/*`, 无 `v1`), 域间 mTLS API, OpenAPI 契约与助手薄代理.
  - `seed/`: A/B/C 三域采购拓扑与夹具制备.
  - `cmd/procurement-node/`: 单域后端入口 (`prepare`, `serve`, 零 LLM 依赖).
- `agent/`:
  - `config/` + `agent.example.yaml`: 统一 YAML + 环境变量 + 密钥文件配置.
  - `llm/`: OpenAI/Anthropic 双 SDK 工具循环, BaseURL 规范化, 超时控制与脱敏.
  - `mcpclient/`: 标准 MCP Streamable HTTP / Stdio 客户端与 SSE 通知订阅.
  - `runtime/{worker.go, assistant.go}`: 无人值守中间流程 Worker 与工作台助手 HTTP 服务.
  - `doctor/`: 一键检测 LLM 连通性/Tool Calling 与 MCP Token 鉴权.
  - `cmd/grad-agent/`: 独立二进制 (`worker`, `serve`, `doctor`).
- `experiments/`:
  - `baseline/` (C0/B0/B1), `exp1_functional/`, `exp2_security/`, `exp3_dynamic/`, `exp4_performance/`, `cmd/exp/`.

### 2. 框架核心原生落实五大"智能体安全机制" (零 MCP 耦合但高度面向智能体)

尽管框架核心不依赖 MCP 也不硬编码采购, 它并非"普通人类认证系统的副产品", 而是直接针对 **自主多跳, 概率推理, 易受提示词注入与失控重试影响的 AI 智能体** 威胁模型设计, 并在安全强度上向下兼容人类手动业务:
1. **一等公民主体模型 (`USER` / `AGENT` / `SERVICE`)**: 链上与凭证显式区分人类责任主体 (`Principal` / 任务创建者) 与实际执行智能体 (`Actor`), 智能体不得自签根授权或冒充人类责任人.
2. **决策-执行硬隔离 (`AgentWallet` + `ExecutionScope`)**: 将 LLM 推理核明确划入不可信区, 钱包在内核封闭私钥, SD-JWT 披露盐值与 JWS 签名细节, 所有返回值与错误天然脱敏, 并以 `ExecutionScope` 将单次执行锁死在特定任务与委托边界内.
3. **任务绑定与多跳单调收缩委托 + 原子改派**: 权限绑定具体 `taskSpecDigest` 防止目标漂移, 多跳转委托强制单调收缩, 发现智能体失常可一跳撤销整枝或原子改派 (`ReplaceGrant`).
4. **防失控重试的发送前意图锁与确定性核账**: 写操作发往资源方前先持久化意图锁 (`client_actions` + `sendRevision`), 响应截断或超时后递增 `sendRevision` 强行停发并执行确定性 `ReconcileAction`, 阻断 LLM 幻觉重试或改参重放.
5. **不信任推理核的确定性网关兜底**: 资源方 `AuthGateway` 基于固定区块高度一致视图, 单调探针新鲜度与锁后 OPA 重检做出最终准入裁决, 即使智能体大脑完全被注入攻破仍满足 `SG1-SG6`.

### 3. 可扩展授权模型与通用单调收缩约束

- **链上可扩展根授权规则 (`AuthModeRule`)**:
  - 链码在部署初始化或后续受控治理中维护模式规则表 `mode/{modeId}`, 每条规则声明: `modeId`, `issuerRule` (`RESOURCE_OWNER` | `DOMAIN_AUTHORITY` | `TASK_CREATOR` | `REGISTERED_ISSUER`), `requiredAuthorityScope` (当为域权威时匹配 `Domain.Authorities[scope]`), `allowedIssuerKinds` (`USER`/`SERVICE` 等) 及 `requireSameDomain`.
  - 内置注册两种标准模式: `RESOURCE_PREAUTH` (`issuerRule=RESOURCE_OWNER`, 对应采购 RP) 与 `DOMAIN_AUTHORITY` (`issuerRule=DOMAIN_AUTHORITY`, 对应采购 BM), 扩展新模式 (如 `SELF_DELEGATION` 主体自主委托) 只需注册对应规则并在链下 `AuthModeRegistry` 挂载校验器与 Rego 模块, 零修改链码与协议主干.
- **通用单调收缩约束 (`protocol/constraints.go`)**:
  - `GrantClaims` 移除 `Suppliers`, `Currency`, `MaxAmountMinor`, 改为通用控制面 (`resources`, `actions`, `audiences`, `nbf`, `exp`, `remainingDepth`) + `constraints: map[string]Constraint`.
  - 每个 `Constraint` 携带 `{op, value}`, 框架内置 4 种确定性单调收缩算子并开放 `OperatorRegistry` 注册自定义算子:
    - `max`: 整数上界 (`child <= parent`)
    - `min`: 整数下界 (`child >= parent`)
    - `in`: 有限字符串集合 (`child` 为 `parent` 非空子集)
    - `eq`: 精确等值 (`child == parent`)
  - 采购业务的 `amountMinor <= 100000`, `currency == "CNY"`, `productId in ["P1"]` 直接用通用 `Constraints` 表达, 链下 `VerifyAttenuation` 统一以确定性算法校验任意深度收缩.

### 4. 深模块与零镜像 DTO (消除 `internal/*model`)

- **决策**: 领域包 (`framework/identity`, `framework/delegation`, `framework/gateway`, `framework/wallet`) 直接定义自身领域结构体与仓储接口 (Ports); `framework/storage/postgres` 位于外圈导入领域包并实现这些接口; `framework/storage/postgres/schema.sql` 合并原 `001`~`017` 为单一干净初始建表脚本, 采购业务表独立放在 `apps/procurement/storage/postgres/schema.sql`.
- **理由**: 严格遵循 `AGENTS.md` 单向内向依赖 (DIP) 与深模块原则, 彻底消灭 `internal/{authmodel,gatewaymodel,registrymodel,walletmodel,workbenchmodel}` 与字段拷贝 boilerplate.

### 5. 业务自建 MCP 与双平面认证边界

- **框架零 MCP**: `framework/` 不包含 `mcpkit`, 不依赖 `modelcontextprotocol/go-sdk`.
- **业务自建 MCP (`apps/procurement/mcp/`)**: 采购应用按自身接口包装 Streamable HTTP `/mcp` 端点, 与 `apps/procurement/auth` 提供的 **Scoped Bearer Token** 集成:
  - **域内接入认证**: 外部 Agent 携带 `Authorization: Bearer <token>` 连接 `/mcp`, 服务端校验哈希后解析 `(domainId, principalKind: USER|ACTOR, subjectDid, scopes, expiresAt)`, 动态裁剪 `tools/list`, 身份由 Token 唯一决定 (禁止工具参数自报 `actor`), 并在 MCP 中间件层自动脱敏落库 `ToolTrace`.
  - **跨域认证与授权**: 当 MCP 工具内部调用 `framework/wallet` 向他域发起请求时, 仍完全走 Fabric 信任锚 + DID/VC/SD-JWT + 委托链 + 挑战/KB-JWT + 资源方 `AuthGateway` 验权, 私钥与披露盐值永不出钱包边界.
  - **工作台便捷助手零特权**: 工作台浏览器向 `/api/assistant/chat` 发消息时, 后端仅验证当前登录会话, 签发一个极短命 (如 120s) 的 `USER` Scoped MCP Token 并薄代理转发给配置的外部助手服务 (`AGENT_ASSISTANT_URL`), 助手再拿着该临时 Token 回调本域 `/mcp` 执行操作. 未配置助手时接口返回明确未挂载状态, 工作台所有手动操作与 MCP 令牌管理 100% 可用.

- 工作台助手在当前页面内保留对话, 每次追问经浏览器 REST 与助手回调转发最近四轮, 每条历史消息最多 4000 字符. 当前会话仍提供唯一工具权限.

### 6. 独立 Agent 配置与演示解耦

- 统一配置格式 (`agent.example.yaml` -> 本地 `.local/agent.yaml`), 支持 `llm.default` 默认模型 + `llm.profiles.{a1,b1,b2,assistant}` 按需覆盖, 支持 `api_key_env` (自动回退 `LLM_API_KEY`, `OPENAI_API_KEY`, `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`) 与 `api_key_file`, 内置 OpenAI BaseURL `/v1` 归一化, `max_tokens` 兼容开关与每步 HTTP 超时控制.
- `infra/demo/` 编排彻底将 LLM 配置移出 `material_digest`:
  - 无 `.local/agent.yaml` 时 `mise run demo:up` 正常启动 Fabric 与三域工作台, 支持全量手动管理, 表单发起采购, 审计与签发外部 MCP Token;
  - 检测到 `.local/agent.yaml` 时自动挂载独立 `grad-agent` sidecar, 向 `A1`, `B1`, `B2` 注入各自的 Actor Token. 编排等待 worker 通过 MCP 鉴权并发现 `claim_task`. 就绪探针只读工具清单, 不认领任务或调用模型. 更换模型或密钥仅需重启受影响的 Agent 容器.

### 7. 全仓去版本号与零兼容清理规则

- **明确删除**: `grad-auth-v1`, `SchemaVersion` 字段, `grad-fabric-deployment-v1`, `grad-identity-registration-v1`, `grad-identity-recovery-v1`, 所有自研 HTTP 路径的 `/v1` 前缀 (`/api/v1` -> `/api`, `/v1/auth/...` -> `/auth/...`), `e1-analyzer/v2` 与 `e6-analyzer/v2` 版本标识, `experiments/llm.env` 硬编码本地地址, 17 个增量 SQL 文件, 旧 `D0`/`M1`-`M4` 与 `E1`-`E8` 历史命名残余.
- **明确保留**: 外部国际标准 URI (`https://www.w3.org/ns/credentials/v2`) 及第三方 Go 模块语法要求的大版本导入路径 (`fabric-chaincode-go/v2`, `pgx/v5`, `goose/v3`, `opa/v1`, `go-jose/v4`).

### 8. 本科毕设精简 4 组实验 (`Exp-1` ~ `Exp-4`)

- **Exp-1 (功能闭环与框架通用性)**: 采购应用在 `RESOURCE_PREAUTH` / `DOMAIN_AUTHORITY` 双模式下经独立 `grad-agent` + Streamable HTTP `/mcp` 完成 800 元唯一成单与 1200 元超额拒单; 同一框架零修改运行第二业务 (`doc.read`) 验证通用性.
- **Exp-2 (安全性对抗回归)**: ~20 条代表性攻防用例完整覆盖 `SG1-SG6` (伪造身份/无资格域机构, 越界声明披露, 挑战重放/请求篡改, 约束扩张/深跳违规/路径拼接, 祖先撤销/域停用, 锁后风险升级, 并发重放与未知核账), 输出零副作用拦截总表.
- **Exp-3 (动态调整与撤销窗口)**: 暂停/恢复, 祖先撤销, 原子改派 (`B1->B2` 且旧报价失效), 风险升级轨迹; 扫描 3 档 `deltaState` (`1s`/`5s`/`15s`, 每档 5-10 轮采样) 实测撤销后旧视图窗口与 `0` 违规放行.
- **Exp-4 (轻量化性能与开销对比)**: 基于 C0 / B0 / B1 三组对照, 测单次请求分阶段延迟拆解, 委托深度 (`1/2/4/8` 跳) 扩展曲线, 以及低频链上登记与高频链下认证耗时/负载对比.

- F07 的超额提交指令通过实验进程绑定至指定运行 ID.
- 复算读取原始运行终态以涵盖驱动级失败. S91 保留固定编号, 按采购订单而非文档读取断言确认观测资格.

### 9. 采购恢复与实验构建核验

- 派单使用独立租约 ID 做完成比较, 以最近认领时间轮转. 暂停时延后执行, 到期或撤销后只保留已发出订单的核账. 协调器在截止期限后先核对发送侧意图, 再读取资源侧定案.
- 报价恢复复用原不可变请求和业务键, 仅更新挑战. 网关确认该报价过期后, 后续询价使用下一尝试键. 采购响应通过原请求绑定校验后才完成钱包意图. 授权控制以原输入和 Fabric 交易为依据, 在同一采购库事务中保存授权投影和重试响应.
- Exp-1 通过工作台和域间 mTLS 采集三域的运行中后端摘要, 同私有配置固定值核对. 失败汇总留存安全的阶段和原因字段.

## Risks / Trade-offs

- **[大规模重构周期风险] 一次性推翻现有 `platform/` 易导致长时间无法编译或丢失已验证的细节 (如 Deliver 块流连续校验, 单调探针租约, 双证明恢复, 锁后重验)** -> **Mitigation**: 按 M0-M6 渐进迁移; M1-M2 期间保留 `platform/` 作为只读参照源逐模块提纯并同步跑通单测/DB测试/Fabric实机验收, 直到 M3 `apps/procurement/` 全线验收通过后再整目录删除 `platform/`.
- **[链码可扩展性与确定性风险] 链上引入声明式 `AuthModeRule` 若设计过于自由, 可能削弱链码背书确定性或引入权限绕过** -> **Mitigation**: 链上 `AuthModeRule` 仅采用有限, 强类型的声明式规则枚举 (`RESOURCE_OWNER` / `DOMAIN_AUTHORITY` / `TASK_CREATOR` / `REGISTERED_ISSUER`), 禁止任意脚本执行, 规则变更严格受通道初始化与多组织背书约束, 并配专项越权回归测试.
- **[外部 MCP 客户端接入的本地 HTTPS 证书摩擦] 本地演示使用自签名 CA, 部分外部 MCP 客户端默认拒绝自签名 TLS 证书** -> **Mitigation**: 工作台"MCP 接入中心"明确提供本域 CA 证书导出路径与 `NODE_EXTRA_CA_CERTS` / `SSL_CERT_FILE` 配置提示, `grad-agent` 支持在 `agent.yaml` 中直接配置 `ca_cert_file`.
- **[前端契约大改导致回归工作量] 去掉 `/api/v1` 并改造采购起点为表单直达 + 新增 MCP 令牌管理页** -> **Mitigation**: 继续保持 `openapi.json` 为单一契约事实源, 通过 `generate-workbench-contract.mjs` 自动同步前端类型与路径, 并保留 `web:check` 与 headless 浏览器回归验收.

## Migration Plan

按 6 个自底向上, 每阶段具备独立退出条件的里程碑推进 (详细任务见 [tasks.md](tasks.md)):
1. **M0 架构基线与守卫定型**: 确立 6 模块 `go.work` 布局与 `infra/check_go_dependencies.py` 依赖守卫规则, 清理过时活动变更与文档入口.
2. **M1 协议核与通用链码纯化 (`protocol/` + `chaincode/`)**: 去采购化, 去 `schemaVersion`/`-v1`, 落地通用 `Constraints` 与链上 `AuthModeRule`, 离线单测与链码编译全绿.
3. **M2 通用框架抽取与通用性验证 (`framework/`)**: 从 `platform/` 提纯 6 大深模块 + `storage/{postgres,fabric,central}` + `transport/` + `fwctl`, 合并单一 `schema.sql`, 用 20 行第二业务 (`doc.read`) 跑通单测, DB 集成与 Fabric 实机验收.
4. **M3 极简采购应用落地与旧 `platform/` 退场 (`apps/procurement/`)**: 重建薄业务 Handler/Rego/工作流, 业务自建 Streamable HTTP `/mcp` + Scoped Token, 去 `/v1` 路由, 全通过后删除 `platform/`.
5. **M4 独立 Agent 与零 LLM 演示编排 (`agent/` + `infra/demo/`)**: 交付零系统依赖 `grad-agent` (`worker`/`serve`/`doctor`) 与 `agent.example.yaml`, 解绑 `demo:up` 对 LLM 与 `material_digest` 的依赖.
6. **M5 前端工作台升级 (`web/`)**: 切换 `/api/*`, 采购起点表单直达, B 域派单视图, 全角色统一助手入口与 MCP 令牌中心, 通过 `web:check` 与浏览器回归.
7. **M6 精简实验与文档封板 (`experiments/` + `docs/`)**: 落地 `Exp-1` ~ `Exp-4`, 同步刷新 `AGENTS.md`, `docs/{DESIGN,IMPLEMENTATION,AGENT}.md`, `README.md`, `TODO.md`, 原型正式封板转入论文写作.

## Open Questions

- 第二业务验证 (`doc.read`) 是否需要在 `Exp-1` 报告中附带独立的一张对比小表展示代码行数与零框架修改证明 (建议附带, 在论文第 5 章极具说服力).
