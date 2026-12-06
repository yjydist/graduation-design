# Proposal

## Why

仓库在完成单 Go 模块简化与移除 Web Workbench 后, `infra/` 目录仍保留着 127 MB (7,071 个文件) 来自旧架构与已删除工作台的 Git 追踪运行证据, 偏离了 `infra/` 作为纯环境引导 (boot) 目录的定位. 同时, 代码与主规范中仍残留若干边界耦合与工程细节问题: `service.Store` 胖接口混合钱包与网关存储且将 `Exp-4` 对照表 `baseline_registry` 混入生产库, `Exp-3` 通过解析文本日志 `serve.log` 观测链码事件, 网关时钟与状态返回接口存在隐式耦合, 销毁实例遗留锁文件, 以及部分 OpenSpec 主规范的 `Purpose` 仍停留在重构前的旧描述. 趁系统实现与论文实验已稳定, 一次性完成目录清理与边界硬化, 可降低仓库体积与维护噪音并提升代码可读性.

## What Changes

- **清理 `infra/` 历史证据并明确 boot 定位**: 从 Git 移除 `infra/fabric/evidence/` (118 MB, 7,008 文件) 与已废弃的 `infra/workbench/` (9.1 MB, 63 文件), 删除与根规范重复的 `infra/AGENTS.md`, 更新根 `AGENTS.md` 与 `.gitignore`, 使 `infra/fabric/` 仅保留固定版本的 Fabric 拓扑, 通道配置, 工具脚本与运行说明.
- **拆分生产存储接口并剥离实验对照表**: **BREAKING** (仅限内部包接口) 将 `internal/service` 的 `Store` 拆分为 `WalletStore` 与 `GatewayStore`, 按域初始化 SQLite 表结构 (T/A/B 仅建钱包表, C 建钱包与网关表), 并将 `Exp-4` 的 `C0` 中心化对照表 `baseline_registry` 及访问逻辑从 `internal/store` 迁回 `internal/exp`.
- **硬化 C 网关接口与事件观测机制**:
  - 将 `VerificationState.Verify` 返回值收口为具名结构 `VerificationResult`, 消除 `Gateway.Execute` 对 `ObservedBlock()` 的隐藏类型断言.
  - 统一 `Gateway.Clock` 到 `GatewayStore.Finalize`, 确保事务锁内使用同一可注入时钟源; 理顺 `Gateway.authorize()` 的金额上限约束分支.
  - 在 `CachedRegistry` 中维护容量有界的近期 `RegistryChanged` 事件环形缓冲, 并由 C 网关暴露受实例 `ADMIN` 令牌保护的只读 `GET /events` 接口; `Exp-3` 改为轮询 `GET /events` 替代解析 `serve.log` 文本日志.
- **补齐工程守卫与实例锁清理**:
  - 在 `internal/protocol/architecture_test.go` 中补充 `internal/fabric` 的单向依赖边界守卫.
  - 为 `internal/lifecycle` 的文件锁补充 inode 一致性校验, 并在 `Destroy` 销毁实例时安全清理 `.local/locks/instance-<name>`.
- **对齐 OpenSpec 主规范文案与真实 LLM 入口说明**: 保持 `internal/exp/model.go` 的 `--openai-endpoint` / `--model` 真实 LLM 接入接口和标准 MCP 入口不变, 仅同步修正 `openspec/specs/` 中残留的旧描述 (Anthropic 双 SDK, 意图防重放锁, OPA 策略包, 固定高度与受信 CA HTTPS).

## Capabilities

### New Capabilities
- (无新增独立能力)

### Modified Capabilities
- `agent-tool-runtime`: 扩展单向依赖边界守卫覆盖 `internal/fabric` 与窄存储端口, 并修正主规范 `Purpose` 以准确反映标准 MCP 与 OpenAI 兼容真实 LLM 接入现状.
- `direct-access-gateway`: 扩展原生事件缓存能力以暴露受管理令牌保护的只读 `GET /events` 结构化观测端点, 统一最终事务锁内时钟注入, 并修正主规范 `Purpose`.
- `multi-instance-demo-cli`: 扩展托管实例销毁与清理要求, 确保销毁实例时并发安全清理本地锁文件, 且保持 `infra/` 仅承载环境引导脚本而不提交运行时证据.
- `reproducible-procurement-experiments`: 更新 `Exp-3` 撤销延迟实测改用 C 网关结构化 `GET /events` 观测事件到达 (替代抓取 `serve.log`), 并将 `Exp-4` 的 `C0` 中心化 SQLite 对照实现隔离在 `internal/exp/` 内.

## Impact

- **仓库资产与文档**: 删除 `infra/fabric/evidence/`, `infra/workbench/`, `infra/AGENTS.md`; 更新根 `AGENTS.md`, `.gitignore`, `docs/IMPLEMENTATION.md`, `openspec/specs/verifiable-protocol/spec.md` (`Purpose` 对齐) 及 4 份增量规范对应主规范.
- **内部 Go 包**: 影响 `internal/service`, `internal/store`, `internal/fabric`, `internal/lifecycle`, `internal/exp`, `internal/protocol/architecture_test.go` 与 `cmd/grad`, 全部为仓内内部包调整; 对外 CLI 子命令, 协议线格式, 链码合约与 `--openai-endpoint` 真实 LLM 参数均保持兼容.
- **验证要求**: 需通过 `mise run build`, `mise run test`, 以及隔离临时实例下的真链端到端演练与 `Exp-3` / `Exp-4` 复测.
