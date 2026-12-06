# Design

## Context

详见 [proposal.md](proposal.md). 当前单模块原型代码量已收敛至约 7.6k 行生产 Go 代码, 核心协议, 链码与实验数据流运行稳定. 本次变更聚焦高收益的仓库卫生清理与局部架构边界硬化, 不改动协议字节格式, 链码合约逻辑, CLI 主命令契约以及 `--openai-endpoint` / `--model` 真实 LLM 实验入口.

## Goals / Non-Goals

**Goals:**
- 将 `infra/` 彻底收敛为纯环境引导 (boot) 目录, 从 Git 移除 127 MB 历史证据与已废弃的 `infra/workbench/`.
- 按职责边界拆分 `service.Store` 为 `WalletStore` 与 `GatewayStore`, 按域创建 SQLite 表, 并将 `Exp-4` 的 `C0` 对照表从 `internal/store` 迁回 `internal/exp`.
- 消除三处 C 网关隐式耦合: `VerificationState.Verify` 隐藏类型断言, `Gateway.Clock` 与 `store.DB.now` 时钟分裂, `Gateway.authorize()` 金额约束双重反转.
- 以 C 网关管理只读端点 `GET /events` 取代 `Exp-3` 对 `serve.log` 文本日志的轮询解析.
- 补齐 `internal/fabric` 架构依赖守卫, 修复 `Destroy` 遗留实例锁文件问题, 并同步修正 `openspec/specs/` 中过时的 `Purpose` 文案.

**Non-Goals:**
- 不拆分 `service.Cluster` 为多进程或四套独立域服务对象 (单进程多域装配门面当前已满足毕设原型清晰度与隔离性).
- 不重写 Git 历史对象 (`.git/` 保持线性可追溯提交, 不执行 `git filter-repo`).
- 不修改 `internal/exp/model.go` 的 OpenAI 兼容协议与真实 LLM 采样逻辑, 不向 `grad scenario` 扩展新的 LLM 参数.

## Decisions

### 1. `infra/` 清理与规则对齐
- **决策**: 使用 `git rm -r` 移除 `infra/fabric/evidence/` 与 `infra/workbench/`, 删除冗余的 `infra/AGENTS.md`, 在 `.gitignore` 增加 `/infra/*/evidence/`, 并更新根 `AGENTS.md` 移除 "运行时证据目录保留历史原始材料" 的旧条文.
- **理由**: `infra/fabric/` 的实际引导脚本仅 28 KB (5 个文件), 历史证据没有任何代码, 文档或论文引用; 保留线性 Git 历史即可追溯旧记录, 无需风险较高的历史重写.
- **备选**: 保留少量代表性证据文件. 放弃原因: 这些文件均来自旧多模块架构, 与当前单模块实现和最新实验结果不一致, 保留反而制造混淆.

### 2. 存储接口拆分与按域建表 (`WalletStore` / `GatewayStore`)
- **决策**:
  - 在 `internal/service/commerce.go` 将 `Store` 拆分为 `WalletStore` (`PutMaterial`, `Material`, `MaterialKeys`, `PutTask`, `Tasks`, `PutToken`, `Token`) 与 `GatewayStore` (`PutChallenge`, `Challenge`, `Finalize`, `RecordDecision`, `SetRisk`, `Risk`, `Decisions`, `Orders`).
  - `Cluster` 持有 `Stores map[string]WalletStore` 与 `GatewayStore GatewayStore` (供 `Decisions` 及 CLI 检视/风控读取 C 库); `Gateway` 仅依赖 `GatewayStore`.
  - `internal/store` 将 DDL 拆为 `walletSchema` (3 张表) 与 `gatewaySchema` (5 张表), 提供 `OpenWallet(path)` 与 `Open(path)` (含钱包与网关表, 供 C 域与离线测试使用).
  - 从 `internal/store` 移除 `baseline_registry`, `SeedBaseline` 与 `BaselineSnapshot`; 在 `internal/exp/performance.go` 中以局部 `:memory:` SQLite 连接创建并查询 `baseline_registry`.
- **理由**: 严格遵循接口隔离与 CCP 原则, 生产 T/A/B 库不再创建冗余网关表, 生产存储包不再感知实验对照配置.

### 3. `VerificationResult` 与统一时钟注入
- **决策**:
  - 在 `internal/service/gateway.go` 定义 `VerificationResult{Snapshot protocol.VerifiedChainSnapshot, CacheHit bool, ObservedBlock uint64}`, 将 `VerificationState.Verify` 签名改为 `(VerificationResult, error)`.
  - `internal/fabric/cache.go` 保留 `CachedRegistry.Verify` 返回 `(protocol.VerifiedChainSnapshot, bool, uint64, error)` 或由 `internal/lifecycle/app.go` 适配器封装为 `service.VerificationResult` (注意 `internal/fabric` 不导入 `internal/service`, 保持单向依赖!).
  - `GatewayStore.Finalize` 在 `Finalization` 中接收 `Clock func() time.Time` (缺省回退 `time.Now`), 在 `BEGIN IMMEDIATE` 事务锁内调用该时钟计算 `now`, 确保锁内时间语义与 `Gateway.Clock` 严格一致.
  - `Gateway.authorize()` 对 `amount` 约束仅在 `action != protocol.QuoteRead` 时显式校验 `Min` 与 `Eq` (跳过 `Max`), 将 `Maximum` 直接传入 OPA Rego 统一区分 `AMOUNT_LIMIT_EXCEEDED` 与更高优先级的风控/角色拒绝.
- **理由**: 消除隐藏类型断言和两套时钟源, 同时不破坏 `internal/fabric` 不依赖 `internal/service` 的单向架构边界.

### 4. 结构化 `GET /events` 替代 `Exp-3` 日志抓取
- **决策**:
  - 在 `internal/fabric/cache.go` 的 `CachedRegistry` 中维护受互斥锁保护的容量有界 (例如 256 条) 近期 `ChangeNotice` 切片, 在 `resetLocked` 清除缓存后同步记录每条已解码变更 (含精确 `Received` 时间戳与 `Block`), 并提供 `Events() []ChangeNotice` 只读快照方法.
  - 在 `internal/service` 定义窄接口 `EventLog` (`Events(context.Context) []EventNotice`) 与具名 JSON 结构 `EventNotice` (`txId`, `block`, `kind`, `id`, `status`, `observedUnixNs`), 由 `HTTPDomain` 在 C 域暴露受 `ADMIN` Bearer 令牌保护的 `GET /events`, 并记入 `docs/IMPLEMENTATION.md`.
  - `internal/exp/dynamic.go` 的 `waitEvent()` 改为轮询 C 域 `GET /events` (携带实例 `ADMIN` 令牌) 匹配 `id`, `status` 与 `observedUnixNs > since.UnixNano()`.
- **理由**: 彻底解除 `internal/exp` 对 `serve.log` slog 文本格式的隐式依赖, 事件观测时间戳仍直接来自 C 进程内 `CachedRegistry` 失效缓存的真实时刻, 实验口径不变且更可靠.
- **备选**: 写独立 `events.jsonl` 文件. 放弃原因: 仍需跨进程轮询读文件且引入额外落盘状态, 而 C 网关已有管理 HTTP 通道与令牌机制.

### 5. `internal/fabric` 依赖守卫与 inode 安全文件锁清理
- **决策**:
  - 在 `internal/protocol/architecture_test.go` 新增 `fabric` 边界项, 允许 `grad/internal/protocol`, `github.com/hyperledger/fabric-gateway`, `github.com/hyperledger/fabric-protos-go-apiv2`, `google.golang.org/grpc`.
  - 在 `internal/lifecycle/manager.go` 的 `lock()` 中采用标准 POSIX `open -> flock -> fstat/stat(os.SameFile)` 重试循环; `Destroy()` 在持有 `instance-<name>` 锁期间移除实例目录后, 顺带删除 `.local/locks/instance-<name>` 再释放锁.
- **理由**: 单独 `os.Remove` 在 POSIX `flock` 下存在竞争打开新 inode 的隐患; 加上 `os.SameFile` 验证后, 既不会残留锁文件又保证并发 `Up`/`Destroy` 严格互斥.

### 6. 主规范 `Purpose` 文案对齐
- **决策**: 在实施与归档同步阶段, 同步更新 `openspec/specs/agent-tool-runtime/spec.md`, `openspec/specs/direct-access-gateway/spec.md` 与 `openspec/specs/verifiable-protocol/spec.md` 的 `## Purpose` 段落, 删除过时的 Anthropic 双 SDK, 意图防重放锁, OPA 策略包, 固定高度与受信 CA 表述, 准确反映当前标准 MCP + 可选 OpenAI 兼容 LLM 接入, 原生事件缓存与 `did:web` 摘要锚定实现.

## Risks / Trade-offs

- **[Risk] `internal/fabric` 若直接引用 `service.VerificationResult` 或 `service.EventNotice` 会破坏单向依赖** -> Mitigation: `internal/fabric` 保持只依赖 `internal/protocol`, 由装配层 `internal/lifecycle/app.go` 做极薄类型适配, 并通过 `architecture_test.go` 新增的 `fabric` 边界守卫强制校验.
- **[Risk] `GET /events` 环形缓冲容量过小导致多轮实验旧事件被覆盖** -> Mitigation: 容量设为 256 条 (远大于单次 `Exp-3` 几十条变更), 且每轮撤销只等待当轮新产生的事件.
- **[Risk] 删除 `infra/fabric/evidence/` 后若后续误把临时实验跑进 `infra/` 会再次污染 Git** -> Mitigation: 在 `.gitignore` 增加 `/infra/*/evidence/` 规则, 并在文档明确实验产物默认输出到 `.local/`.
