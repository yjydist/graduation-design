# Tasks

## 1. 纯化 `grad/protocol` 与 `grad/protocol/registry` 契约

- [x] 1.1 在 `grad/protocol/registry` 补充零第三方依赖的严格 JSON 解码原语, 实体类型/角色/状态常量及 `Error` 的 `AliasCodes` 字段 (取消双层 `WrapError` 重复错误文案), 并运行 `mise run test:arch` 与 `go test -race grad/protocol/registry/...` 验证零第三方依赖及重复键/大小写变形/超安全整数拒绝测试通过
- [x] 1.2 在 `grad/protocol` 新增共享跨边界线协议 DTO (`wire.go`), 清理 `protocol/errors.go` 冗余透传包装及 `IsHexDigest`/`validateStringSet` 重复校验, 修复 `AppKeyVersion`/`RemainingDepth` 数值类型漂移, 并运行 `go test -race grad/protocol/...` 验证全部静态向量与编解码测试通过
- [x] 1.3 在 `grad/protocol` 反转 `DIDResolver` 接口并提供并发安全深拷贝的 `ArchivedDIDResolver`, 将 `TestCA`, `ControlledTestDomains`, `DIDWebServer` 与 HTTPS/mTLS 传输适配迁移到 `platform/internal/didweb` (并更新 `protocol/AGENTS.md` 与 `docs/IMPLEMENTATION.md`), 修复 `DIDDocument.Validate` 悬空密钥引用检查并运行 `go test -race grad/protocol/... grad/platform/internal/didweb/...` 验证并发安全与 nil 映射拒绝行为
- [x] 1.4 拆解 `VerifyAccessEvidencePackageWithCache` 为阶段校验器, 移除硬编码域 `"C"`, 为 `SignatureCache` 增加容量上限与淘汰策略, 缓存 `LocalVCv2Context()` 与结构体反射元数据, 修复 `AssembleAccessEvidencePackage` 失败原地污染 (`"pending-kb"`) 与注册/恢复双证明重复及 TTL 分叉, 并运行 `go test -race grad/protocol/...` 验证全部证据包, 缓存淘汰与双证明边界测试通过

## 2. 加固 `grad/chaincode/registry` 严格解析与访问边界

- [x] 2.1 将 `chaincode/registry/main.go` 的 `dispatch[T]` 切换为 `grad/protocol/registry` 零依赖严格 JSON 解码器, 统一负载上限与实体/角色常量, 为 `Read` 补齐 `cid.New` 通道身份鉴权与公开键前缀白名单 (`binding/` 被拒), 并更新 `chaincode/AGENTS.md` 后运行 `go test -race grad/chaincode/...` 验证严格 JSON 负例与未鉴权/越界 `Read` 拒绝用例通过
- [x] 2.2 统一 `chaincode/registry` 信任管理权限错误码, 重构 `revocable` 为无副作用加载并允许撤销 `SUSPENDED` 委托与统一 `ALREADY_REVOKED`/`ExpectedDigest` 语义, 修复 `tx.match` 吞错并补齐导出的状态机设计注释, 运行 `mise run chaincode:build` 与 `go test -race grad/chaincode/...` 验证构建与全量状态机单测通过

## 3. 重构 `platform/core/ledger` 状态源抽象与拆解 `instance.go`

- [x] 3.1 净化 `StateSource`, `HistoricalStateSource` 与 `StateSnapshot` 契约 (移除接口中的 `pgx.Tx` 与强制 `ProbeLease`, 删除死字段 `RevocationEpoch` 与 `CertJWSByID`/`CertJWSByDom`), 抽出单一共享依赖闭包装配器 `AssembleDependencyClosure` 替代 `RawSnapshot`, `StateProvider` 与中心化三套分叉实现, 清除硬编码 `"did:web:a.local:pa"`, `[]string{"A","C"}` 与跨层读取 `certification_*` 表, 修复事务内 `link/%` 静默吞错及 `mapViewErr` 子串匹配, 并运行 `go test -tags=db -race grad/platform/core/ledger/...` 验证固定高度与事务故障 fail-closed 测试通过
- [x] 3.2 将 `platform/core/dao/central` 迁移至 `platform/core/ledger/central` 并列实现 `ledger.StateSource`, 更新 `platform/arch_test.go` 移除 `core/dao/central` 例外规则, 运行 `mise run test:arch` 与 `go test -tags=db -race grad/platform/core/ledger/central/...` 验证依赖方向与 C0 锁后重检测试通过
- [x] 3.3 按 CCP 拆解 `platform/core/ledger/instance.go` 为运行时 Fabric 客户端 (`fabric/`), 链码构建与网络部署编排 (`provision/`, 消除硬编码 `GOARCH=arm64`, 29 个测试角色与生产 `Deploy()` 内联负向自测, 修复 `LoadAllDIDDocs` 路径穿越与 `UpdateDIDIndex` 覆盖清空), 隐藏 `Journal`/`PeerClient` 的底层 SDK 与 `*pgxpool.Conn` 类型, 修正 `SubmitOrResume` 使用 `ReadPeer()`, 移出实验专用 `(*Instance).RevokeGrant`, 并更新 `platform/AGENTS.md` 后运行 `mise run test:unit` 与 `mise run test:fabric:compile` 验证通过

## 4. 修复 `platform/core/dao` 咨询锁泄漏与意图锁架构

- [x] 4.1 重写 `platform/core/dao/tx.go` 会话咨询锁原语 (加锁或解锁失败时 `Hijack` 关闭底层连接绝不归还连接池) 并让 `ledger/journal` 复用该原语, 删除死封装 `dao.Store` 与冗余 `EnsureSchema` 透传, `newUUID` 改为 `crypto/rand.Read` 失败即崩溃 (Just Crash), 并运行 `go test -tags=db -race grad/platform/core/dao/...` 验证锁异常连接销毁与并发重入测试通过
- [x] 4.2 将 `core/dao/wallet.go` 的 `ActionStore` 拆分为纯持久化接口及语义完全对等的 `PostgresActionRepository` 与 `MemoryActionRepository` (补齐内存版 `SaveBoundQuote`/`GetBoundQuote`, 消除 `pgx.ErrNoRows` 驱动错误泄漏, 用结构化 key 替换 `|` 拼接并统一锁序), 迁出领域状态机与 HTTP DTO 至 `wallet`/`protocol`, 将 `DispatchClientAction` 改为短事务校验 `sendRevision` 后释放 DB 连接再发网络请求, 并运行 `go test -tags=db -race grad/platform/core/dao/... grad/platform/core/domain/wallet/...` 验证并发派发与双后端等价回归通过

## 5. 全仓集成与架构门禁验证

- [x] 5.1 适配 `platform/core/domain/`, `platform/bootstrap/`, `platform/cmd/` 与 `experiments/` 对底座新契约的调用点, 运行 `mise run test:arch`, `mise run test:vet`, `mise run test:race`, `mise run test:db`, `mise run experiment:test` 与 `mise run test:fabric:compile` 确认全仓零编译与回归失败
