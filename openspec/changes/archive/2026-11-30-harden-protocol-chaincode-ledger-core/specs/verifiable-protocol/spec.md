# Spec Delta

## ADDED Requirements

### Requirement: 协议纯核共享线协议契约与规范错误语义

协议核 (`grad/protocol` 及零第三方依赖子包 `grad/protocol/registry`) SHALL 作为跨边界线协议 DTO 与规范常量 (角色, 实体类型, 状态, 模式与资源 URI) 的唯一事实源. 协议错误 SHALL 采用单层规范错误码表达, 禁止双层包装拼出重复文本; 证据包组装失败时 SHALL 保持入参不可变; 注册与恢复双证明 SHALL 共享统一签验原语与有效窗校验; 协议校验 SHALL 不硬编码特定业务域或实验名称.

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

## MODIFIED Requirements

### Requirement: 本地上下文固定与 did:web 解析

系统 SHALL 内置固定顺序的凭证 `@context` 数组及本地固定摘要的 VC v2 基础副本并经一次初始化缓存完成离线校验. 纯协议核 SHALL 仅依赖抽象 `DIDResolver` 接口与并发安全的归档解析契约, 不内置网络服务器, `TestCA` 或测试域名路由. `did:web` 解析适配 SHALL 通过受信 CA 校验 TLS, 主机名, `application/did+json` 与 `didDocumentDigest`, 仅提取登记 `appKeyId` 公钥并拒绝悬空 `authentication`/`assertionMethod` 引用.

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

### Requirement: 静态验签缓存与动态状态及披露范围隔离

协议验证器 SHALL 支持并发安全且容量有界的静态验签缓存, 键绑定 `(SHA256(rawMaterialBytes), alg, appKeyId, appKeyVersion)`, 达上限时确定性淘汰旧条目防止内存无界增长. 缓存命中 SHALL 仅跳过椭圆曲线签名计算, 不得跳过动态状态, 密钥版本, 域资格或声明范围核验; T 同钥收缩 `claimNames` 后, 隐藏未获准可选声明且含必需声明的出示 SHALL 通过, 披露已移除声明返回 `403 ISSUER_SCOPE_INVALID`, 且不推断未披露属性名.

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
