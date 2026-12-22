# verifiable-protocol Specification

## Purpose

为跨域身份认证与采购委托提供确定性编码, 固定的 W3C VC v2 上下文与链上摘要锚定的 `did:web` 解析, 并结合链上状态快照核验 ES256 域认证, SD-JWT 身份凭证, 委托 JWS 与 `KB-JWT` 访问证据包.

## Requirements

### Requirement: 精简规范编码, 账号承诺与挑战 nonce
协议核 SHALL 提供确定性规范 JSON 摘要 (SHA-256 小写 hex), 256 KiB 请求体上限, P-256/ES256 公私钥编码, 32 字节无填充 base64url 随机挑战 `nonce` 校验以及带盐账号承诺 (`SHA256(domainId, localAccountId, salt)`), 保持原账号与盐值不出域.

#### Scenario: 带盐账号承诺确定性与非法 nonce 拒绝
- **WHEN** 域内注册计算账号承诺或服务端校验挑战 `nonce`
- **THEN** 相同输入生成一致摘要, 非法编码或长度不符的 `nonce` 返回 `INVALID_SCHEMA`

### Requirement: 固定凭证上下文与 did:web 摘要解析
协议核 SHALL 内置固定 W3C VC v2 `@context` 并仅依赖抽象 `DIDResolver` 接口, 不耦合具体 HTTP/TLS 传输. 验证端 SHALL 核对 DID 文档规范摘要与链上 `didDocumentDigest` 一致, 提取登记 `appKeyId` 的 P-256 公钥并检查 `authentication`/`assertionMethod` 用途; T 根 DID 文档 SHALL 从预置本地副本加载并核对摘要. 验证端 SHALL 支持按 `(did, documentDigest)` 进行并发安全且容量有界的内容寻址 DID 文档缓存, 并在收到外部失效通知时清理; DID 端点返回 HTTP 401 或 403 时 SHALL 保留 `UNAUTHORIZED`, 返回 503 时 SHALL 报告 `STATE_UNAVAILABLE`.

#### Scenario: DID 文档摘要不匹配或密钥用途非法被拒绝
- **WHEN** 解析到的 DID 文档与链上 `didDocumentDigest` 不一致或密钥不具备所需用途
- **THEN** 协议核拒绝验证并返回 `DID_DOCUMENT_MISMATCH` 或 `DID_KEY_PURPOSE_INVALID`

#### Scenario: 相同摘要的 DID 文档命中内容寻址缓存
- **WHEN** 同一路径在链上 `didDocumentDigest` 未变更期间连续发起两次访问核验
- **THEN** 第二次核验复用 `(did, documentDigest)` 缓存中的公钥与文档校验结果, 不重复触发底层 `DIDResolver` 外部读取; 当摘要变更或收到失效通知时重新解析

### Requirement: 三类核心协议材料签发与验签
协议核 SHALL 使用 ES256 签发并核验三类协议材料: T 签发的 `DomainAuthorityCredential` (`typ="vc+jwt"`), 域身份机构签发的 `EnterpriseIdentityCredential` (`typ="vc+sd-jwt"` 按需披露) 与签发者签发的 `Grant` (`typ="grad-delegation+jwt"`). 身份凭证链上锚定摘要仅覆盖 `issuer-signed compact JWT`, 不包含可变披露与 `KB-JWT`.

#### Scenario: 同一身份凭证不同披露共享链上锚点
- **WHEN** 持有者对同一份已登记身份凭证选择不同可选属性生成两次 SD-JWT 出示
- **THEN** 两次出示均匹配同一链上凭证摘要并通过验签

### Requirement: 证据包逐跳单调收缩与持有者绑定核验
协议核 SHALL 验证包含通用访问请求 (`resource`, `action`, `taskId`, 受众字段 `aud`, `idempotencyKey` 与通用业务属性集合), 任务规格, `challengeId`, 叶子 SD-JWT (`KB-JWT`), 祖先凭证, 委托链与域认证的访问证据包, 校验 `KB-JWT` 对 `nonce`, `aud`, `requestHash` 与 `chainHash` 的持有者绑定, 并验证委托逐跳单调收缩 (`resources`/`actions`/`audiences` 子集, 按 `request.`, `disclosed.`, `business.` 区分取值来源的 `constraints` 的 `max`/`min`/`in`/`eq` 单调收紧, 时间窗口收缩与剩余深度递减). 验证结果 SHALL 透出已核验的 `Disclosed` 声明集合, 禁止自委托 (`issuer == subject`), 并将任务取消与委托过期区分返回明确拒绝码.

#### Scenario: 委托逐跳收缩通过与权限扩张拒绝
- **WHEN** `G2` 满足相对 `G1` 的全部单调收缩条件且 `KB-JWT` 有效
- **THEN** 协议核判定通过并在核验结果中透出叶子 SD-JWT 的 `Disclosed` 声明; 若 `G2` 扩大约束上限, 动作集合或有效时间窗口, 返回 `DELEGATION_EXPANSION`

#### Scenario: 自委托与已取消任务被精确拒绝
- **WHEN** 委托的签发者与受托者为同一主体, 或访问引用了状态为 `CANCELLED` 的任务
- **THEN** 协议核分别拒绝自委托并针对已取消任务返回 `TASK_CANCELLED` 而非 `GRANT_EXPIRED`

### Requirement: 有界静态验签缓存与披露范围隔离
协议核 SHALL 提供并发安全且容量有界的静态验签缓存, 键绑定材料摘要, 算法, `appKeyId` 与密钥版本. 缓存命中 SHALL 仅跳过椭圆曲线签名计算, 不得跳过链上动态状态, 密钥版本或实际披露声明范围检查; 域资格收缩后, 隐藏已移除可选属性的出示通过, 披露该属性返回 `ISSUER_SCOPE_INVALID`.

#### Scenario: 域资格收缩后隐藏与披露判定隔离
- **WHEN** T 在同密钥下从域资格移除可选属性 `department`
- **THEN** 仅披露 `domain` 与 `role` 的出示验证通过, 披露 `department` 的出示返回 `ISSUER_SCOPE_INVALID`

### Requirement: 单模块纯协议核与精简规范错误码
纯协议包 (`internal/protocol`) SHALL 零外部机制依赖且零具体业务耦合 (禁止导入 Fabric, SQLite, HTTP, OPA, MCP 或采购业务包, 禁止硬编码商品, 报价, 订单字段或固定组织 MSP 名称), 统一定义通用跨域认证与委托线协议结构及精简规范领域错误码, 供链码, 通用框架, 业务插件与实验共享. 具体业务的拒绝原因 (如超额或报价过期) SHALL 由业务插件通过策略拒绝码与业务 `Reason` 表达.

#### Scenario: 纯协议包独立编译与错误语义一致
- **WHEN** 单独执行 `go test ./internal/protocol/...` 并检查其导出类型与包导入
- **THEN** 零外部驱动与零采购业务字段即可通过全部测试, 跨组件共享同一套通用规范错误码

### Requirement: 紧凑材料的最终大小与时间错误
签名, 披露出示与绑定 SHALL 在各自最终编码超过 256 KiB 时返回 INVALID_SCHEMA. 完整可读取且各跳状态正常的路径 SHALL 优先报告任务取消.

#### Scenario: 已取消任务同时到期
- **WHEN** 任务已取消, 活跃委托跨过到期秒
- **THEN** 到期前后均返回 TASK_CANCELLED. 仍保留失效祖先和读取失败的独立诊断.

### Requirement: 通用管理主体绑定

通用记录 SHALL 用组织标识和主体摘要标识管理者. 登记适配器按受信来源绑定组织和主体, 不接受应用声称的管理身份.

#### Scenario: 不同组织或不同证书

- **WHEN** Fabric 请求使用其他 MSP 或同一 MSP 的其他证书
- **THEN** 不获得原管理者权限, 通用记录不使用 MSP 和证书专用字段.
