# Design

## Context

详见 `proposal.md`. 仓库已完成宏观五层目录建包 (`2026-11-26-refactor-five-layer-architecture`), 但底层底座 (`protocol/`, `chaincode/`, `platform/core/ledger/`, `platform/core/dao/`) 仍残留机制混杂, 驱动泄漏与并发隐患:
1. `protocol/didweb.go` 在纯协议核心中内嵌 `TestCA`, `DIDWebServer` 与具体 `*http.Client`, 导致 `protocol.VerifyAccessEvidencePackageWithCache` 绑定具体类型而非接口.
2. `chaincode/registry` 使用标准库 `encoding/json` v1, 且 `Read` 在 `cid.New` 之前执行无鉴权 `GetState`.
3. `platform/core/ledger/instance.go` (1771 行) 集成了 Fabric 客户端, Docker/OpenSSL/Go 链码构建, PG 建池, 通用文件工具, TestCA/HTTPS 服务与 29 个测试角色表.
4. `ledger.StateSource` 在签名中暴露 `pgx.Tx` 与 Fabric `ProbeLease`; `ledger/view.go` 跨层读取 `core/domain/registry` 的表且在事务内忽略 `link/%` 错误; `core/dao/central` 反向依赖 `core/ledger`.
5. `core/dao/tx.go` 会话咨询锁失败时不销毁连接; `core/dao/wallet.go` 持 `FOR UPDATE` 行锁做远程 HTTP, 且内存与 PostgreSQL 分支行为分裂.

## Goals / Non-Goals

**Goals:**

- 使 `grad/protocol` 成为纯粹, 零传输副作用的密码学与协议核, `grad/protocol/registry` 维持 100% 标准库零第三方依赖.
- 统一 `protocol` 与 `chaincode` 的严格 JSON 解析语义, 跨边界线协议 DTO 与规范常量.
- 消除 `StateSource` 中的 `pgx.Tx` 与 Fabric 专有字段泄漏, 消除 `core/dao/central -> core/ledger` 的包层级倒置, 统一 Fabric/Centralized 依赖闭包.
- 按 CCP 拆解 `core/ledger/instance.go`, 将开发期链码构建/Docker/测试角色与运行时账本客户端物理分离.
- 彻底修复 `core/dao` 的会话咨询锁泄漏, `FOR UPDATE` 持锁发 HTTP 与双后端语义分裂问题.

**Non-Goals:**

- 本变更不迁移 `core/domain/{gateway,procurement,registry,evidence}` 中的 130 条领域 SQL 或拆分 L3/L4/bootstrap (由第 2 阶段 `enforce-domain-dip-and-decompose-services` 承接).
- 本变更不重构 `experiments/` 驱动或 `web/` 前端 (分别由第 3, 4 阶段承接), 仅保证本阶段变更后全仓编译与既有测试通过.
- 不改变 `grad-auth-v1` 的核心密码学算法 (ES256, P-256, RFC 8785 JCS, SD-JWT, KB-JWT) 或既定静态测试向量输出字节.

## Decisions

### 决策 1: 反转 `protocol.DIDResolver` 接口并将传输/TestCA 移出协议核

- **选择**: 在 `grad/protocol` 定义极简抽象接口 `DIDResolver` (`Resolve(ctx context.Context, did string) ([]byte, error)` 或返回已核验原始文档字节与来源), 并提供纯内存并发安全的 `ArchivedDIDResolver` (内部深拷贝文档映射, 使用只读/加锁访问, 允许空映射而不回退网络); 将 `DIDWebServer`, `TestCA`/`ControlledCA`, 受控 HTTPS/mTLS `did:web` 客户端适配迁移至 `platform/internal/didweb` (或 `platform/core/didweb`), 保留纯协议层 `ParseDIDWebURL`, `VerifyDIDDocument` 与 `ExtractAppKey`.
- **备选方案**: 保留在 `protocol` 根目录但拆成子包 `protocol/didwebhttp`. 放弃原因: `protocol` 的模块定位是零传输副作用的纯协议基础核, 服务端/CA 传输适配理应归属 `platform` 基础设施外围.

### 决策 2: 共享跨边界线协议 DTO 与零依赖严格 JSON 原语

- **选择**:
  - 在 `grad/protocol/registry` 增加零第三方依赖的严格 JSON 对象解码器 (基于标准库 `encoding/json` Token 流状态机校验重复键, 未知字段, 精确大小写匹配与 `[-2^53+1, 2^53-1]` 安全整数), 供 `chaincode/registry` 直接复用并保持 `grad/protocol/registry` 零第三方依赖红线 (`test:arch` 核验).
  - 在 `grad/protocol/registry` 统一定义实体类型 (`EntityDomain`, `EntityIssuer`, `EntityUser`, `EntityAgent`, `EntityService`), 角色常量与规范状态常量; 在 `grad/protocol` 新增 `wire.go` 收敛网关/钱包/核账共用线协议 DTO (`ChallengeRequest`, `ChallengeResponse`, `ExecuteResponse`, `QuotePayload`, `OrderPayload`, `OrderOutcomeCaseRequest/Response`, `AuditOrderOutcomeRequest/Response`, `OrderOutcomeReceipt`, `OrderOutcomeReceiptResponse`), 让 `gateway`, `wallet`, `dao` 直接复用, 消灭 11 份重复定义与手工字段拷贝.
  - 废除 `WrapError(A, msg, NewError(B, msg))` 双层错误文案 kludge: 在 `registry.Error` 上增加显式 `ParentCode` / `AliasCodes []string` 字段 (只读匹配 `HasCode`), `Error()` 只格式化主错误码与单次描述.

### 决策 3: 拆解 `VerifyAccessEvidencePackageWithCache` 与有界 `SignatureCache`

- **选择**:
  - 将 `VerifyAccessEvidencePackageWithCache` 拆分为 5 个职责清晰的阶段验证步骤 (`verifyRequestAndChallengeBinding`, `verifyGrantChainAndRoot`, `verifyCredentialAndDisclosures`, `verifyTrustPaths`, `verifyKBJWTBinding`), 解析一次 `ParsedJWS` 并复用其 `Digest` 消除双次解码与重复 SHA-256; 用通用根权源判断替代硬编码 `Domain == "C"`.
  - 为 `SignatureCache` 增加默认容量上限 (如 `DefaultMaxSignatureCacheEntries = 4096`, 支持自定义容量) 及并发安全 FIFO/LRU 淘汰; `LocalVCv2Context()` 改为 `sync.Once` 初始化一次; 结构体字段元数据 `collectStructFields` 引入 `sync.Map` 按 `reflect.Type` 缓存.
  - `AssembleAccessEvidencePackage` 先构造副本/独立绑定输入再生成最终 `AccessEvidencePackage`, 任何错误路径零副作用.
  - `SignManagementDualProofBundle`/`SignRecoveryDualProofBundle` 共用底层 `dualProofSpec` 参数化签验核心, 统一强制 `0 < ExpiresAt - IssuedAt <= maxTTL`.

### 决策 4: 加固链码 `Read` 与撤销状态机

- **选择**:
  - `chaincode/registry` 的 `Read` 移至 `cid.New(stub)` 通道身份核验之后, 并仅允许查询明确列出的公开键前缀 (`bootstrap`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`, `probe/`), 拒绝 `binding/` 及任意其他键.
  - 重命名并纯化 `revocable` 为无副作用查询 `loadRevocableGrant` + 显式变更, 允许对 `ACTIVE` 与 `SUSPENDED` 委托执行撤销, 对已 `REVOKED` 统一返回 `ErrCodeAlreadyRevoked`, 统一 `ExpectedDigest` 可选校验语义; 将所有 `tx.match(...) == nil` 改为显式区分 `ErrCodeUnauthorized` 与底层 `GetState` 存储错误.

### 决策 5: 按 CCP 拆分 `core/ledger/instance.go` 并统一状态源架构

```text
platform/core/
  dao/          <-- 底层持久化基础设施: migrations, Tx/UnitOfWork, 安全 AdvisoryLock, ActionRepository
  ledger/       <-- 状态源抽象契约 (StateSource, StateSnapshot, 共享 DependencyClosure)
    fabric/     <-- Fabric 运行时客户端: Peer/Deliver 流, 固定高度 View, Probe, Journal (封装 SDK 类型)
    central/    <-- 中心化状态源 (原 core/dao/central 迁至此, 同级实现 ledger.StateSource, 彻底消除倒置)
    provision/  <-- 链码构建, CCaaS 打包, Docker/network.sh 部署编排 (仅 CLI/bootstrap/实机测试依赖)
```

- **选择**:
  - `StateSource` 接口不再接受 `pgx.Tx`, 改为接受 `dao.Tx` (或 `core/ledger` 定义的极简 `CheckpointLocker` 事务句柄抽象, 由 `core/dao` 适配), 并将 `CheckFresh` 返回值改为可判别 `FreshnessCheck` (`FabricProbe *ProbeLease` / `Centralized *CentralSnapshotMeta`), 彻底删除恒为 0 的 `RevocationEpoch` 与零生产调用方的 `CertJWSByID`/`CertJWSByDom`.
  - 将 `core/dao/central` 迁移至 `core/ledger/central` (与 `core/ledger/fabric` 并列实现 `ledger.StateSource`), 从而让 `core/dao` 彻底位于 `core/ledger` 下方, 取消 `arch_test.go` 对 `core/dao/central` 的豁免特例.
  - 在 `core/ledger` 提供唯一一份 `AssembleDependencyClosure(reader StateReader, leafGrantID string, opts ClosureOptions)` 供 Fabric 视图, 原始快照与中心化状态源共用, 统一 `MaxGrantDepth`, `BootstrapDigest`, `ParentDigest`, `PurchasingAuthority` 与 `Link` 加载规则, 移除硬编码 `"did:web:a.local:pa"` 与 `[]string{"A","C"}`, 所有 SQL 错误立即中止返回.
  - `ledger/provision` (或拆分出的部署器) 消除硬编码 `GOARCH=arm64` (默认 `runtime.GOARCH`, 允许显式目标架构覆盖), 去掉 `Deploy()` 内的 4 笔负向自测 (移入 `fabric_live_test.go`), 将 29 个测试角色表从账本核心移入测试/种子配置, 校验 `LoadAllDIDDocs` 清洗后路径防止 `..` 穿越, `UpdateDIDIndex` 解析损坏时直接返回错误不清空覆盖.

### 决策 6: 修复 `core/dao` 咨询锁泄漏与 `ActionStore` 架构

- **选择**:
  - 在 `core/dao/tx.go` 统一提供安全会话咨询锁实现: 若 `pg_advisory_lock` 超时/失败或 `pg_advisory_unlock` 失败, 调用 `conn.Hijack()` 并直接关闭底层连接 (不再 `conn.Release()` 回连接池), `ledger/journal` 复用该原语.
  - 删除零生产调用方的 `dao.Store` 浅封装与各处 1 行 `EnsureSchema`; 统一 `newUUID()` 在 `crypto/rand.Read` 失败时直接 `panic` (Just Crash), 杜绝可预测时间戳回退.
  - 将 `ActionStore` 拆分为 `ActionRepository` 接口 + 独立 `PostgresActionRepository` 和 `MemoryActionRepository`:
    - 两者完整且一致地实现 `SaveBoundQuote`/`GetBoundQuote`, `RecordClientActionChallenge`, `UpdateClientAction` 与 `ApplyOrderOutcomeReceipt` (内存实现使用结构化 map key 替代 `|` 拼接, 统一 `sendMu` 锁序, 返回规范哨兵 `ErrNotFound` 而非 `pgx.ErrNoRows`).
    - 彻底消除 `DispatchClientAction` 持 `FOR UPDATE` 跨网络回调的设计: 改为 "短事务校验 `sendRevision` 并记录派发尝试 (或内存级互斥) -> 释放 DB 连接执行网络发送 -> 短事务记录结果", 把领域状态机与 `OrderOutcomeReceiptResponse` 归位至 `core/domain/wallet` 与 `grad/protocol`.

## Risks / Trade-offs

- [跨 4 个模块的基础签名变动影响面较大] -> 采用先建新契约/新包并同步迁移全部调用方, 一次性删除旧过渡壳, 每次子模块调整后立即运行 `mise run test:unit`, `mise run test:db`, `mise run test:arch`, `mise run experiment:test` 与 `mise run test:fabric:compile`.
- [链码严格 JSON 解码可能拒绝历史宽松测试输入] -> 在 `chaincode/registry/registry_test.go` 与 `platform/` 集成测试中补齐正反向量, 确保所有合法调用方均由规范编码生成且负向重复键/大小写变形被准确拦截.
- [去除 `DispatchClientAction` 的 `FOR UPDATE` 持锁网络调用后仍需防止同键并发迟到重发] -> 保留发送前对 `sendRevision` 的原子检查与进程内按 `actionId` 的细粒度互斥锁, 结合服务端 `business_keys` 与 `idempotency_key` 唯一约束, 维持端到端幂等与停发语义不变.
- [迁移 `core/dao/central` 与拆分 `core/ledger` 需要同步调整 `platform/arch_test.go`] -> 同步更新 `arch_test.go` 分层规则并移除 `core/dao/central` 豁免项, 使依赖图更简洁严格.
