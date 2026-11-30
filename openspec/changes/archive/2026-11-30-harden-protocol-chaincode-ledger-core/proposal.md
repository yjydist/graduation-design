# Proposal

## Why

当前底层核心 (`protocol/`, `chaincode/`, `platform/core/ledger/`, `platform/core/dao/`) 存在多处违背 `AGENTS.md` 软件设计与工程准则的结构性缺陷: `grad/protocol` 混入 `TestCA`, 真实 HTTPS `DIDWebServer` 与具体 HTTP 客户端; `chaincode/registry` 使用非严格 `encoding/json` v1 且 `Read` 未校验调用者身份; `core/ledger/instance.go` 膨胀为 1771 行上帝文件; `StateSource` 抽象接口直接泄漏 `pgx.Tx` 与 Fabric `ProbeLease`; `core/ledger/view.go` 跨层直查上层 `core/domain/registry` 私有表并在事务内静默吞错; `core/dao/tx.go` 存在会话咨询锁连接泄漏且 `core/dao/wallet.go` 在 PostgreSQL `FOR UPDATE` 行锁内执行远程 HTTP 调用. 趁尚未发布 `v1.0.0` 且论文实验尚未固化旧数据格式, 需先夯实底层纯协议核, 链码与状态持久化底座, 为上层全面落实依赖反转 (DIP) 提供干净契约.

## What Changes

- **BREAKING**: 在 `grad/protocol` 中引入纯抽象 `DIDResolver` 接口, 将 `TestCA`, `ControlledTestDomains`, `DIDWebServer` 及具体 HTTP/mTLS 解析适配器移出协议核心; 拆解 545 行 `VerifyAccessEvidencePackageWithCache`, 消除硬编码域 `"C"`, 为 `SignatureCache` 增加有界淘汰, 缓存不可变 VC v2 上下文与反射结构元数据, 修复 `AssembleAccessEvidencePackage` 失败原地污染, `DIDDocument.Validate` 悬空引用漏洞与双证明重复实现, 并消除 `WrapError(A, msg, NewError(B, msg))` 双重错误文案.
- **BREAKING**: 在 `grad/protocol` 与零第三方依赖的 `grad/protocol/registry` 集中定义跨边界线协议 DTO (网关挑战/执行/报价/订单/核账单/回执) 与权威角色/实体/资源/状态常量, 消灭 `gateway`, `wallet`, `dao`, `chaincode` 的多份手工复制.
- **BREAKING**: 加固 `grad/chaincode/registry`: 统一采用零第三方依赖的严格 JSON 解析语义 (拒绝重复键, 大小写不敏感匹配与超 `2^53-1` 整数), 为 `Read` 补齐 `cid.New` 调用者认证与公开键前缀约束, 统一角色常量, 权限拒绝码与委托撤销状态机 (`SUSPENDED` 允许撤销, 统一 `ExpectedDigest` 与 `ALREADY_REVOKED` 语义), 消除 `tx.match` 吞错.
- **BREAKING**: 按 CCP 拆解 1771 行 `platform/core/ledger/instance.go`, 分离运行时 Fabric Peer/Deliver 客户端与链码构建/CCaaS/Docker/Shell 运维部署器, 移除硬编码 `GOARCH=arm64`, 29 个测试角色映射与生产 `Deploy()` 内联负向自测, 修复 `LoadAllDIDDocs` 路径穿越与 `UpdateDIDIndex` 覆盖清空, 隐藏 `Journal`/`PeerClient` 的底层 Fabric SDK 与 `*pgxpool.Conn` 类型, 将实验专用 `RevokeGrant` 移交通用管理/观测接口.
- **BREAKING**: 重构 `StateSource` 与 `StateSnapshot` 契约, 从抽象接口移除 `pgx.Tx` 与 Fabric 专有 `ProbeLease`, 消除 `core/dao/central` 反向导入 `core/ledger` 的层级倒置; 删除 `ledger/view.go` 对 `certification_receipts`/`certification_outbox` 的无用跨层 SQL, 硬编码 `"did:web:a.local:pa"` 与 `[]string{"A","C"}`, 修复事务内 `link/%` 静默吞错, 统一 `View.RawSnapshot`, `StateProvider` 与中心化状态源的固定高度依赖闭包与校验规则.
- **BREAKING**: 修复 `core/dao/tx.go` 会话咨询锁连接泄漏并统一与 `ledger/journal.go` 的咨询锁原语; 删除死封装 `dao.Store` 与 `EnsureSchema` 透传; `newUUID` 在 `crypto/rand.Read` 失败时遵循 Just Crash 语义; 将 `ActionStore` 拆分为纯持久化接口与行为一致的 Postgres/Memory 实现, 移出领域状态机与 HTTP 响应 DTO, 彻底消除 `DispatchClientAction` 持 `FOR UPDATE` 行锁发远程 HTTP 的并发隐患.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `verifiable-protocol`: 反转 `DIDResolver` 抽象并纯化协议核, 沉淀共享跨边界线协议 DTO 与规范常量, 为 `SignatureCache` 增加有界容量, 加固 `DIDDocument` 引用校验, 双证明一致性与单层结构化错误语义.
- `authorization-registry`: 强制链码严格 JSON 解码, 通道身份鉴权 `Read` 与公开键白名单, 统一链码角色常量, 权限错误码及委托撤销状态机规则.
- `fixed-height-state`: 净化 `StateSource`/`StateSnapshot` 无驱动泄漏抽象契约, 统一 Fabric 与中心化状态源的一致快照装配与依赖闭包规则, 禁止账本视图跨层读取业务表或在事务内静默忽略查询错误.

## Impact

- 本变更是全仓架构演进序列的 **第 1 阶段 (底座层)**, 完成后依次解锁 `enforce-domain-dip-and-decompose-services` (第 2 阶段) 与 `refactor-experiments-clean-architecture` (第 3 阶段).
- 受影响模块与文件: `protocol/`, `chaincode/`, `platform/core/ledger/`, `platform/core/dao/`, 以及 `platform/core/domain/`, `platform/bootstrap/`, `experiments/` 中对上述公开契约的直接调用点 (在第 1 阶段保持编译和测试全绿).
- 同步更新 `docs/IMPLEMENTATION.md`, `protocol/AGENTS.md`, `chaincode/AGENTS.md`, `platform/AGENTS.md` 中的协议 DTO, 链码安全边界与账本分层说明.
