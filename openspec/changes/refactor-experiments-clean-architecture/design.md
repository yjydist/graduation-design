# Design

## Context

详见 `proposal.md`. 第 1, 2 阶段已在平台侧开放干净的只读观测, 账本块解码与可信上下文公开 API. 当前 `experiments/` 仍残留 26 条直查平台内部表的原始 SQL, `e1/driver/evidence.go` 手写 Fabric Protobuf 解码, 3 个超千行 `package main` 单体文件 (`cmd/exp/analyze.go` 1681 行, `e6/driver/main.go` 1308 行, `cmd/exp/run.go` 1076 行), 多份复制粘贴的 CSV schema, 闲置的 `harness.RequestAccounting`, 以及 `e1Trial` 中结构体存 `ctx` 与 `stage == "F06"` 隐式副作用. 由于实验可视为全新起点, 本变更可一步重构至理想架构.

## Goals / Non-Goals

**Goals:**

- 从 `experiments/go.mod` 彻底移除 `pgx/v5`, `fabric-protos-go-apiv2` 与 `google.golang.org/protobuf`, 并用 `experiments/arch_test.go` 静态锁死.
- 让驱动产出与离线复算共用唯一一份强类型 schema 库包, 消除所有 CSV/JSON 结构体复制与两处写同一清单文件的无类型 `map[string]any` 合并.
- 将 `cmd/exp` 瘦身为纯粹的薄 CLI 入口, 统一 `e1`/`e6` 编排器与 `harness` 通用能力 (`RequestAccounting`, 上下文驱动网关观测器, 参数化秘密扫描).
- 消除 `e1` 与 `baseline` 的隐式中间件副作用, 结构体存 `ctx`, 英文子串失败分类与全部静默吞错.

**Non-Goals:**

- 不保留重构前旧运行目录格式兼容 (符合 `reproducible-procurement-experiments` 规范要求).
- 不新增实验论文写作内容或修改 E1-E8 的研究问题与科学判据定义.

## Decisions

### 决策 1: `experiments/` 目标包结构 (库与薄 CLI 分离)

```text
experiments/
  arch_test.go      <-- 禁止 platform/internal, chaincode, pgx/v5, fabric-protos, protobuf
  harness/          <-- 纯通用实验底座: Env/FabricNetworkCmd, RequestAccounting, GatewayObserver,
                        ParametrizedSecretScanner, AtomicIO/NullableCSV, SourceSnapshot
  runner/           <-- 共用正式实验生命周期编排: 固定构建快照, 网络启停, 清单写入与终态汇总
  baseline/         <-- C0/B0/B1 库包: schema + 驱动 + 核对 (通过平台公开观测 API, 零 SQL)
  e1/               <-- E1 库包: schema.go (唯一 CSV/JSON 类型与结构化 CaseCategory),
                        driver.go (显式依赖与产物传递), analyze.go (离线复算与 Markdown 渲染)
    driver/main.go  <-- 极薄子进程入口 (仅解析 flag 调用 e1.Run)
  e6/               <-- E6 库包: schema.go, driver.go, analyze.go
    driver/main.go  <-- 极薄子进程入口 (仅解析 flag 调用 e6.Run)
  cmd/exp/          <-- 薄 Cobra CLI (<= 250 行): baseline / run / analyze 参数解析并委托给各库包
```

- **理由**: 原 `e1/driver` 与 `e6/driver` 放在 `package main` 中, 导致 `cmd/exp/analyze.go` 无法导入其类型只能复制粘贴 CSV 结构体和 JSON 键名. 将核心提炼为可导入库包后, producer 与 analyzer 在编译期共享唯一类型, `cmd/exp` 彻底摆脱千行单体文件.

### 决策 2: 彻底消灭 26 条原始 SQL 与 Fabric Protobuf 重写

- **选择**:
  - 决策, 挑战, 报价, 订单, 业务键, 目录定价与可信上下文读取/更新全部改为调用第 2 阶段在 `core/domain/gateway` 暴露的公开 `Observer` 与 `UpdateContext` 方法 (不再 `httptest.NewRequest(POST, "/v1/contexts/...")`).
  - `fabric_block`, `fabric_version`, `fabric_current` 查询及 `e1` 区块导出全部改调 `core/ledger` 公开的 `ListAppliedBlocks`, `DecodeBlock`, `ParseWrites` 与快照读取 API; 钱包与材料加载复用 `bootstrap.BuildWallet` 与 `seed`/`protocol` 公开函数 (删掉手写 `decodeGrantPayload` 与 156 行手写 `e1Trial.wallet`).
  - `experiments/arch_test.go` 新增规则阻断 `github.com/jackc/pgx/v5`, `github.com/hyperledger/fabric-protos-go-apiv2`, `google.golang.org/protobuf`, 确保永不回流.

### 决策 3: 统一 `harness` 通用抽象并清理反向场景泄漏

- **选择**:
  - 在 `baseline`, `e6` 与 `analyze` 全量采用 `harness.RequestAccounting` (必要时补充最小通用字段), 消除 3 套重复的请求计数统计.
  - 在 `harness` 提供上下文携带关联标签的 `GatewayObserver` (取代 3 份 `httptest.NewRecorder` 包装以及 `baseline` 闭包可变变量 `active`), 调用方按需传 `context.WithValue` 绑定用例元信息, 并发安全无隐式共享状态.
  - 将 `harness/scan.go` 的 `isStrictPublicExport` 中硬编码的 E1/E6/baseline 文件名清单移出 `harness`, 改为调用方传入 `ScanProfile` (包含公开文件集合与统一跳过的二进制扩展名集合, 供 `runner` 与 `scan` 共享, 消除 `countScannedFiles` 重复).
  - 统一 `harness/io.go` 的可空 CSV 编解码辅助函数, 消除 `baseline`, `e6`, `analyze` 三套可空格式化/解析实现.

### 决策 4: 消除 `e1` 隐式时序耦合与自由文本分类, 全面 fail-closed

- **选择**:
  - `e1.Runner` 彻底移除 `ctx` 结构体字段 (逐方法显式传入 `ctx context.Context`), 拆分 `e1Trial` 24 字段为不可变 `Config` + 显式阶段结果结构体 (`ModeArtifacts`: `Delegated`, `Quote800`, `EvidencePackage`, `Challenge`), 由用例函数显式返回而非依赖 HTTP 中间件检查 `stage == "F06"` 偷塞字段.
  - 在 `e1.CaseResult` 中引入强类型 `Category` (`pass`, `fail`, `upstream_blocked`, `not_executed`) 与 `BlockedByCase string`, 离线复算 `e1.Analyze` 直接读取结构化字段, 彻底删除 `isUpstreamCascadeError` 英文子串匹配.
  - 所有清单与汇总合并使用强类型 `Manifest` / `Summary` 结构体 (含分实验 typed extension 字段, 替代 `RunSummary` 的无类型 `any` 拼盘); 修复 `absent()` 错误掩盖, `enrichProbeRecords()` 静默丢错, `json.Marshal`/`Unmarshal` 忽略错误及 `cmd/exp/run.go` 忽略 `WriteJSON`/`TeardownFabric` 错误; 将全部 1-2 字母字段 (`i`, `d`, `f`, `sp`, `c0`) 重命名为清晰领域名词.

## Risks / Trade-offs

- [实验库包拆分后需保持独立驱动二进制可用于固定构建快照 (`prepareFixedBuild`)] -> `e1/driver/main.go` 与 `e6/driver/main.go` 仍保留为极薄 `package main` 入口 (`<= 40` 行), 既满足源码快照与独立构建复现, 又让全部逻辑位于可测试, 可复用的库包内.
- [移除 `pgx` 后若某项实验观测需求在平台公开 API 中尚有缺口] -> 遵循 `AGENTS.md` 原则: 先在平台侧补充通用, 脱敏的只读观测接口并独立单测, 再由实验侧接入, 绝不走回直连数据库表的捷径.
