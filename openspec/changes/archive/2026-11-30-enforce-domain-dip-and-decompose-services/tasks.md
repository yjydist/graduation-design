# Tasks

## 1. 基础共享设施 (`internal/httpx`, `internal/mtls`, `internal/redact`)

- [x] 1.1 在 `platform/internal/redact` 建立唯一共享脱敏包并统一私钥 PEM, JWS 与 SD-JWT 脱敏规则与密钥最小长度保护, 替换 `wallet` 与 `agent/llm` 的两份复制正则, 并运行 `go test -race grad/platform/internal/redact/...` 验证所有边界用例通过
- [x] 1.2 在 `platform/internal/httpx` 建立唯一权威的全局错误映射器 (`MapError`/`WriteDomainError`), 统一严格有界 JSON 解码 (`DecodeStrictJSON`, 256 KiB + `Content-Type` + `415`/`413`/`400`), `RequireIdempotencyKey`, `RequestIDFromContext`, 安全响应头与 JSON 404/405 处理器, 删除 `httpx.InvokeHandler` 生产 `httptest` 克隆, 并运行 `go test -race grad/platform/internal/httpx/...` 验证全部规范错误码映射与未编码 5xx 映射一致
- [x] 1.3 加固 `platform/internal/mtls/identity.go` 使真实 X.509 证书对缺失 `Role`/`DID`/`MSPID` 或重复 `urn:grad:msp:` SAN 严格 fail-closed 拒绝, 合并冗余 TLS 客户端构造并在 `go test -race grad/platform/internal/mtls/...` 覆盖缺字段与重复 SAN 拒绝测试

## 2. 落实 L2 领域层 DIP 与消除锁内慢 I/O

- [x] 2.1 修复 `core/domain/policy/bundle.go` 对 `input.schema.json` 的死校验并移除硬编码 `context.Background()`, 让 `gateway` 直接采用已校验策略包中的角色配置替代硬编码白名单, 运行 `go test -race grad/platform/core/domain/policy/...` 验证非法 schema 拒绝与角色校验通过
- [x] 2.2 在 `core/domain/gateway` 定义纯领域仓储与 `UnitOfWork` 接口, 将 56 条原始 SQL 迁入 `core/dao/gateway.go` (保持 `challenges -> business_keys -> trusted_contexts -> state_checkpoint` 锁序), 拆解 `executeInTx` (621 行) 与 `AuditOrderOutcome`/`auditHistoricalCreation` (670 行) 为具名阶段函数与领域结构体 (消除 6 元组, `"incomplete:"` 字符串分发与 `DecisionRecord.MarshalJSON` 双次往返 hack), 合并并重构 `DeliverReceipt` 为短事务认领 + 锁外 HTTP + 短事务确认 (新迁移增加独立投递租约表, 验证并发认领, 过期接管和原序号重投), 删除测试钩子并暴露强类型只读观测接口 (`ListDecisions`/`ListChallenges`/`ListQuotes`/`ListOrders`/`ListBusinessKeys`/`GetTrustedContext`), 运行 `go test -tags=db -race grad/platform/core/domain/gateway/...` 验证全部执行, 核账与并发回归通过
- [x] 2.3 在 `core/domain/registry` 定义窄仓储与 `CertAuthorityReader` 接口, 将 30 条原始 SQL 迁入 `core/dao/registry.go`, 将 Fabric gRPC 与磁盘读移出数据库事务和咨询锁, 用带 `context.Context`/`sync.WaitGroup` 的受控 worker 替换孤儿 `go func()`, 移除无界 `deliveredOps`, 生产 `NewFabricService` 装配与 `suppressVisibilityIDs` 测试 map, 保留唯一的 `BuildChainGrant` 与委托交付校验实现, 运行 `go test -tags=db -race grad/platform/core/domain/registry/...` 验证通过
- [x] 2.4 在 `core/domain/wallet` 定义纯领域 `GatewayPort` 出站接口, 将 `wallet/client.go` 与出站 `SendHTTPReceipt` 迁至外围适配器包 `platform/adapter/gatewayclient`, 从 `wallet` 剥离 `net/http`, `pgx`, `http.Status*`, `httpx.ErrorEnvelope`, MCP `jsonschema` tag 以及 8 个 1 行透传方法/5 个 DAO 别名/内部 getter, 修复 `ReplaceGrant` 负金额校验与 `didWebHost` 大小写问题, 运行 `go test -tags=db -race grad/platform/core/domain/wallet/... grad/platform/adapter/gatewayclient/...` 验证通过
- [x] 2.5 按 CCP 拆解 `core/domain/procurement` (3677 行) 与 `core/domain/evidence`: 迁出浏览器认证至 `core/domain/auth` (将 bcrypt 与 Fabric 校验移出 `FOR SHARE` 事务), 拆分为 A 域 `core/domain/procurement` 与 B 域 `core/domain/dispatch` 并将 C 域远端处理/证据读取归位至 `gateway` 侧; 将 44 条 SQL 迁入 `core/dao/` 仓储并消除跨领域直查 `trusted_contexts`; 改用表级租约 (如需表列则新增 下一编号的 SQL 迁移) 替代持 `*pgxpool.Conn` 会话锁跑多分钟 LLM 循环; 用强类型执行结果取代 `dispatch` 解析无类型 `ToolTrace`/MCP 工具名; 删去重复交付校验与 `LedgerGrant` 及测试 overrides, 修复 `evidence` 吞错/错标 `ErrNotFound`, 运行 `go test -tags=db -race grad/platform/core/domain/...` 验证全部域测试通过

## 3. 净化 L3 服务层与 L4 Agent 层

- [x] 3.1 将 `service/api/{gateway,registry,workbench,interdomain}` 全部接入 `internal/httpx` 全局错误映射器与统一严格 JSON 解码 (消除 6 套错误映射与 5 套解码路径), 移除 `apigw.Server.Service()` 逃生舱与 `Deliver*` 透传方法, 解除 `interdomain` 对 `service/api/gateway` 的横向导入并将 B 域核账下沉至 L2 (消除 `reconcileFromB` JSON 重序列化与 `C_AUDITOR` 身份伪造, 统一 `DefaultAuditorDID`), 按域拆分 `interdomain` 服务消除 14 处 nil 检查与 `strings.Contains` 匹配, 修复 `registry.NewServer` 签名与死字段 `svc`, 同步更新 `service/api/workbench/openapi.json` 并运行 `go test -tags=db -race grad/platform/service/api/...` 验证所有 L3 端点回归通过
- [x] 3.2 重构 `platform/service/mcp`: 在 L3 定义 MCP 工具输入 Schema 结构体与统一错误映射 (未编码错误不误标 `INVALID_SCHEMA`, 未知 stage 严格 fail-closed, 构造补 nil 校验), 运行 `go test -race grad/platform/service/mcp/...` 验证全部 6 个工具与阶段受限 MCP 测试通过
- [x] 3.3 重构 `platform/agent/llm` 与 `platform/agent/orchestrator`: 抽出内部 `providerStep` 接口合并 OpenAI/Anthropic 双份工具循环并保留 `SanitizedError` 错误链 (`Unwrap`), 统一默认 provider 为 `openai` 并允许配置 `MaxTokens`; 从 `orchestrator/flows.go` 移除硬编码目录/价格与分叉草稿校验 (注入 `DraftPromptSpec`, 唯一调用 L2 `Draft.Validate`), 消除工具参数双次 JSON 解码, 支持 `*mcp.ClientSession` 注入并删除浅转发 `RunDraftDialogue`, 运行 `go test -race grad/platform/agent/...` 验证双协议与轨迹回归通过

## 4. 拆解 `bootstrap/` 上帝包, 加固 L5 入口与收紧架构守卫

- [x] 4.1 拆解 `platform/bootstrap/` (3629 行) 为纯组合根 (`bootstrap/`), 独立协议种子/夹具包 (`seed/`) 与工作台制备包 (`prepare/`, 移除负向测试角色 `"wrongB"` 与生产调用 `GenerateTestCA`), 将测试扫描辅助迁入 `internal/testutil`, 删除死代码与冗余透传封装 (`RunMCPStdio`, `stackOptions.skipWallet` 等), 在 `bootstrap/workbench.go` 引入 `log/slog` 并消除后台循环 `_ = run(ctx)` 静默吞错, 运行 `go test -tags=db -race grad/platform/bootstrap/...` 验证通过
- [x] 4.2 加固 L5 入口 `platform/cmd/ledgerctl` 与 `platform/cmd/workbench`: 为 `ledgerctl` 补齐 `SIGINT`/`SIGTERM` 信号取消并通过 `bootstrap` 门面移除 `cmd/` 对 `core/ledger` 的直接导入, 修复失败时 stdout/stderr 混写与 Cobra 必填参数校验; 为 `workbench` 补齐监听 `WriteTimeout`, 双监听错误聚合与 `log/slog` 启停日志, 运行 `mise run ledger:build`, `mise run workbench:build` 与 `go test -race grad/platform/cmd/...` 验证通过
- [x] 4.3 更新 `platform/arch_test.go` 强制 L2 `core/domain` 禁 `pgx`/`pgxpool`/`net/http`/`internal/httpx`/`os` 磁盘 IO, 禁 `service/api/*` 横向互导, 禁生产代码导入 `internal/testutil` 以及 `cmd/` 禁导入 `core/...`, 并同步更新 `platform/AGENTS.md` 与 `docs/IMPLEMENTATION.md`, 运行 `mise run test:arch` 验证新红线与反向用例全绿

## 5. 全平台回归与实机编译验证

- [x] 5.1 适配 `experiments/` 编译入口并运行 `mise run test:arch`, `mise run test:vet`, `mise run test:race`, `mise run test:db`, `mise run experiment:test` 与 `mise run test:fabric:compile` 确认全量测试与架构守卫零失败

## 6. 核验修复

- [x] 6.1 对注入策略包验证实际部署根, 补齐按部署读取已应用区块, 写集和历史版本的公开接口, 复用探针启动时读取的身份
- [x] 6.2 统一根材料发布失败的 HTTP 错误响应, 保留原操作标识和幂等续交付
- [x] 6.3 记录后台执行与 Fabric 故障, 限制浏览器控制请求的租约等待, 补充 `ledgerctl` 输出反压和工作台在途请求的停机验证
- [x] 6.4 修正 MCP 输入与仓储错误分类, 确保改派交付失败时返回可恢复错误且重试复用原交易和签名材料
- [x] 6.5 将领域对具体 Fabric 实现的依赖移至装配和适配器, 静态拒绝 L4 直接依赖 L3 和出站适配器
- [x] 6.6 重新运行架构守卫, 竞态, PostgreSQL, 实验和隔离 Fabric 全栈验收, 更新核验报告
