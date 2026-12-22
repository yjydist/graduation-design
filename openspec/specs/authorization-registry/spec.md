# authorization-registry Specification

## Purpose

登记合约以固定 T 根和 X.509 管理身份核对域, 主体, 凭证及委托. 资源方预授权与采购方域授权共享一次原子快照核验. Gateway 同步等待交易确认, 原生变更事件用于缓存失效, 单键历史支持按交易顺序审计.

## Requirements

### Requirement: 单次原子快照协同核验查询
登记链码 SHALL 提供只读查询 `VerifyChainState(leafGrantId, nowUnix)`, 在 Fabric Peer 单个 `TxSimulator` 事务快照内一次性读取并校验委托链 (`G2 -> G1 -> G0`), 关联任务, 参与主体身份, 凭证锚点, 所属域状态, 当前域认证与 T 根锚点. 全部状态, 有效期, 密钥版本与父子摘要一致时返回 `VerifiedChainSnapshot`, 否则立即返回精确拒绝码.

#### Scenario: 单次查询原子返回完整校验快照
- **WHEN** C 网关以有效叶子委托 ID 调用一次 `EvaluateTransaction("VerifyChainState", ...)`
- **THEN** 链码在同一世界状态快照内完成所有祖先委托, 任务, 身份与域认证核验并返回包含验签公钥与摘要的 `VerifiedChainSnapshot`

#### Scenario: 祖先委托失效在合约层即时拦截
- **WHEN** 父委托 `G1` 已撤销或暂停, `G2` 自身仍为 `ACTIVE`, C 网关调用 `VerifyChainState(G2, now)`
- **THEN** 链码返回拒绝码 `ANCESTOR_INACTIVE` 及失效祖先标识 `G1`

### Requirement: 原生链码变更事件发布与键历史审计
登记链码在执行影响有效性的状态变更 (域停用/认证替换或撤销, 身份暂停/撤销/换钥, 任务取消, 委托暂停/恢复/撤销/改派) 时, SHALL 调用原生 `stub.SetEvent("RegistryChanged", payload)` 发布事件; 同时 SHALL 封装原生 `stub.GetHistoryForKey` 提供单键历史审计查询.

#### Scenario: 委托撤销触发原生链码事件
- **WHEN** 有权调用者提交 `RevokeGrant(G1)` 并被 Fabric 确认提交为有效交易
- **THEN** 链码发出包含对象类型, 标识 `G1` 与新状态 `REVOKED` 的 `RegistryChanged` 事件

#### Scenario: 查询委托原生账本历史
- **WHEN** 审计方调用链码历史查询接口检查 `grant/G1`
- **THEN** 链码通过 `GetHistoryForKey` 返回按交易顺序排列的创建, 状态变更与撤销历史记录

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

### Requirement: 通道 X.509 身份校验与受控公开读取
登记链码 SHALL 通过 Fabric `cid` 校验每个调用者的通道 X.509 身份与 MSP 归属, 拒绝超长载荷输入; 公开只读入口 `Read` 仅开放公开登记前缀 (`root`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`).

#### Scenario: 非法键前缀读取被拒绝
- **WHEN** 调用者以不在白名单前缀内的键名调用 `Read`
- **THEN** 链码拒绝并返回 `INVALID_SCHEMA`

### Requirement: 登记键与管理操作完整性

链码 SHALL 仅允许根记录省略 ID, 拒绝唯一注册机构暂停自身, 保留账本读取失败的 STATE_UNAVAILABLE 语义. 历史记录 SHALL 按交易由旧到新排列.

#### Scenario: 无效写入
- **WHEN** 登记空 ID 的非根记录或唯一注册机构尝试暂停自身
- **THEN** 拒绝写入且原状态保持不变.

#### Scenario: 撤销期间读取失败
- **WHEN** 查询撤销资格所需的账本记录失败
- **THEN** 返回 STATE_UNAVAILABLE, 保留原委托.

#### Scenario: 同秒多次变更
- **WHEN** 创建, 暂停和恢复发生在同一秒内
- **THEN** 查询按提交先后返回这三条历史.

### Requirement: 可扩展的根授权规则
任务登记与路径核验 SHALL 同时要求模式已登记在根的许可集中且存在确定性签发规则. 采购签发使用同一规则选择根签发者.

#### Scenario: 未启用的模式
- **WHEN** 任务提交的模式未知或未获根许可
- **THEN** 拒绝登记及核验, 不回退到默认签发者

### Requirement: 登记与历史响应的编码预算
链码 SHALL 在任务登记时预留状态变更和分页空间, 在登记或替换委托时核对完整快照的编码大小. GetHistoryForKey SHALL 返回最多 256 KiB 的 entries 页, 首次读取最近一页, 按 before 交易 ID 向前续读, 各页内按提交先后排列.

#### Scenario: 历史跨越多页且存在同秒交易
- **WHEN** 用前一页返回的 before 继续读取同一键
- **THEN** 新读取的较早记录可依次前置, 不重不漏, 末页省略 before. 无效游标明确报错.

#### Scenario: 任务或委托单条合规但后续读写会超限
- **WHEN** 计入 JSON 转义后, 任务取消写回或新叶的整链快照超出对应预算
- **THEN** 登记或替换返回 INVALID_SCHEMA, 不写入候选对象, 不撤销原委托.

#### Scenario: 增加无关权威范围
- **WHEN** 同一域新增与当前任务无关的权威映射
- **THEN** 快照只保留本任务用到的权威映射, 单键读取仍返回完整域记录.

### Requirement: 原子改派不可扩大原授权

替代委托 SHALL 同时满足父委托约束与被替换委托的权限, 时间窗及剩余深度上限.

#### Scenario: 恢复旧额度

- **WHEN** 将已收缩的授权再次改派, 新额度超过当前额度但仍符合父级额度
- **THEN** 拒绝交易, 原委托仍按原期限生效.
