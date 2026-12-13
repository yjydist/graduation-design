## MODIFIED Requirements

### Requirement: 固定信任根, 域资格管理与 T 离线可用性
登记链码 SHALL 通过一次性 `Initialize` 写入预置信任根锚点与双模式根授权规则 (`RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY`), 禁止重复初始化. 链码 SHALL 保持域拓扑通用性, 不硬编码 `A`/`B`/`C` 域名称或固定 MSP 映射, 允许信任根按配置登记任意合法域 ID 与其 MSP/管理员/注册机构/签发机构身份, 签发/替换/撤销 `DomainAuthorityCredential` 及管理域状态; 域管理员仅可在域处于 `ACTIVE` 状态时配置本域权威作用域 (`SetDomainAuthority`). 当域认证有效时, 验证无需在线访问信任根.

#### Scenario: 原子登记域及初始注册机构
- **WHEN** 信任根提交域和初始注册机构身份
- **THEN** 合约 SHALL 校验管理证书绑定, 命名空间与唯一性. 全部通过后在同一交易写入两条活跃记录, 任一校验失败则均不登记. 后续身份登记要求域和注册机构主体均活跃.

#### Scenario: 重复初始化与非 T 越权域管理均被拒绝
- **WHEN** 链码已初始化后再次收到 `Initialize`, 或业务域成员尝试修改域认证资格, 或已停用域的管理员尝试修改 `Domain.Authorities`
- **THEN** 链码分别返回 `STATE_CONFLICT`, `UNAUTHORIZED` 或 `DOMAIN_INACTIVE`

#### Scenario: T 离线不影响已认证域的正常访问
- **WHEN** T 服务离线且已按配置登记的业务域认证均处于有效期内
- **THEN** `VerifyChainState` 与资源准入网关仍可正常核验跨域身份路径

#### Scenario: 任意命名企业域均可按配置登记并离线验证
- **WHEN** 信任根使用自定义域 ID 与对应 MSP 登记企业域并签发有效认证, 随后信任根离线
- **THEN** 链码接受登记并在信任根离线期间继续通过 `VerifyChainState` 正常核验该域身份路径

### Requirement: 身份状态管理, 应用密钥轮换与双域关联
登记链码 SHALL 支持本域注册机构在域处于 `ACTIVE` 状态时登记普通主体身份 (`did:web` 摘要, 公钥, `appKeyVersion=1`, 带盐账号承诺), 且强制校验 `identity.DID` 属于该域 `domain.DID` 命名空间且不与信任根 DID 冲突. 链码 SHALL 支持管理身份状态 (`ACTIVE`/`SUSPENDED`/`REVOKED`) 与仅限活跃域内执行的 `RotateKey`, 并支持跨两域的对称 `IdentityLink` 提案, 批准与显式撤销 (`RevokeIdentityLink`). 提案, 批准与读取 `IdentityLink` 时 SHALL 校验两端主体活跃且所属域认证有效未过期.

#### Scenario: 密钥轮换使旧凭证与旧委托自动失效
- **WHEN** 主体 B1 在所属活跃域内执行 `RotateKey` 将 `appKeyVersion` 从 1 升级为 2
- **THEN** 引用版本 1 身份凭证的旧委托调用 `VerifyChainState` 时返回 `KEY_VERSION_STALE`

#### Scenario: 双域对称审批生效与换钥失效
- **WHEN** 两域注册机构先后提交并批准同一关联提案摘要, 随后任一端换钥, 撤销或域认证失效
- **THEN** 关联在批准后转为 `ACTIVE`; 一旦发生换钥, `RevokeIdentityLink` 或域认证失效, 关联读取不再有效并返回明确失效态

#### Scenario: 跨命名空间抢注他域 DID 被链码拒绝
- **WHEN** A 域注册机构尝试提交 `identity.Domain = "A"` 但 `identity.DID` 指向 B 域或根 DID 命名空间的身份登记
- **THEN** 链码拒绝写入并返回 `UNAUTHORIZED` 或 `INVALID_SCHEMA`

### Requirement: 任务委托路径约束, 动态控制与并发版本保护
登记链码 SHALL 校验任务规格摘要, 双模式根授权签发者资格, 子委托父子摘要链接, 禁止自委托, 期限包含关系与剩余深度递减; 限制撤销仅允许活跃状态的签发者, 受托者, 根签发者或当前资源域授权的资源所有者调用 (信任根无业务委托撤销权), 暂停/恢复与原子改派 (`ReplaceGrant`) 仅允许活跃状态且所属域活跃的原签发者调用, 并校验 `expectedRevision` 利用 Fabric MVCC 拦截并发覆盖.

#### Scenario: 跨路径拼接或期限扩张被链码拒绝
- **WHEN** 调用者提交 `parentDigest` 不匹配, `issuer == subject` 或 `exp` 晚于父委托的子委托
- **THEN** 链码拒绝写入并返回 `PATH_INVALID`, `INVALID_SCHEMA` 或 `DELEGATION_EXPANSION`

#### Scenario: 非授权角色撤销与并发版本冲突被拒绝
- **WHEN** 已被撤销的签发者尝试调用 `ResumeGrant`, 或 T 尝试撤销业务委托, 或客户端使用过期的 `expectedRevision` 修改委托状态
- **THEN** 链码分别拒绝并返回主体/域非活跃错误, `UNAUTHORIZED` 与 `STATE_CONFLICT`

#### Scenario: 更换资源所有者后新权威可撤销旧任务委托
- **WHEN** 资源域通过 `SetDomainAuthority` 更换资源所有者, 新资源所有者对原任务关联委托调用 `RevokeGrant`
- **THEN** 链码校验其当前权威身份通过并撤销该委托
