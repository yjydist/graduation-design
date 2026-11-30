# Proposal

## Why

在第 1 阶段夯实底座后, `platform/` 中上层 (`core/domain/`, `internal/`, `service/`, `agent/`, `bootstrap/`, `cmd/`) 仍存在最核心的架构技术债: `core/domain` 内联约 130 条 PostgreSQL SQL 且 `wallet` 直接耦合 `net/http` 与 MCP `jsonschema`; L3 服务层缺失全局错误处理导致 6 套相互矛盾的错误映射表和 5 套分叉解码路径, `service/api/interdomain` 横向耦合 `service/api/gateway` 并在 HTTP handler 内伪造 `C_AUDITOR` 身份回环调用; 多个领域与数据层在 PostgreSQL 事务/`FOR UPDATE`/连接池会话锁内执行远程 HTTP, Fabric gRPC, bcrypt 或长达数分钟的 LLM 循环; `bootstrap/` (3629 行) 与 `procurement/` (3677 行) 膨胀为违背 CCP 的上帝包且后台循环静默吞错, 全栈零结构化日志; 同时缺少供实验复用的只读观测与上下文控制公开接口. 需按 `AGENTS.md` 工程准则彻底落实依赖反转 (DIP), 深模块拆分, 全局异常聚合与生命周期治理.

## What Changes

- **BREAKING**: 收紧 `platform/arch_test.go` 静态红线: 禁止 `core/domain/...` 导入 `pgx`, `pgxpool`, `net/http`, `internal/httpx` 或磁盘 `os` 读取; 禁止 `service/api/*` 同层横向互导; 禁止生产代码导入 `internal/testutil`; 禁止 `cmd/` 绕过 `bootstrap/` 直连 `core/ledger`.
- **BREAKING**: 真正落实 L2 依赖反转 (DIP): 将 `core/domain/{gateway,procurement,registry,evidence}` 中约 130 条原始 SQL 全部沉入 `core/dao/` 仓储实现 (由各领域包定义窄仓储接口与显式 `UnitOfWork` 事务边界, 严守既有行锁顺序); 将 `wallet/client.go` 移出 L2 成为外围出站适配器, 在 `core/domain/wallet` 定义纯领域 `GatewayPort` 接口; 剥离 `wallet` 领域模型中的 `http.Status*`, `httpx.ErrorEnvelope` 与 MCP `jsonschema` 标签; 删除 `wallet.WalletContext` 上 8 个 1 行透传方法, 5 个 DAO 类型别名与内部 getter; 修复 `policy/bundle.go` `InputSchema` 死校验, `wallet` `ReplaceGrant` 负金额放行与 `didWebHost` 大小写漏洞.
- **BREAKING**: 彻底消除事务/行锁/连接池会话锁内的外部慢 I/O 与泄漏隐患: 合并 `gateway.DeliverReceipt` 与 `DeliverReceiptWithDB` 为短事务认领 + 事务外发 HTTP + 短事务确认, 通过新增独立 PostgreSQL 租约表支持并发互斥和崩溃后按原序号重投; 将 `registry.Accept`/`AcceptRegistrationBundle`, `procurement.Login`, `procurement.advanceRun` 与 `DispatchService.executeDispatch` 中的 Fabric gRPC, 磁盘读取, bcrypt 与多分钟 LLM 循环全部移出 DB 事务和连接池会话锁 (改为显式状态租约); 替换 `registry/operations.go` 脱离上下文的 `go func()` 为受控生命周期 worker, 消除无界 `deliveredOps` map 与全部生产结构体上的测试钩子/测试 map (`gateway.Config` 回调, `suppressVisibilityIDs`, `procurement` overrides, `interdomain` hooks, `httpx.InvokeHandler`).
- **BREAKING**: 按 CCP 拆解 L2 上帝包与巨型函数: 将 `core/domain/procurement` 拆分为独立的浏览器会话认证, A 域采购编排与 B 域派单执行, 将 C 域远端处理与 `evidence` 中 C 域职责归位至供应商侧; 用强类型执行结果取代 `dispatch.go` 解析无类型 `ToolTrace` / 硬编码 MCP 工具名的暗耦; 拆解 `gateway.executeInTx` (621 行) 与 `AuditOrderOutcome`/`auditHistoricalCreation` (670 行) 为清晰阶段函数与领域结构体, 消除 `DecisionRecord.MarshalJSON` 双次 JSON 往返 hack 与 `"incomplete:"` 字符串错误分发; 消除 `registry` 与 `procurement` 重复的 `BuildChainGrant`/`LedgerGrant` 及双重执行的委托交付校验.
- **BREAKING**: 建立 L3 全局异常映射器与统一请求管道: 在 `internal/httpx` 集中维护唯一权威的规范错误码 -> HTTP 状态码与 `ErrorEnvelope` 映射 (消灭 6 套矛盾映射表, 修复 `gateway` 未编码错误错返 `400 INVALID_SCHEMA` 和 `interdomain` 意外错误错返 `409 Conflict` 缺陷), 统一严格有界 JSON 解码 (256 KiB + `Content-Type`), JSON 404/405, 安全响应头, `Idempotency-Key` 校验与 `RequestIDFromContext`; 加固 `internal/mtls/identity.go` 使真实 X.509 证书对缺失 `Role`/`DID`/`MSPID` 或重复 MSP SAN 严格 fail-closed; 解除 `interdomain` -> `gateway` 横向耦合, 将 B 域触发核账与上下文更新编排下沉至 L2, 删除 `apigw.Server.Service()` 逃生舱与 `reconcileFromB` 身份伪造回环, 统一 `DefaultAuditorDID`, 按域拆分 `interdomain.Server` 并消除 `strings.Contains` 错误文本匹配; 将出站 `SendHTTPReceipt` 移出入站 `gateway.Server`; 加固 `service/mcp` 错误分类与未知 stage fail-closed, 将 MCP `jsonschema` 定义归属 L3 `service/mcp`.
- **BREAKING**: 纯化 L4 Agent 层: 抽出共享 `internal/redact` 统一 L2 `wallet` 与 L4 `agent/llm` 脱敏规则; 在 `agent/llm` 引入内部 provider step 接口合并 OpenAI/Anthropic 双份工具循环, 保留 `%w` 包装错误链 (`SanitizedError`), 修复环境变量与 `normalized()` 默认 provider 矛盾; 移除 `agent/orchestrator/flows.go` 中硬编码目录/价格与分叉的草稿校验 (注入 `DraftPromptSpec`, 以 L2 `Draft.Validate` 为唯一事实源), 消除工具参数双次 JSON 解码, 支持 `*mcp.ClientSession` 注入, 删除浅封装 `RunDraftDialogue`.
- **BREAKING**: 将 `platform/bootstrap/` (3629 行) 瘦身为纯粹组合根, 拆分出独立的协议种子/夹具准备包与工作台制备包 (淘汰负向测试角色 `"wrongB"` 与生产调用 `GenerateTestCA`), 测试辅助移入 `internal/testutil`, 删除死代码与冗余透传封装 (`RunMCPStdio`, `stackOptions.skipWallet`, `registry.Server.svc` 等); 全栈引入 `log/slog` 结构化日志并消除 `bootstrap/workbench.go` 后台循环静默吞错; 为 `cmd/ledgerctl` 增加 `SIGINT`/`SIGTERM` 优雅停机并通过 `bootstrap` 门面消除 `cmd/` 直连 `core/ledger`; 为 `cmd/workbench` 补齐 `WriteTimeout` 与双监听错误聚合.
- **新增平台只读观测与实验控制公开 API**: 在 `core/domain/gateway`, `core/ledger` 与 `bootstrap` 暴露强类型只读查询/导出接口 (决策, 挑战, 报价, 订单, 业务键, 块与版本视图, 风险上下文更新), 供运维检查与第 3 阶段实验模块零 SQL, 零 Protobuf 手解直接调用.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `direct-access-gateway`: 激活策略包 `input.schema.json` 实际校验与配置角色驱动, 强制核账回执投递不跨数据库行锁执行网络 I/O, 暴露强类型只读观测与可信上下文公开接口供运维与实验复用.
- `agent-tool-runtime`: 强化五层与 L2 DIP 静态架构红线 (L2 禁 `pgx`/`net/http`/磁盘 IO, L3 禁同层互导, `cmd` 禁绕过 `bootstrap`), 建立 L3 全局统一 HTTP 异常映射与 fail-closed mTLS 身份校验, 统一 L4 单工具循环/错误链/共享脱敏与唯一草稿校验源, 补齐结构化日志, 锁外异步任务生命周期与进程优雅停机.

## Impact

- 依赖前序变更: 必须在 `harden-protocol-chaincode-ledger-core` 完成后实施.
- 后续解锁: 本变更完成后解锁 `refactor-experiments-clean-architecture` (第 3 阶段) 并提供稳定 OpenAPI 与错误码契约给 `refactor-workbench-web-clean-layers` (第 4 阶段).
- 受影响路径: `platform/arch_test.go`, `platform/internal/`, `platform/core/dao/`, `platform/core/domain/`, `platform/adapter/` (或出站客户端包), `platform/service/`, `platform/agent/`, `platform/bootstrap/`, `platform/cmd/`, 以及 `platform/AGENTS.md` 与 `docs/IMPLEMENTATION.md`.
