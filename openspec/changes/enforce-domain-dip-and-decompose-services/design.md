# Design

## Context

详见 `proposal.md`. 本变更在第 1 阶段 (`harden-protocol-chaincode-ledger-core`) 净化底层协议核, 链码, 账本状态源与基础 DAO 后, 彻底改造 `platform/` 的 L2 领域层, L3 服务层, L4 智能体层, `bootstrap/` 与 L5 `cmd/`, 消除全部核心污染, 上帝包, 锁内慢 I/O 与多套分裂错误处理.

## Goals / Non-Goals

**Goals:**

- 让 `platform/core/domain/...` 成为零 `pgx`, 零 `net/http`, 零 `internal/httpx`, 零磁盘 `os` 读取的纯领域层, 由 `arch_test.go` 在测试期静态焊死.
- 让 `platform/core/dao/` 真正承担全部 PostgreSQL 持久化仓储实现, 保留现有严格的行锁顺序 (`challenges -> business_keys -> trusted_contexts -> state_checkpoint`).
- 在 `platform/internal/httpx` 建立唯一 L3 全局错误映射与严格解码管道, 加固 `internal/mtls`, 彻底解除 `interdomain` -> `gateway` 横向耦合.
- 消除全部在 PostgreSQL 事务/行锁/连接池会话锁内执行远程 HTTP, Fabric gRPC, bcrypt 与 LLM 循环的并发隐患.
- 按 CCP 拆解 `core/domain/procurement`, `core/domain/gateway`, `service/api/interdomain` 与 `bootstrap/` 上帝包, 删除全部浅层透传与生产测试钩子.
- 暴露干净的平台只读观测与上下文控制公开 API, 让第 3 阶段实验模块完全脱离 `pgx` 与 Protobuf 手解.

**Non-Goals:**

- 不改动 `experiments/` 内部重构 (仅在必要时适配编译, 完整实验重构归属第 3 阶段 `refactor-experiments-clean-architecture`).
- 不改造 `web/` 前端代码 (归属第 4 阶段 `refactor-workbench-web-clean-layers`), 仅同步更新 `service/api/workbench/openapi.json` 以反映统一错误码与契约.

## Decisions

### 决策 1: L2 仓储接口与显式 `UnitOfWork` 事务边界 (DIP)

- **选择**:
  - 在 `core/domain/{gateway,registry,procurement,evidence}` 各自定义只包含本域所需操作的窄仓储接口 (如 `GatewayStore`, `RegistryStore`, `ProcurementStore`, `DispatchStore`, `SessionStore`) 与面向领域的 `UnitOfWork` 事务回调接口 (将事务上下文透传给仓储方法而非暴露 `pgx.Tx`).
  - 所有 ~130 条 PostgreSQL SQL 迁入 `platform/core/dao/` 对应子实现 (`dao/gateway.go`, `dao/registry.go`, `dao/procurement.go`, `dao/session.go` 等), 严格保持现有 `001`–`012` 表结构与行锁顺序不变; 消除 `procurement` 直查 `trusted_contexts` 表与 `registry/identity.go` 直插 `operations` 表, 改为经所属领域接口协作.
  - `arch_test.go` 扩展 `layerCoreDomain` 检查: 生产代码禁止导入 `pgx`, `pgxpool`, `net/http`, `internal/httpx`, `os` (文件系统).
- **备选方案**: 保留 `pgx` 在 `core/domain` 中仅抽出少量查询函数. 放弃原因: 无法阻断核心污染, 领域逻辑无法脱离 PostgreSQL 单测, 且违背 `AGENTS.md` 清洁架构红线.

### 决策 2: 将 `wallet` 出站 HTTP 客户端移出 L2 并归位 MCP Schema 到 L3

- **选择**:
  - 在 `core/domain/wallet` 定义纯领域出站接口 `GatewayPort` (方法返回强类型领域结构体与规范 `*protocol.Error`, 零 `http.Status*` 与 4 元组返回), 彻底清除 `RequestQuoteOutput`/`CreateOrderOutput` 的 `StatusCode` 与 `WalletContext` 上 8 个 1 行透传方法及 5 个 DAO 别名.
  - 将原 `wallet/client.go` 的 HTTP 传输实现迁入外围出站适配器包 `platform/adapter/gatewayclient/` (或 `platform/service/client/gateway/`), 同处收容原 `service/api/gateway/server.go` 中的出站 `SendHTTPReceipt`, 使入站 HTTP `Server` 与出站 HTTP `Client` 彻底解耦.
  - 从 `core/domain/wallet` 输入结构体剥离 `jsonschema` 标签, 在 L3 `service/mcp` 定义面向 MCP 的输入 DTO 与 JSON Schema, 并在 L3 统一拦截映射错误 (未编码错误统一返回 `STATE_UNAVAILABLE`, 未知 stage 直接返回构造错误/fail-closed).
  - 移除 `wallet` 的 `rePrivateKeyPEM`/`reSDJWTSegment`/`reJWSCompact`, 与 L4 `agent/llm` 共享新建的 `platform/internal/redact`.

### 决策 3: 消除全部锁内外部慢 I/O 与生产测试钩子

- **选择**:
  - **回执投递 (`gateway.DeliverReceipt`)**: 删除重复的 `DeliverReceiptWithDB`, 通过新迁移增加独立的 `order_outcome_delivery_leases` 表, 以回执原复合键关联 outbox, 保存认领令牌和以数据库时间计算的过期时间. 短事务锁定 outbox 行, 确认待发并认领可用租约, 记录尝试次数后释放连接. 调用 `ReceiptSender` 时设置短于租期的超时. 确认事务以相同锁序核对令牌和租期, 成功则记录送达, 失败则保留错误与原序号, 两者均释放租约. 并发投递跳过仍有效的认领, 进程中断后由下一次投递在租约到期时接管, 过期令牌不能提交. 收件方按原回执键幂等接收, 覆盖已接收但发送方确认丢失的情况.
  - **管理受理与登录 (`registry.Accept`, `AcceptRegistrationBundle`, `session.Login`)**: 将 Fabric gRPC 预检, 磁盘 MSP CA 加载 (改为注入 `CertAuthorityReader` 接口) 与 bcrypt 计算移至 DB 事务之外; 在写事务中仅校验乐观锁/挑战状态并提交写集.
  - **长耗时 LLM 运行 (`procurement.advanceRun`, `dispatch.executeDispatch`)**: 废弃持有 `*pgxpool.Conn` + 会话咨询锁运行 3-4 分钟 LLM 循环的做法, 改为表级租约字段 (`lease_owner`, `lease_until` + 乐观 `version` CAS): 短事务抢占租约 -> 释放连接执行 LLM/MCP -> 短事务凭租约令牌提交结果.
  - **生命周期与测试钩子**: 用带 `context.Context` 和 `sync.WaitGroup` 的受控异步派发器替代 `registry/operations.go` 的孤儿 `go func()`; 删光所有生产结构体上的测试钩子 (`gateway.Config` 回调, `suppressVisibilityIDs`, `procurement` overrides, `interdomain` hooks, `httpx.InvokeHandler`), 并发竞争/故障注入测试改由测试包装饰仓储/状态源接口实现.

### 决策 4: 按 CCP 拆解 L2 上帝包与巨型函数

```text
core/domain/
  policy/       (激活 InputSchema 实质校验)
  auth/         (原 procurement/session.go 迁出: 浏览器登录, 会话与 CSRF 凭证验证)
  registry/     (管理操作状态机, 注册/恢复双证明, 唯一委托交付校验与 BuildChainGrant)
  gateway/      (拆分为 execute 阶段流水线 + audit 历史核账 + read/observability 观测视图 + C 域远端协调)
  wallet/       (纯领域密钥钱包, 委托签发, 绑定任务操作, GatewayPort)
  procurement/  (Domain A 草稿与采购运行编排 + 强类型执行结果接口, 不再解析无类型 ToolTrace)
  dispatch/     (Domain B 派单接收与执行, 独立于 Domain A)
  evidence/     (Domain A 面向买家的五类证据投影; C 域查询归属 gateway 观测服务)
```

- 将 `gateway.executeInTx` (621 行) 拆为独立的锁/校验/求值/落库辅助函数与具名结构体; 将 `AuditOrderOutcome`/`auditHistoricalCreation` (670 行) 拆分为显式 `HistoricalAuditResult` 结构体 (消灭 6 元组与 `"incomplete:"` 字符串错误分支); 用 `*FabricCheckpoint`/`*CentralCheckpoint` 子结构取代 `DecisionRecord.MarshalJSON` 双次 JSON 序列化 hack.
- 删除 `procurement/delivery.go` 中与 `registry/delivery.go` 重复的交付验证和 `LedgerGrant`, 统一由 `registry` 提供单一权威实现, 避免每次交付双重验签.

### 决策 5: L3 全局异常聚合, 统一严格解码与 `interdomain` 解耦

- **选择**:
  - 在 `platform/internal/httpx` 建立唯一权威的 `MapError(err error) (status int, code string, decisionID *string, message string)` 与 `WriteDomainError(w, r, err)`, 彻底替换 6 处分散且矛盾的映射表; 规范所有 `protocol.Error` 映射表 (如 `SIGNATURE_INVALID`/`CHALLENGE_UNKNOWN`/`CHALLENGE_EXPIRED`/`CHALLENGE_MISMATCH`/`DID_DOCUMENT_MISMATCH` 统一 `401`, `CHALLENGE_REPLAY` 统一 `409`, `BINDING_MISMATCH` 统一 `403`, 未编码错误统一 `500`/`503`); 统一提供 `DecodeStrictJSON(r, dst)` (强制 `Content-Type: application/json`, 256 KiB 上限, 复用 `protocol.DecodeStrictJSON` 统一错误映射 `415`/`413`/`400`), `RequireIdempotencyKey`, `RequestIDFromContext`, 与带 JSON 404/405 及安全头的路由包装器.
  - 修复 `internal/mtls/identity.go`: 真实 X.509 客户端证书必须同时具备唯一 `OU` (`Role`), 唯一 `did:` SAN (`DID`) 与唯一 `urn:grad:msp:` SAN (`MSPID`), 任一缺失或重复一律返回 `(_, false)`.
  - 彻底打破 `service/api/interdomain` -> `service/api/gateway` 横向依赖 (并在 `arch_test.go` 禁止 `service/api/*` 互导):
    - 将 B 域触发的核账协调逻辑提升为 L2 `gateway` 用例 (`AuditOrderOutcomeForPeer`), 彻底删除 `apigw.Server.Service()` getter 与 `interdomain` 中重序列化 JSON + `mtls.WithIdentity` 伪造 `C_AUDITOR` 的回环代码; 统一 `DefaultAuditorDID = "did:web:c.local:auditors:c1"`.
    - 将 `interdomain.Server` 按域拆分为专注的 `DomainBServer`, `DomainCServer` 与 `DIDDocHandler`, 消除 14 处可空依赖检查与 `strings.Contains` 报错文本耦合.
    - `registry.NewServer` 统一返回 `(*Server, error)` 并删掉未使用的 `svc` 字段; 各 L3 `Server.Handler()` 改为构造期一次性初始化 `http.ServeMux`.

### 决策 6: L4 Agent 纯化与 `bootstrap/` / `cmd/` 瘦身 + 观测接口

- **选择**:
  - `agent/llm`: 抽出内部 `providerStep` 接口合并 `runOpenAILoop` 与 `runAnthropicLoop`, 允许配置 `MaxTokens`, 复用 SDK 客户端, 用实现 `Unwrap() error` 的 `SanitizedError` 保持 `%w` 错误链, 统一空 `LLM_PROVIDER` 默认语义为 `ProviderOpenAI`.
  - `agent/orchestrator`: 删除硬编码目录/定价与分叉校验 (`flows.go`), 改为接收 L2 注入的 `DraftPromptSpec`, 草稿校验唯一调用 `procurement.Draft.Validate`; 工具执行器直接接收已解码的 `map[string]any` (消灭双次 JSON 解码); `RunDelegateTask`/`RunExecuteTask` 支持注入 `*mcp.ClientSession`; 删除浅转发 `RunDraftDialogue`.
  - `bootstrap/` 拆分:
    - `platform/bootstrap/`: 保留纯组合根 (`StartWorkbench`, `StartGatewayStack`, `RunMCP` 等) 与 `cmd/ledgerctl` 统一门面 (使 `cmd/` 零直接导入 `core/ledger`);
    - `platform/seed/` (或 `platform/bootstrap/seed/`): 独立承载协议夹具生成与 Fabric seeding 编排;
    - `platform/bootstrap/prepare/` (或 `platform/tooling/prepare/`): 独立承载三域工作台配置与证书制备 (去掉生产调用 `"wrongB"` 与 `GenerateTestCA`, 改用正式受控 CA 生成器与明确角色配置);
    - `ScanDirForPrivateKeys`/`CollectRegistryPublicFiles` 移入 `internal/testutil`; 删除全部死代码与无调用透传壳.
  - 全栈接入 `log/slog`: `bootstrap/workbench.go` 的后台循环记录错误与指数退避而非 `_ = run(ctx)`; `cmd/ledgerctl` 接入 `signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)`; `cmd/workbench` 为浏览器与内部监听分别配置合理 `WriteTimeout` 并聚合双服务器退出错误.
  - **公开实验观测 API**: 在 `core/domain/gateway` 暴露只读 `Observer` 接口/方法 (`ListDecisions`, `ListChallenges`, `ListQuotes`, `ListOrders`, `ListBusinessKeys`, `ListCatalogPrices`, `GetTrustedContext`), 在 `core/ledger` 保留公开 `DecodeBlock`/`ParseWrites`/`ReadAppliedSnapshot`/`ListAppliedBlocks`, 供第 3 阶段实验模块零 SQL, 零 Protobuf 直连使用.

## Risks / Trade-offs

- [130 条 SQL 迁入 `core/dao` 可能意外破坏并发锁顺序或事务隔离级别] -> 迁移期间逐条对照 `001`–`012` 锁序 (`challenges -> business_keys -> trusted_contexts -> state_checkpoint`), 全部既有的 `gateway_db_test.go`, `procurement_db_test.go`, `registry/*_db_test.go` 并发竞态测试在 `-tags=db -race` 下全绿方可通过.
- [统一 L3 全局 HTTP 错误映射可能改变少量旧测试对特定状态码的断言] -> 对照 `docs/IMPLEMENTATION.md` 与 `openspec/specs/` 核对每项规范错误码的目标 HTTP 状态码, 同步更新 `service/api/workbench/openapi.json` 及单测断言, 消除现有文档与代码矛盾.
- [将长耗时 LLM 循环从 PG 会话咨询锁改为表级租约需增加租约字段或状态约定] -> 如需新增 `lease_owner`/`lease_until` 字段, 通过新增 下一编号的 SQL 迁移统一纳入 `dao.Up`, 保持单点迁移管理且无内联 DDL.
