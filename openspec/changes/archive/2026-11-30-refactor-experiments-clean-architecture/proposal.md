# Proposal

## Why

当前实验模块 (`experiments/`) 虽然物理独立为 `grad/experiments`, 但在内部实现上严重违背 `AGENTS.md` 边界与工程准则: `experiments/go.mod` 直接依赖 `pgx/v5` 与 `fabric-protos-go-apiv2`, 含 26 条直连 12 张平台内部表的原始 SQL 并在 `e1/driver/evidence.go` 重写 Fabric 区块与 `KVRWSet` Protobuf 解码; `cmd/exp/analyze.go` (1681 行), `e6/driver/main.go` (1308 行) 与 `cmd/exp/run.go` (1076 行) 把驱动, 分析与 CLI 揉在 `package main` 中, 导致 CSV/JSON schema 在 producer 与 analyzer 之间原样复制粘贴, `harness.RequestAccounting` 沦为死代码并被重造 3 份; `e1Trial` 将 `context.Context` 存为结构体字段并依赖 `stage == "F06"` 隐式触发 HTTP 中间件副作用; 多处存在静默吞错与英文子串匹配分类. 趁正式论文实验尚未锁定历史样本且第 1, 2 阶段已暴露平台只读观测 API, 需将 `experiments/` 彻底重构为基于平台公开契约的高内聚库与极薄 CLI.

## What Changes

- **BREAKING**: 彻底斩断 `experiments/` 对平台 L1 物理表与 Fabric 底层 Protobuf 的直连: 从 `experiments/go.mod` 移除 `pgx/v5`, `fabric-protos-go-apiv2` 与 `google.golang.org/protobuf` 直接依赖, 并在 `experiments/arch_test.go` 中静态禁止实验代码直接导入数据库驱动或 Fabric Protobuf 包; 将全部 26 条原始 SQL 替换为第 2 阶段提供的平台公开只读观测与上下文控制 API, 将手写区块解码替换为 `ledger.DecodeBlock`/`ParseWrites`, 将手写 JWS/SD-JWT 拆包替换为 `protocol` 公开函数, 复用 `bootstrap.BuildWallet` 替代 `e1/driver/live.go` 156 行手写钱包装配, 直接调用公开领域接口更新可信上下文替代 `httptest` 绕道.
- **BREAKING**: 将实验驱动与离线分析从 `package main` 提升为可复用的强类型库包 (`experiments/baseline`, `experiments/e1`, `experiments/e6`, `experiments/runner`), 每个实验包唯一拥有自己的强类型 CSV/JSON 原始记录 schema, 驱动执行器与离线复算器, 消除 `e1`/`e6` driver 与 `cmd/exp/analyze.go` 之间的 verbatim schema 复制以及两处进程读写合并 `manifest.json`/`summary.json` 的无类型 `map[string]any` 脆弱契约.
- **BREAKING**: 将 `experiments/cmd/exp` 瘦身为薄 Cobra CLI 入口 (仅做参数解析, 校验与分派至库包), 合并 `executeE1Run` 与 `executeE6Run` 的重复构建/网络启停/清单编排逻辑并统一使用 `harness.FabricNetworkCmd`; 拆解 `RunSummary` 与 `RunOptions` 中混杂的 E1/E6 专用字段.
- **BREAKING**: 治理 `experiments/harness` 通用性与死代码: 全仓统一采用 `harness.RequestAccounting` (消灭 `baseline`, `e6`, `analyze` 三份重造实现), 抽出共用的上下文驱动网关观测拦截器 (消灭 3 份 `httptest` 包装与 `baseline` 闭包 `active` 共享状态), 统一可空 CSV 编解码与秘密扫描扩展名集合, 将实验专有输出文件名列表移出通用 `harness/scan.go` (改由调用方传入扫描策略).
- **BREAKING**: 重构 `e1` 与 `e6` 内部状态流与异常治理: 移除 `e1Trial` 中的 `ctx` 字段与 `stage == "F06"` 隐式 HTTP 中间件副作用 (改为显式返回用例产物), 用结构化用例失败原因枚举替代 `isUpstreamCascadeError` 英文子串匹配, 修复 `absent()`, `enrichProbeRecords()`, `analyze.go` 反序列化与 `run.go` 多处静默吞错, 全面替换 1-2 字母晦涩字段与硬编码协议字符串常量.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `reproducible-procurement-experiments`: 强化实验模块与平台存储/底层协议的编译期隔离 (禁止实验直接依赖数据库驱动或手写 Fabric Protobuf 解码), 强制实验驱动与离线分析共享单一强类型原始记录 schema 与统一请求核算口径, 禁止静默忽略数据反序列化或核对错误以及基于自由文本子串的失败归类.

## Impact

- 依赖前序变更: 必须在 `harden-protocol-chaincode-ledger-core` (第 1 阶段) 与 `enforce-domain-dip-and-decompose-services` (第 2 阶段) 完成并暴露平台公开观测与上下文接口后实施.
- 受影响路径: `experiments/go.mod`, `experiments/arch_test.go`, `experiments/harness/`, `experiments/baseline/`, `experiments/e1/`, `experiments/e6/`, `experiments/cmd/exp/`, `experiments/AGENTS.md` 与 `mise.toml` (如有实验驱动构建路径变动).
- 本变更不兼容旧实验运行目录格式, 面向重构后的新架构直接运行并保证 `mise run test:arch` 与 `mise run experiment:test` 全绿.
