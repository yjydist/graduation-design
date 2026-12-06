# verifiable-protocol Specification

## Purpose

为跨域身份认证与采购委托提供确定性的字节编码, 本地固定的 W3C VC v2 上下文, 基于受信 CA 的 `did:web` 解析, 以及 ES256 域认证, SD-JWT 身份凭证, 委托 JWS 与 `KB-JWT` 访问证据包的生成, 固定高度锚点比对和篡改拒绝.

## Requirements

### Requirement: 精简规范编码, 账号承诺与挑战 nonce
协议核 SHALL 提供确定性规范 JSON 摘要 (SHA-256 小写 hex), 256 KiB 请求体上限, P-256/ES256 公私钥编码, 32 字节无填充 base64url 随机挑战 `nonce` 校验以及带盐账号承诺 (`SHA256(domainId, localAccountId, salt)`), 保持原账号与盐值不出域.

#### Scenario: 带盐账号承诺确定性与非法 nonce 拒绝
- **WHEN** 域内注册计算账号承诺或服务端校验挑战 `nonce`
- **THEN** 相同输入生成一致摘要, 非法编码或长度不符的 `nonce` 返回 `INVALID_SCHEMA`

### Requirement: 固定凭证上下文与 did:web 摘要解析
协议核 SHALL 内置固定 W3C VC v2 `@context` 并仅依赖抽象 `DIDResolver` 接口, 不耦合具体 HTTP/TLS 传输. 验证端 SHALL 核对 DID 文档规范摘要与链上 `didDocumentDigest` 一致, 提取登记 `appKeyId` 的 P-256 公钥并检查 `authentication`/`assertionMethod` 用途; T 根 DID 文档 SHALL 从预置本地副本加载并核对摘要.

#### Scenario: DID 文档摘要不匹配或密钥用途非法被拒绝
- **WHEN** 解析到的 DID 文档与链上 `didDocumentDigest` 不一致或密钥不具备所需用途
- **THEN** 协议核拒绝验证并返回 `DID_DOCUMENT_MISMATCH` 或 `DID_KEY_PURPOSE_INVALID`

### Requirement: 三类核心协议材料签发与验签
协议核 SHALL 使用 ES256 签发并核验三类协议材料: T 签发的 `DomainAuthorityCredential` (`typ="vc+jwt"`), 域身份机构签发的 `EnterpriseIdentityCredential` (`typ="vc+sd-jwt"` 按需披露) 与签发者签发的 `Grant` (`typ="grad-delegation+jwt"`). 身份凭证链上锚定摘要仅覆盖 `issuer-signed compact JWT`, 不包含可变披露与 `KB-JWT`.

#### Scenario: 同一身份凭证不同披露共享链上锚点
- **WHEN** 持有者对同一份已登记身份凭证选择不同可选属性生成两次 SD-JWT 出示
- **THEN** 两次出示均匹配同一链上凭证摘要并通过验签

### Requirement: 证据包逐跳单调收缩与持有者绑定核验
协议核 SHALL 验证包含请求, 任务规格, `challengeId`, 叶子 SD-JWT (`KB-JWT`), 祖先凭证, 委托链与域认证的访问证据包, 校验 `KB-JWT` 对 `nonce`, `aud`, `requestHash` 与 `chainHash` 的持有者绑定, 并验证委托逐跳单调收缩 (`resources`/`actions`/`audiences` 子集, 通用 `constraints` 的 `max`/`min`/`in`/`eq` 单调收紧, 时间窗口收缩与剩余深度递减).

#### Scenario: 委托逐跳收缩通过与权限扩张拒绝
- **WHEN** `G2` 满足相对 `G1` 的全部单调收缩条件且 `KB-JWT` 有效
- **THEN** 协议核判定通过; 若 `G2` 扩大金额上限, 动作集合或有效时间窗口, 返回 `DELEGATION_EXPANSION`

### Requirement: 有界静态验签缓存与披露范围隔离
协议核 SHALL 提供并发安全且容量有界的静态验签缓存, 键绑定材料摘要, 算法, `appKeyId` 与密钥版本. 缓存命中 SHALL 仅跳过椭圆曲线签名计算, 不得跳过链上动态状态, 密钥版本或实际披露声明范围检查; 域资格收缩后, 隐藏已移除可选属性的出示通过, 披露该属性返回 `ISSUER_SCOPE_INVALID`.

#### Scenario: 域资格收缩后隐藏与披露判定隔离
- **WHEN** T 在同密钥下从域资格移除可选属性 `department`
- **THEN** 仅披露 `domain` 与 `role` 的出示验证通过, 披露 `department` 的出示返回 `ISSUER_SCOPE_INVALID`

### Requirement: 单模块纯协议核与精简规范错误码
纯协议包 (`internal/protocol`) SHALL 零外部机制依赖 (禁止导入 Fabric, SQLite, HTTP, OPA 或 MCP 包), 统一定义线协议结构与约 15 个清晰规范领域错误码, 供链码, 网关, 钱包与实验共享.

#### Scenario: 纯协议包独立编译与错误语义一致
- **WHEN** 单独执行 `go test ./internal/protocol/...`
- **THEN** 零外部驱动依赖即可通过全部测试, 跨组件共享同一套规范错误码
