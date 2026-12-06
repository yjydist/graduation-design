# Tasks

## 1. 清理 `infra/` 历史证据与对齐规则文档

- [x] 1.1 使用 `git rm -r` 移除 `infra/fabric/evidence/` 与 `infra/workbench/`, 删除冗余的 `infra/AGENTS.md`, 并确认 `infra/` 下仅保留 `infra/fabric/{compose.yaml,network.sh,channel.sh,tools.sh,README.md}` 五个引导文件 (`find infra -type f | sort`).
- [x] 1.2 更新根 `AGENTS.md` 移除关于 "运行时证据目录保留历史原始材料" 的旧条文, 在 `.gitignore` 增加 `/infra/*/evidence/`, 并通过 `git status` 与关键词检索确认仓库内不再引用已删除的证据路径.
- [x] 1.3 对齐 `openspec/specs/agent-tool-runtime/spec.md`, `openspec/specs/direct-access-gateway/spec.md` 与 `openspec/specs/verifiable-protocol/spec.md` 中过时的 `Purpose` 段落, 删除 Anthropic 双 SDK, 意图防重放锁, OPA 策略包, 固定高度与受信 CA 旧表述, 并通过全文检索确认无残留旧词.

## 2. 拆分存储接口与剥离实验对照表

- [x] 2.1 在 `internal/service/commerce.go` 将 `Store` 拆分为 `WalletStore` 与 `GatewayStore`, 同步更新 `Cluster`, `Gateway`, `HTTPDomain` 与 `cmd/grad` 的字段引用, 并通过 `go test ./internal/service/... ./cmd/grad/...` 验证离线集成与 CLI 测试通过.
- [x] 2.2 在 `internal/store/store.go` 拆分钱包表 (`walletSchema`) 与网关表 (`gatewaySchema`), 提供 `OpenWallet` 供 T/A/B 域使用, 移除 `baseline_registry`, `SeedBaseline` 与 `BaselineSnapshot`, 并补充单测验证 `OpenWallet` 不创建网关表及 `go test ./internal/store/...` 通过.
- [x] 2.3 在 `internal/exp/performance.go` 中以实验包局部 `:memory:` SQLite 实现 `C0` 集中式对照快照读写, 确保 `internal/exp/model.go` 的真实 LLM (`--openai-endpoint` / `--model`) 接口不受影响, 并通过 `go test ./internal/exp/...` 验证通过.

## 3. 硬化网关核验接口, 统一时钟与结构化事件观测

- [x] 3.1 在 `internal/service/gateway.go` 引入具名结构 `VerificationResult` (`Snapshot`, `CacheHit`, `ObservedBlock`) 作为 `VerificationState.Verify` 返回值, 消除对 `ObservedBlock()` 的隐藏类型断言, 理顺 `Gateway.authorize()` 金额约束分支, 并将 `Gateway.Clock` 统一传入 `GatewayStore.Finalize` 在 `BEGIN IMMEDIATE` 锁内求值; 补充或更新单测并验证 `go test ./internal/service/... ./internal/store/...` 通过.
- [x] 3.2 在 `internal/fabric/cache.go` 为 `CachedRegistry` 增加容量有界 (256 条) 的近期 `ChangeNotice` 缓冲与 `Events()` 只读快照方法; 在 `internal/service` 定义 `EventLog` 接口与 `EventNotice` 结构并在 C 域暴露受 `ADMIN` 令牌保护的 `GET /events` 接口; 在 `internal/lifecycle/app.go` 完成类型适配, 并补充 `internal/fabric/cache_test.go` 与 HTTP 鉴权单测验证通过.
- [x] 3.3 更新 `internal/exp/dynamic.go` 的 `waitEvent()` 改为轮询 C 域 `GET /events` 获取结构化事件到达时间与区块号 (移除对 `serve.log` 文本解析的依赖), 并同步在 `docs/IMPLEMENTATION.md` 记录 `GET /events` 接口契约; 验证 `go test ./internal/exp/...` 通过.

## 4. 补齐架构守卫与实例锁清理

- [x] 4.1 在 `internal/protocol/architecture_test.go` 中新增 `internal/fabric` 的单向依赖边界守卫, 并运行 `go test ./internal/protocol/...` 验证通过.
- [x] 4.2 在 `internal/lifecycle/manager.go` 的 `lock()` 中补充 `os.SameFile` inode 校验重试, 并在 `Destroy()` 销毁实例目录后安全删除 `.local/locks/instance-<name>`; 在 `internal/lifecycle/manager_test.go` 增加锁文件清理与并发锁单测并验证 `go test ./internal/lifecycle/...` 通过.

## 5. 全量离线与真链端到端验证

- [x] 5.1 运行 `mise run build` 与 `mise run test`, 确认主程序, CCaaS 链码编译及全部离线单测与架构守卫通过.
- [x] 5.2 在独立临时实例运行 `grad exp --suite Exp-3` 与 `grad exp --suite Exp-4` (输出至 `.local/exp-verify-boundaries`), 验证 `GET /events` 撤销延迟实测与 `C0/B0/B1/B2` 同输入性能对照全部通过, 结束后确认临时实例及其 `.local/locks/instance-*` 锁文件已彻底清理.

## Workflow follow-up

- 验证通过后运行 `openspec-verify-change` 与 `openspec-archive-change` 同步主规范并归档本变更.
