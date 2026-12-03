# Spec Delta

## ADDED Requirements

### Requirement: 域认证, 身份凭证与通用委托签名核验

系统 SHALL 使用 ES256 和登记的 `appKeyId` 签发并核验三类通用协议材料: T 签发的 `DomainAuthorityCredential` (`typ="vc+jwt"`), 域身份机构签发的 `EnterpriseIdentityCredential` (`typ="vc+sd-jwt"`), 以及签发者签发的通用 `Grant` (`typ="grad-delegation+jwt"`, 携带通用 `constraints` 映射而非采购字段). 域认证与委托链上锚定摘要为原始 compact JWS 的 SHA-256, 身份凭证锚定摘要覆盖 `issuer-signed compact JWT`.

#### Scenario: 签发并核验绑定当前部署的三类通用签名材料

- **WHEN** 基于当前部署的 `deploymentId` 和真实角色私钥签发域认证, 主体身份凭证及携带通用 `Constraints` 的多跳委托, 并将其锚定摘要登记上链
- **THEN** 链上登记的 `Certification`, `Credential` 和 `Grant` 摘要与链下签名材料计算的锚定摘要完全一致
- **AND** 验证端使用同一高度快照与解析出的签发者 `assertionMethod` 公钥验签通过, 正确还原披露的 `domain` 与 `role`

#### Scenario: 拒绝披露不匹配, 锚定摘要失配或越界签发

- **WHEN** SD-JWT 缺失必需的 `domain`/`role` 披露, 包含重复或未被引用的披露, 篡改任一披露盐或声明值, 改变 compact JWS 字节导致与链上摘要不符, 或引用非当前有效版本与越界声明范围
- **THEN** 签名或锚点核验拒绝该材料, 不产生有效身份或委托结论

## MODIFIED Requirements

### Requirement: 规范编码与静态向量复算

协议实现 SHALL 严格解析 UTF-8 JSON, 拒绝重复键, 未知字段 (含已移除的 `schemaVersion`), 超安全整数与超 256 KiB 输入, 按 RFC 8785 JCS 计算 SHA-256 摘要, 按固定规则校验 P-256 公钥与 43 字符无填充 base64url `nonce`, 移除 `grad-auth-v1` / `-v1` 等冗余版本标识与采购资源硬编码, 仅接受合法规范资源 URI 并复算最新静态向量.

#### Scenario: 复算静态编码与签名测试向量

- **WHEN** 对编码契约中的 DID 文档, 连续 32 字节 `nonce`, 通用规范化 `taskSpec`, 通用 `AccessRequest` (携带业务 `payload`) 及部署绑定管理双证明运行复算
- **THEN** 计算出的 `didDocumentDigest`, `appPublicKey`, JWK 指纹, 43 字符 `nonce`, `taskSpecDigest`, `requestHash`, `deploymentId`, `challengeSha256` 及双证明验签结果与发布向量逐字一致
- **AND** 修改挑战中的 `deploymentId` 或 `nonce` 后, 管理证明与应用证明验证均失败

#### Scenario: 拒绝非规范 JSON 与非法挑战 nonce

- **WHEN** 输入包含重复 JSON 键, 未知字段 (含历史废弃的 `schemaVersion`), 重复集合元素, 带 `=` 填充的 `nonce`, 非 base64url 字符, 或重编码不相等的 43 字符末位变形 (如末字符 `8` 改为 `9`)
- **THEN** 解析器直接返回规范 schema 校验错误码, 不自动修正或宽松接受非规范字节

#### Scenario: 拒绝历史资源短别名

- **WHEN** 访问请求使用空资源, 通配符或历史资源短别名 (如 `"quotes"` 或 `"urn:grad:resource:quotes"`) 而非合法规范资源 URI
- **THEN** 请求校验直接返回规范 schema 校验错误码, 不接受历史别名

### Requirement: 访问证据包与持有者绑定核验

访问出示 SHALL 组装包含通用 `request` (`resource`, `action`, `idempotencyKey`, `payload`), 规范化 `taskSpec` JSON, `challengeId`, `leafPresentation`, `ancestorCredentials`, `grants` 和 `trustPaths` 的 `AccessEvidencePackage`. 叶子持有者 SHALL 用当前 `authentication` 密钥签发 `KB-JWT`, 验证端 SHALL 在同一固定高度快照上核对信任路径, 授权模式规则, 逐跳单调收缩 `Constraints`, `taskSpecDigest` 与持有者绑定.

#### Scenario: 在固定高度快照上核验完整访问出示

- **WHEN** 持有者基于当前部署的已登记夹具, 有效挑战 `nonce` 和固定高度快照构造通用 `AccessEvidencePackage` 与 `KB-JWT`
- **THEN** 验证端复算的 `requestHash`, `chainHash`, `evidenceHash` 和 `sd_hash` 与 `KB-JWT` 完全一致, T 根, 域认证, 祖先与叶子凭证, 任务摘要及委托链在同一快照高度上全部核验通过

#### Scenario: 在固定高度快照上核验 RP 与 BM 两级委托访问出示

- **WHEN** 采购示范应用叶子主体 `B1` 分别在 `RESOURCE_PREAUTH` (采购 RP) 与 `DOMAIN_AUTHORITY` (采购 BM) 模式下, 基于携带通用 `Constraints` (`amountMinor: max 100000`, 剩余深度 `2 -> 1 -> 0`) 的多跳委托链构造 `AccessEvidencePackage` 与 `KB-JWT`
- **THEN** 验证端复算的绑定摘要与 `KB-JWT` 完全一致, T 根, 三域认证, 对应模式根签发者, 祖先/叶子凭证, 任务摘要及委托链在同一快照高度上全部核验通过

#### Scenario: 拒绝越权收缩, 兄弟拼接, 模式混用或非法根签发者

- **WHEN** 请求分别提交子授权 `Constraints`/动作/资源/期限扩张或深度未递减的委托链, 拼接兄弟分支凭证, 混用不同授权模式, 或使用不符合目标模式规则的身份签发 `G0`
- **THEN** 验证端确定性返回 `DELEGATION_EXPANSION`, `PATH_INVALID`, `AUTHORIZATION_MODE_MISMATCH` 或 `ROOT_AUTHORITY_INVALID` 并拒绝整次出示

#### Scenario: 篡改证据包或绑定摘要任一字段必被拒绝

- **WHEN** 分别篡改 `request` 载荷, `taskSpec`, `challengeId`, `nonce`, `leafPresentation` 披露或签名, `ancestorCredentials` 顺序或内容, `grants` 字节, `trustPaths` 认证字节, 或跨部署复用旧证据包
- **THEN** 每次篡改均被签名校验, 摘要绑定或链上锚点比对确定性拒绝

### Requirement: 协议纯核共享线协议契约与规范错误语义

协议核 (`grad/protocol` 及零第三方依赖子包 `grad/protocol/registry`) SHALL 作为跨边界通用框架线协议 DTO (挑战, 通用执行请求/响应, 通用核账回执) 与规范常量的唯一事实源, 不含采购 DTO 与冗余 `-v1` 后缀. 协议错误采用单层规范错误码, 证据包组装失败保持入参不可变, 注册与恢复双证明共享统一签验原语与有效窗校验.

#### Scenario: 跨层共享唯一线协议与规范常量定义

- **WHEN** 框架网关, 钱包, 持久化层或链码编解码挑战, 通用执行结果, 通用核账回执或校验角色与实体类型
- **THEN** 各层直接引用 `grad/protocol` 或 `grad/protocol/registry` 中的唯一通用类型与常量定义, 不含采购业务 DTO 或冗余版本字段
- **AND** `grad/protocol/registry` 的传递依赖保持 100% Go 标准库, 无任何第三方库引入

#### Scenario: 组装失败不污染入参且错误文案无重复包装

- **WHEN** `AccessEvidencePackage` 组装因绑定计算或 `KB-JWT` 签名失败而中止, 或委托链与证据包校验命中任一规范拒绝码
- **THEN** 调用方传入的原始请求与切片保持未修改状态且不含中间占位值
- **AND** 返回错误通过 `CodeOf`/`HasCode` 可确定性判定规范错误码, 错误文本不出现重复拼接

#### Scenario: 注册与恢复双证明遵守一致的时间窗与密码学核验

- **WHEN** 分别核验身份注册双证明 (`purpose="identity-registration"`) 与管理账户恢复双证明 (`purpose="identity-recovery"`), 且注入 `ExpiresAt <= IssuedAt`, 超出最大窗口期限, 错误证书指纹或非法 P-256 签名
- **THEN** 两类双证明复用同一基础验证规则并确定性拒绝所有非法输入

## REMOVED Requirements

### Requirement: 域认证, 身份凭证与采购委托签名核验

**Reason**: 原需求名称与约束将采购委托字段硬编码于纯协议核中, 与框架业务无关目标冲突.
**Migration**: 迁移至新增的 `域认证, 身份凭证与通用委托签名核验` 需求及 `extensible-agent-framework` 中的通用 `Constraints` 约束算子规范.
