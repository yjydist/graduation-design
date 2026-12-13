## MODIFIED Requirements

### Requirement: 固定凭证上下文与 did:web 摘要解析
协议核 SHALL 内置固定 W3C VC v2 `@context` 并仅依赖抽象 `DIDResolver` 接口, 不耦合具体 HTTP/TLS 传输. 验证端 SHALL 核对 DID 文档规范摘要与链上 `didDocumentDigest` 一致, 提取登记 `appKeyId` 的 P-256 公钥并检查 `authentication`/`assertionMethod` 用途; T 根 DID 文档 SHALL 从预置本地副本加载并核对摘要. 验证端 SHALL 支持按 `(did, documentDigest)` 进行并发安全且容量有界的内容寻址 DID 文档缓存, 并在收到外部失效通知时清理; DID 端点返回 HTTP 401 或 403 时 SHALL 保留 `UNAUTHORIZED`, 返回 503 时 SHALL 报告 `STATE_UNAVAILABLE`.

#### Scenario: DID 文档摘要不匹配或密钥用途非法被拒绝
- **WHEN** 解析到的 DID 文档与链上 `didDocumentDigest` 不一致或密钥不具备所需用途
- **THEN** 协议核拒绝验证并返回 `DID_DOCUMENT_MISMATCH` 或 `DID_KEY_PURPOSE_INVALID`

#### Scenario: 相同摘要的 DID 文档命中内容寻址缓存
- **WHEN** 同一路径在链上 `didDocumentDigest` 未变更期间连续发起两次访问核验
- **THEN** 第二次核验复用 `(did, documentDigest)` 缓存中的公钥与文档校验结果, 不重复触发底层 `DIDResolver` 外部读取; 当摘要变更或收到失效通知时重新解析

### Requirement: 证据包逐跳单调收缩与持有者绑定核验
协议核 SHALL 验证包含通用访问请求 (`resource`, `action`, `taskId`, `audience`, `idempotencyKey` 与通用业务属性集合), 任务规格, `challengeId`, 叶子 SD-JWT (`KB-JWT`), 祖先凭证, 委托链与域认证的访问证据包, 校验 `KB-JWT` 对 `nonce`, `aud`, `requestHash` 与 `chainHash` 的持有者绑定, 并验证委托逐跳单调收缩 (`resources`/`actions`/`audiences` 子集, 按 `request.`, `disclosed.`, `business.` 区分取值来源的 `constraints` 的 `max`/`min`/`in`/`eq` 单调收紧, 时间窗口收缩与剩余深度递减). 验证结果 SHALL 透出已核验的 `Disclosed` 声明集合, 禁止自委托 (`issuer == subject`), 并将任务取消与委托过期区分返回明确拒绝码.

#### Scenario: 委托逐跳收缩通过与权限扩张拒绝
- **WHEN** `G2` 满足相对 `G1` 的全部单调收缩条件且 `KB-JWT` 有效
- **THEN** 协议核判定通过并在核验结果中透出叶子 SD-JWT 的 `Disclosed` 声明; 若 `G2` 扩大约束上限, 动作集合或有效时间窗口, 返回 `DELEGATION_EXPANSION`

#### Scenario: 自委托与已取消任务被精确拒绝
- **WHEN** 委托的签发者与受托者为同一主体, 或访问引用了状态为 `CANCELLED` 的任务
- **THEN** 协议核分别拒绝自委托并针对已取消任务返回 `TASK_CANCELLED` 而非 `GRANT_EXPIRED`

### Requirement: 单模块纯协议核与精简规范错误码
纯协议包 (`internal/protocol`) SHALL 零外部机制依赖且零具体业务耦合 (禁止导入 Fabric, SQLite, HTTP, OPA, MCP 或采购业务包, 禁止硬编码商品, 报价, 订单字段或固定组织 MSP 名称), 统一定义通用跨域认证与委托线协议结构及精简规范领域错误码, 供链码, 通用框架, 业务插件与实验共享. 具体业务的拒绝原因 (如超额或报价过期) SHALL 由业务插件通过策略拒绝码与业务 `Reason` 表达.

#### Scenario: 纯协议包独立编译与错误语义一致
- **WHEN** 单独执行 `go test ./internal/protocol/...` 并检查其导出类型与包导入
- **THEN** 零外部驱动与零采购业务字段即可通过全部测试, 跨组件共享同一套通用规范错误码
