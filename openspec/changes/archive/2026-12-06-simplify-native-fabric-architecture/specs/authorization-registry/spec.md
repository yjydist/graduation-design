# Spec Delta

## ADDED Requirements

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
登记链码 SHALL 通过一次性 `Initialize` 写入预置 T 根锚点与双模式根授权规则 (`RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY`), 禁止重复初始化; 仅允许 T 登记企业域, 签发/替换/撤销 `DomainAuthorityCredential` 及管理域状态; 域管理员仅可配置本域采购权威作用域 (`SetDomainAuthority`). 当域认证有效时, 验证无需在线访问 T.

#### Scenario: 重复初始化与非 T 越权域管理均被拒绝
- **WHEN** 链码已初始化后再次收到 `Initialize`, 或业务域成员尝试修改域认证资格
- **THEN** 链码分别返回 `STATE_CONFLICT` 与 `UNAUTHORIZED`

#### Scenario: T 离线不影响已认证域的正常访问
- **WHEN** T 服务离线且 A/B/C 域认证均处于有效期内
- **THEN** `VerifyChainState` 与 C 网关仍可正常核验跨域身份路径

### Requirement: 身份状态管理, 应用密钥轮换与双域关联
登记链码 SHALL 支持本域注册机构登记普通主体身份 (`did:web` 摘要, 公钥, `appKeyVersion=1`, 带盐账号承诺), 管理身份状态 (`ACTIVE`/`SUSPENDED`/`REVOKED`) 与递增密钥版本的 `RotateKey`, 并支持跨两域的对称 `IdentityLink` 提案与批准 (不转移采购权限, 任一端换钥后失效).

#### Scenario: 密钥轮换使旧凭证与旧委托自动失效
- **WHEN** 主体 B1 执行 `RotateKey` 将 `appKeyVersion` 从 1 升级为 2
- **THEN** 引用版本 1 身份凭证的旧委托调用 `VerifyChainState` 时返回 `KEY_VERSION_STALE`

#### Scenario: 双域对称审批生效与换钥失效
- **WHEN** A 域与 B 域注册机构先后提交并批准同一关联提案摘要
- **THEN** 关联状态转为 `ACTIVE`; 任一端换钥后关联查询不再有效

### Requirement: 任务委托路径约束, 动态控制与并发版本保护
登记链码 SHALL 校验任务规格摘要, 双模式根授权签发者资格, 子委托父子摘要链接, 期限包含关系与剩余深度递减; 限制撤销仅允许签发者, 受托者, 根签发者或资源所有者调用 (T 无采购撤销权), 暂停/恢复与原子改派 (`ReplaceGrant`) 仅允许原签发者调用, 并校验 `expectedRevision` 利用 Fabric MVCC 拦截并发覆盖.

#### Scenario: 跨路径拼接或期限扩张被链码拒绝
- **WHEN** 调用者提交 `parentDigest` 不匹配或 `exp` 晚于父委托的子委托
- **THEN** 链码拒绝写入并返回 `PATH_INVALID` 或 `DELEGATION_EXPANSION`

#### Scenario: 非授权角色撤销与并发版本冲突被拒绝
- **WHEN** T 尝试撤销采购委托, 或客户端使用过期的 `expectedRevision` 修改委托状态
- **THEN** 链码分别返回 `UNAUTHORIZED` 与 `STATE_CONFLICT`

### Requirement: 通道 X.509 身份校验与受控公开读取
登记链码 SHALL 通过 Fabric `cid` 校验每个调用者的通道 X.509 身份与 MSP 归属, 拒绝超长载荷输入; 公开只读入口 `Read` 仅开放公开登记前缀 (`root`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`).

#### Scenario: 非法键前缀读取被拒绝
- **WHEN** 调用者以不在白名单前缀内的键名调用 `Read`
- **THEN** 链码拒绝并返回 `INVALID_SCHEMA`

## REMOVED Requirements

### Requirement: 标识和路径约束
**Reason**: 合并并精简为原生链码路径与版本保护需求, 移除历史多模块细节.
**Migration**: 替换为 `任务委托路径约束, 动态控制与并发版本保护`.

### Requirement: 撤销权限与版本竞争
**Reason**: 合并入精简的委托动态控制与 `RegistryChanged` 事件发布需求.
**Migration**: 替换为 `任务委托路径约束, 动态控制与并发版本保护` 与 `原生链码变更事件发布与键历史审计`.

### Requirement: 管理提案的时间资格
**Reason**: 简化为常规提案有效期与父区间包含校验, 移除复杂时钟裕度计算与旧场景.
**Migration**: 替换为 `任务委托路径约束, 动态控制与并发版本保护`.

### Requirement: 管理交易确认与失败证据
**Reason**: 移除手写原始 Protobuf 提案日志, 202 异步操作轮询与租约恢复, 改用 `fabric-gateway` 同步 `SubmitTransaction`.
**Migration**: 通过 `internal/fabric` 直接同步提交并获取链码结果.

### Requirement: 域认证与根授权材料受控交付
**Reason**: 移除异步 Outbox 投递表与多阶段收件回执状态机.
**Migration**: 通过本地受控 HTTP 交付与链上摘要核验完成材料同步.

### Requirement: 双域身份关联提案与双域审批
**Reason**: 合并入精简的身份与双域关联需求.
**Migration**: 替换为 `身份状态管理, 应用密钥轮换与双域关联`.

### Requirement: 域资格续发, 收缩, 撤销与 T 离线可用性
**Reason**: 合并入固定信任根与域资格管理需求.
**Migration**: 替换为 `固定信任根, 域资格管理与 T 离线可用性`.

### Requirement: 普通身份状态管理, 密钥轮换与管理账户恢复
**Reason**: 移除无旧私钥双证明管理账户恢复复杂度, 保留核心身份状态机与 `RotateKey` 换钥.
**Migration**: 替换为 `身份状态管理, 应用密钥轮换与双域关联`.

### Requirement: 链码严格编码解析与受控读取边界
**Reason**: 移除手写严格重复键/大小写解析与编译期源码哈希注入, 保留通道 X.509 鉴权与公开读前缀校验.
**Migration**: 替换为 `通道 X.509 身份校验与受控公开读取`.

### Requirement: 固定根与可扩展声明式登记路径
**Reason**: 聚焦双模式 (`RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY`), 移除独立插件模式扩展机制.
**Migration**: 替换为 `固定信任根, 域资格管理与 T 离线可用性`.
