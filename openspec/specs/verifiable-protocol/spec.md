# verifiable-protocol Specification

## Purpose

为跨域身份认证与采购委托提供确定性的字节编码, 本地固定的 W3C VC v2 上下文, 基于受信 CA 的 `did:web` 解析, 以及 ES256 域认证, SD-JWT 身份凭证, 委托 JWS 与 `KB-JWT` 访问证据包的生成, 固定高度锚点比对和篡改拒绝.

## Requirements

### Requirement: 规范编码与静态向量复算

协议实现 SHALL 使用 `grad-auth-v1` 严格解析 UTF-8 JSON, 拒绝重复键, 未知业务字段, 超过 `2^53-1` 的整数, 非法集合及超过 256 KiB 的输入, 并按 RFC 8785 JCS 计算 SHA-256 小写 hex 摘要. 系统 SHALL 按固定规则转换 65 字节 P-256 非压缩公钥与 JWK 坐标, 按 RFC 7638 计算公钥指纹, 并强制挑战 `nonce` 为严格解码 32 字节且重编码逐字相等的 43 字符无填充 base64url 字符串. 协议与登记域模型 SHALL 共享唯一一份规范错误码表与对象结构定义, 访问请求 `resource` 字段 SHALL 仅接受规范资源 URI (`urn:grad:resource:C:quotes` 与 `urn:grad:resource:C:orders`), 不再接受历史短别名. 实现 SHALL 精确复算同步更新后的 DID/JWK, `nonce`, `taskSpecDigest`, 订单/询价 `requestHash` 及管理双证明向量.

#### Scenario: 复算静态编码与签名测试向量

- **WHEN** 对编码契约中的 DID 文档, 连续 32 字节 `nonce`, `taskSpec`, 使用规范资源 URI 的 800 元与 1200 元订单请求, 询价请求及部署绑定管理双证明运行复算
- **THEN** 计算出的 `didDocumentDigest`, `appPublicKey`, JWK 指纹, 43 字符 `nonce`, `taskSpecDigest`, 三个 `requestHash`, `deploymentId`, `challengeSha256` 及双证明验签结果与发布向量逐字一致
- **AND** 修改挑战中的 `deploymentId` 或 `nonce` 后, 管理证明与应用证明验证均失败

#### Scenario: 拒绝非规范 JSON 与非法挑战 nonce

- **WHEN** 输入包含重复 JSON 键, 未知字段, 重复集合元素, 带 `=` 填充的 `nonce`, 非 base64url 字符, 或重编码不相等的 43 字符末位变形 (如末字符 `8` 改为 `9`)
- **THEN** 解析器直接返回规范 schema 校验错误码, 不自动修正或宽松接受非规范字节

#### Scenario: 拒绝历史资源短别名

- **WHEN** 访问请求使用历史资源短别名 (如 `"quotes"` 或 `"urn:grad:resource:quotes"`) 而非规范资源 URI
- **THEN** 请求校验直接返回规范 schema 校验错误码, 不接受历史别名

### Requirement: 本地上下文固定与 did:web 解析

系统 SHALL 内置固定顺序的凭证 `@context` 数组 `["https://www.w3.org/ns/credentials/v2", {"@vocab": "https://grad-auth.example.test/vocab#"}]` 与固定 SHA-256 摘要的本地 VC v2 基础副本, 初始化时缓存离线校验结果. 纯协议核 SHALL 仅依赖抽象 `DIDResolver` 接口与并发安全的归档解析契约, 不内置网络服务器, `TestCA` 或测试域名路由. `did:web` 解析适配 SHALL 通过受信 CA 校验 TLS 和主机名, 要求 `application/did+json`, 按 JCS 复算并核对 `didDocumentDigest`. 解析适配 SHALL 仅提取登记 `appKeyId` 的 P-256 `publicKeyJwk`, 核验密钥用途并拒绝悬空 `authentication`/`assertionMethod` 引用. T 根 DID 文档 SHALL 从预置本地副本加载并核对摘要, 支持同规则在线核验.

#### Scenario: 通过测试 CA 解析并核验 did:web 文档

- **WHEN** 解析器使用预置受信 CA 访问受控 `did:web` HTTPS 主机获取主体 DID 文档, 或加载预置 T 根 DID 文档副本
- **THEN** TLS 证书链与主机名校验通过, 文档 JCS 摘要与链上 `RootRecord` 或 `IdentityRecord` 的 `didDocumentDigest` 一致
- **AND** 解析出的 `appKeyId`, `controller`, P-256 公钥坐标及方法用途与链上登记的 `appPublicKey` 和 `appKeyVersion` 完全匹配

#### Scenario: 拒绝不可信 TLS, 篡改文档或非法凭证上下文

- **WHEN** `did:web` 端点使用非受信 CA 证书, 主机名不匹配, 明文 HTTP, 篡改后的 DID JSON, 缺失或指向不存在 `verificationMethod` 的悬空密钥用途引用, 非 `did:web:` 主体标识, 或凭证携带不相等的 `@context` 及被篡改的本地基础上下文副本
- **THEN** 验证立即失败并返回对应错误码, 不跟随外部密钥引用且不发起外部网络下载

#### Scenario: 纯协议校验器通过抽象接口运行且归档解析并发安全

- **WHEN** 验证端注入自定义 `DIDResolver` (含空归档映射或并发读写的预置解析器) 执行证据包核验
- **THEN** 验证流程不发生 nil 指针崩溃或并发 map 竞争, 缺文档时返回规范 `DID_DOCUMENT_MISMATCH` 或解析错误码

### Requirement: 域认证, 身份凭证与采购委托签名核验

系统 SHALL 使用 ES256 和登记的 `appKeyId` 签发并核验三类协议材料: T 签发的 `DomainAuthorityCredential` (`typ="vc+jwt"`), IA/IB/IC 签发的 `EnterpriseIdentityCredential` (`typ="vc+sd-jwt"`, `domain` 与 `role` 作为 `credentialSubject` 内独立带盐披露), 以及签发者签发的 `Grant` (`typ="grad-delegation+jwt"`). 域认证与委托的链上锚定摘要 SHALL 为原始 compact JWS 的 `SHA256(ASCII(compactJws))`; SD-JWT 身份凭证的链上锚定摘要 SHALL 仅覆盖不含披露与 `KB-JWT` 的 `issuer-signed compact JWT`. 验证端 SHALL 对照同一高度快照核对签发者资格, 主体归属, 密钥版本, 有效区间, `deploymentId`, `cnf.jwk` 指纹及父子委托关系.

#### Scenario: 签发并核验绑定当前部署的三类签名材料

- **WHEN** 基于当前 Fabric 部署的 `deploymentId` 和真实角色私钥签发 A/B/C 域认证, U/A1/B1/C 身份凭证及 RP `G0`/`G1` 委托, 并将其锚定摘要登记上链
- **THEN** 链上登记的 `Certification`, `Credential` 和 `Grant` 摘要与链下签名材料计算的锚定摘要完全一致
- **AND** 验证端使用同一高度快照与解析出的签发者 `assertionMethod` 公钥验签通过, 正确还原披露的 `domain` 与 `role`

#### Scenario: 拒绝披露不匹配, 锚定摘要失配或越界签发

- **WHEN** SD-JWT 缺失必需的 `domain`/`role` 披露, 包含重复或未被引用的披露, 篡改任一披露盐或声明值, 改变 compact JWS 字节导致与链上摘要不符, 或引用非当前有效版本与越界声明范围
- **THEN** 签名或锚点核验拒绝该材料, 不产生有效身份或委托结论

### Requirement: 访问证据包与持有者绑定核验

访问出示 SHALL 组装包含 `request`, `taskSpec`, `challengeId`, `leafPresentation`, `ancestorCredentials`, `grants` 和 `trustPaths` 的 `AccessEvidencePackage`. 叶子持有者 SHALL 使用当前 `authentication` 密钥签发 `KB-JWT` (`typ="kb+jwt"`), 绑定受众 `aud`, 原样挑战 `nonce`, 签发时间 `iat`, `leafPrefix` 的无填充 base64url `sd_hash`, 以及 `urn:grad:binding` 中的 `{challengeId, requestHash, chainHash, evidenceHash}`. 验证端 SHALL 在同一固定高度快照上核对从 T 根到三域认证与本域主体凭证的完整信任路径, `RESOURCE_PREAUTHORIZED` (`C` 根) 或 `BUYER_MANDATE` (`A` 域当前有效 `PA` 根) 的根权源资格, 从 `G0 -> G1 -> G2` 逐跳不扩张且连续的委托链, `taskSpecDigest` 和持有者绑定, 任一字段, 模式或字节被篡改时 SHALL 拒绝出示.

#### Scenario: 在固定高度快照上核验完整访问出示

- **WHEN** 持有者基于当前部署的已登记夹具, 有效挑战 `nonce` 和固定高度快照构造 `AccessEvidencePackage` 与 `KB-JWT`
- **THEN** 验证端复算的 `requestHash`, `chainHash`, `evidenceHash` 和 `sd_hash` 与 `KB-JWT` 完全一致, T 根, 域认证, 祖先与叶子凭证, 任务及委托链在同一快照高度上全部核验通过

#### Scenario: 在固定高度快照上核验 RP 与 BM 两级委托访问出示

- **WHEN** 叶子主体 `B1` 基于当前部署的已登记夹具, 有效挑战 `nonce`, 去重后的 A/B/C 三域 `trustPaths`, 祖先最小出示以及逐跳收缩的 `G0 -> G1 -> G2` (`500000 -> 500000 -> 100000`, 剩余深度 `2 -> 1 -> 0`) 分别构造 RP 与 BM 两种模式的 `AccessEvidencePackage` 与 `KB-JWT`
- **THEN** 验证端复算的 `requestHash`, `chainHash`, `evidenceHash` 和 `sd_hash` 与 `KB-JWT` 完全一致, T 根, 三域认证, `PA`/`C` 根服务与祖先/叶子凭证, 任务及三级委托链在同一快照高度上全部核验通过

#### Scenario: 拒绝越权收缩, 兄弟拼接, 模式混用或非法根签发者

- **WHEN** 请求分别提交子授权额度/动作/期限扩张或深度未递减的委托链, 拼接兄弟分支凭证, 混用 `RESOURCE_PREAUTHORIZED` 与 `BUYER_MANDATE` 模式, 或使用无采购根资格的身份 (如 `IA`, 非当前 `PA` 或在 RP 下使用 `PA`) 签发 `G0`
- **THEN** 验证端确定性返回 `DELEGATION_EXPANSION`, `PATH_INVALID`, `AUTHORIZATION_MODE_MISMATCH` 或 `ROOT_AUTHORITY_INVALID` 并拒绝整次出示

#### Scenario: 篡改证据包或绑定摘要任一字段必被拒绝

- **WHEN** 分别篡改 `request` 字段, `taskSpec`, `challengeId`, `nonce`, `leafPresentation` 披露或签名, `ancestorCredentials` 顺序或内容, `grants` 字节, `trustPaths` 认证字节, 或跨部署复用旧证据包
- **THEN** 每次篡改均被签名校验, 摘要绑定或链上锚点比对确定性拒绝

### Requirement: 静态验签缓存与动态状态及披露范围隔离

协议验证器 SHALL 支持并发安全且容量有界的静态验签缓存, 键绑定 `(SHA256(rawMaterialBytes), alg, appKeyId, appKeyVersion)`, 达上限时确定性淘汰旧条目防止内存无界增长. 缓存命中 SHALL 仅跳过椭圆曲线签名计算, 不得跳过动态状态, 密钥版本, 域资格或声明范围核验. T 同钥收缩 `claimNames` 后, 隐藏未获准可选声明且含必需声明的出示 SHALL 通过, 披露已移除声明返回 `403 ISSUER_SCOPE_INVALID`, 且不推断未披露属性名.

缓存 SHALL 禁止保存动态校验结论.

#### Scenario: 命中静态验签缓存但密钥已轮换时返回 KEY_VERSION_STALE

- **WHEN** `B1` 凭证在密钥版本 `1` 下已完成一次静态验签缓存填充, 随后 `B1` 在链上轮换应用密钥 (`appKeyVersion` 升至 `2`) 或 `IB` 换钥但请求仍携带旧版本材料触发静态缓存
- **THEN** 启用静态验签缓存的验证端在固定高度采用新块后命中旧材料摘要仍确定性返回 `403 KEY_VERSION_STALE` 或 `403 DOMAIN_CERTIFICATION_INVALID`, 绝不沿用缓存绕过状态或密钥版本检查
- **AND** 更换为匹配新密钥版本与重签材料后验证通过并记录缓存命中与未命中统计
- **AND** 每次请求仍必须在当前固定高度快照 `h` 上核对目标主体与签发者的 `Identity.Status == ACTIVE`, `Identity.KeyVersion == cachedKeyVersion` (不匹配返回 `403 KEY_VERSION_STALE`), `Domain.CurrentCertificationID` 以及有效区间

#### Scenario: 静态验签缓存达到容量上限时有界淘汰

- **WHEN** 持续向静态验签缓存写入超过配置上限的不同合法签名条目
- **THEN** 缓存占用条目数始终不超过容量上限, 被淘汰条目在后续访问时重新执行真实 ECDSA 验签并保持统计准确

#### Scenario: T 同钥收缩声明范围后隐藏与披露属性的边界判定

- **WHEN** 原 `B1` SD-JWT 凭证合法包含合成属性 `department` 与必需声明 `domain`/`role`, 随后 T 同钥续发域认证仅移除 `department` 声明资格, 保持原凭证, `G2` 与 `Q800` 不变, 并分别以隐藏 `department`, 披露 `department` 和省略 `role` 提交访问
- **THEN** 携当前域认证重签 `KB-JWT` 且仅披露 `domain`/`role` 的隐藏出示核验通过, 披露 `department` 时返回 `403 ISSUER_SCOPE_INVALID`, 省略必需声明 `role` 时返回 `400 INVALID_DISCLOSURE` 或 `INVALID_SCHEMA`
- **AND** 隐藏 `department` 通过核验时未披露摘要不推断属性名, 且策略输入中不包含未披露声明名

### Requirement: 协议纯核共享线协议契约与规范错误语义

协议核 (`grad/protocol` 及零第三方依赖子包 `grad/protocol/registry`) SHALL 作为跨边界线协议 DTO 与规范常量 (角色, 实体类型, 状态, 模式与资源 URI) 的唯一事实源. 协议错误 SHALL 采用单层规范错误码表达, 禁止双层包装拼出重复文本. 证据包组装失败时 SHALL 保持入参不可变. 注册与恢复双证明 SHALL 共享统一签验原语与有效窗校验. 协议校验 SHALL 不硬编码特定业务域或实验名称.

#### Scenario: 跨层共享唯一线协议与规范常量定义

- **WHEN** 网关, 钱包, 持久化层或链码编解码挑战, 执行结果, 核账回执或校验角色与实体类型
- **THEN** 各层直接引用 `grad/protocol` 或 `grad/protocol/registry` 中的唯一类型与常量定义, 不维护多份同构结构体或私有字符串白名单
- **AND** `grad/protocol/registry` 的传递依赖保持 100% Go 标准库, 无任何第三方库引入

#### Scenario: 组装失败不污染入参且错误文案无重复包装

- **WHEN** `AccessEvidencePackage` 组装因绑定计算或 `KB-JWT` 签名失败而中止, 或委托链与证据包校验命中任一规范拒绝码
- **THEN** 调用方传入的原始请求与切片保持未修改状态且不含 `"pending-kb"` 等中间占位值
- **AND** 返回错误通过 `CodeOf`/`HasCode` 可确定性判定规范错误码, 错误文本不出现同一消息被重复拼接两遍的格式

#### Scenario: 注册与恢复双证明遵守一致的时间窗与密码学核验

- **WHEN** 分别核验身份注册双证明与管理账户恢复双证明, 且注入 `ExpiresAt <= IssuedAt`, 超出最大窗口期限, 错误证书指纹或非法 P-256 签名
- **THEN** 两类双证明复用同一基础验证规则并确定性拒绝所有非法输入, 不因复制实现导致 TTL 检查或错误语义分叉
