# Spec Delta

## ADDED Requirements

### Requirement: 固定根与可扩展声明式登记路径

登记系统 SHALL 以通道成员共同批准的清单执行一次受限初始化, 固定 `RootRecord`, `instanceId`, 初始声明式 `AuthModeRule` 列表与任务创建资格, 且链码中严禁硬编码 `"C"` 域或采购专用字段. 系统 SHALL 按 MSPID 与 X.509 客户端证书指纹匹配角色, 支持 T 引导任意参与域与域身份机构, 本域管理员配置通用多作用域 `DomainAuthority` (`SetDomainAuthority`), 双证明注册 `USER`/`AGENT`/`SERVICE` 主体与凭证锚, 创建通用任务以及按对应 `AuthModeRule` 校验根授权 `G0` 与多跳子委托.

#### Scenario: 受限初始化与声明式模式规则登记

- **WHEN** 普通通道客户端抢先初始化, 或受信初始化方提交偏离批准清单的根或非法 `AuthModeRule`
- **THEN** 提案被拒绝, 根记录不被占用; 合法初始化为 VALID 后不可篡改, 已注册的 `RESOURCE_PREAUTH`, `DOMAIN_AUTHORITY` 等模式规则可供查询

#### Scenario: 初始化提案中断后续跑与根已提交后恢复清单

- **WHEN** 首次初始化提案背书前中断被明确拒绝, 或初始化原交易已有效提交但在写出部署清单前中断
- **THEN** 拒绝场景保留原操作记录与 txID, 仅在显式请求且根仍为空时允许新键重试; 已提交场景核对可信 Peer 原交易及根记录恢复部署清单

#### Scenario: 按通用角色与模式规则建立多域多级委托夹具

- **WHEN** T 引导参与域与身份机构, 本域管理员配置 `DomainAuthority`, 获准调用者登记 `USER`/`AGENT`/`SERVICE` 身份与凭证锚, 合资格主体创建任务并按已注册 `AuthModeRule` 登记根授权 `G0` 与多跳子委托
- **THEN** 每一步满足依赖状态, 密钥版本, 模式规则与时间约束后有效提交为 `ACTIVE`, 链上摘要与真实链下签名材料及 `taskSpecDigest` 在固定高度视图一致

#### Scenario: 绕过域权限, 域权威资格, 模式规则或父受托者

- **WHEN** 未授权客户端执行 T 域准入, 跨域注册机构登记身份, 非本域管理员设置 `DomainAuthority`, 不满足目标 `AuthModeRule` 的主体签发 `G0`, 未授权主体创建任务, 非父 grantee 登记子委托, 或注册双证明缺失/证书不匹配
- **THEN** 对应提案被拒绝且不消费挑战或产生任何状态写入

## MODIFIED Requirements

### Requirement: 管理交易确认与失败证据

系统 SHALL 在首次提交前持久化原操作键, 输入摘要, txID 及已签交易并绑定调用者, 通道和链码. 链码直接返回无历史前缀规范错误码, 与网关共用统一 REST 错误信封. 受理前过时版本返回 `409 STATE_CHANGED`; 已受理返回 `202` 原 `operationId`, 同键异摘要返回 `409 IDEMPOTENCY_CONFLICT`. 查询 `GET /registry/operations/{id}` (无 `/v1`) 返回 `200` 与 `PENDING`/`CONFIRMED`/`FAILED`. 数据库采用折叠后的单一初始 `schema.sql`.

#### Scenario: 有效提交确认

- **WHEN** 合法操作取得背书和提交接收响应, 随后由可信 Peer 观测到 VALID
- **THEN** 核对 txID, 调用者, 通道, 链码和区块位置后才将操作从 PENDING 改为 CONFIRMED, 开放后续依赖步骤

#### Scenario: 区分提案拒绝与入块无效

- **WHEN** 分别遇到链码提案拒绝, MVCC_READ_CONFLICT 或无可细分原因的非 VALID 提交结果
- **THEN** 链码直接输出规范错误码, 管理服务记录对应阶段及原始证据, MVCC 冲突报告 `STATE_CHANGED`, 无法细分的入块无效使用通用失败码 `COMMIT_INVALID`, HTTP 错误响应遵循统一结构化错误信封
- **AND** 所有失败均不触发材料交付

#### Scenario: 提交结果暂不可见或出现重复提交

- **WHEN** 原提交响应或提交状态暂不可见, 操作进程恢复或客户端以同操作键重试
- **THEN** 保持 PENDING, 查同一 txID 或重投原已签字节, 不生成替代交易
- **AND** 同键异输入冲突, 重投引发的重复交易不能覆盖原交易的有效提交结论

#### Scenario: 受理前版本冲突预检与受理后异步操作状态查询

- **WHEN** 普通身份换钥或状态操作先提交过时 `expectedRevision`, 再使两笔不同操作键通过同一有效版本预检并取得背书后在 `202` 后广播, 以及在 `202` 后隐藏提交结果并在恢复可信 Peer 查询前后查询状态与重试
- **THEN** 受理前过时版本返回 `409 STATE_CHANGED` 且无待提交操作; 两笔背书竞争经 `GET /registry/operations/{id}` 均返回 `HTTP 200`, 胜出者为 `CONFIRMED`/`failureCode=null`, 冲突者为 `FAILED`/`STATE_CHANGED` (`MVCC_READ_CONFLICT`) 且无材料交付
- **AND** 暂不可见结果时查询返回 `200 PENDING/null`, 恢复查询后准确反映原提案拒绝或入块校验阶段, `DUPLICATE_TXID` 不覆盖原结果, 同键同正文重试返回 `202` 原 `operationId`, 同键异正文返回 `409 IDEMPOTENCY_CONFLICT`

### Requirement: 普通身份状态管理, 密钥轮换与管理账户恢复

系统 SHALL 支持普通身份 (`USER`/`AGENT`/`SERVICE`) 状态转换 (`ACTIVE <-> SUSPENDED -> REVOKED`), 应用密钥轮换 (`RotateIdentity`), 管理账户恢复 (`RecoverIdentity`, 绑定 `purpose="identity-recovery"`), 凭证撤销 (`RevokeCredential`), 任务取消 (`CancelTask`) 与委托暂停/恢复 (`SuspendGrant`/`ResumeGrant`). 恢复暂停普通身份仅限本域注册机构, 域引导身份仅限 T 管理, 非法状态转换返回 `409 IDENTITY_STATE_CONFLICT`.

#### Scenario: 普通身份暂停, 恢复与撤销的角色权限边界

- **WHEN** 本人管理账户或本域注册机构暂停普通身份后, 分别由本人, 域管理员, 跨域注册机构和本域注册机构尝试恢复该身份, 以及本域机构尝试管理域引导身份或操作已撤销身份
- **THEN** 非本域当前注册机构恢复普通身份或非 T 管理引导身份均返回 `403 IDENTITY_MANAGEMENT_FORBIDDEN` 或被链码提案拒绝, 只有本域当前注册机构可恢复有效域下的暂停普通身份
- **AND** 同状态重复转换或对 `REVOKED` 身份发起状态变更, 轮换或同 DID 重注册均返回 `409 IDENTITY_STATE_CONFLICT`

#### Scenario: 普通身份管理账户恢复双证明与原状态保留

- **WHEN** 普通身份原管理私钥丢失, 本域注册机构核验原账号承诺并签发绑定 `purpose="identity-recovery"` 的 300 秒一次性恢复挑战, 提交新应用密钥 ES256 JWS 与新管理证书 P-256 ECDSA 双证明完成 `RecoverIdentity`, 分别针对 `ACTIVE` 与 `SUSPENDED` 原身份以及并发修改 `revision` 场景测试
- **THEN** 缺任一证明, 换主体/证书/部署/版本, 复用已消费挑战或在域资格失效时提交均被拒绝; 有效恢复原子切换 `managementIdentity`, `didDocumentDigest` 与应用公钥并递增 `revision` 与 `appKeyVersion`, 旧管理证书与旧版本凭证/关联/委托立即失效
- **AND** 原为 `SUSPENDED` 的身份恢复管理账户后仍保持 `SUSPENDED`, 须由本域注册机构另行恢复状态并重新签发材料后方可访问

#### Scenario: 委托暂停恢复, 原子替换改派 B2 与任务取消

- **WHEN** 对同一有效链先后执行委托 `G1` 暂停与恢复, 由原签发者原子替换子委托 `G2` 改派给 `B2`, 撤销叶子凭证, 以及取消任务 (`CancelTask`)
- **THEN** 暂停期间旧路径在采用变更块后被拒绝 (`GRANT_INACTIVE`/`ANCESTOR_INACTIVE`), 恢复后保持原 `exp` 并重新可用; 原子替换使旧 `G2` 终态撤销且旧智能体路径被拒, `B2` 凭新 `G2'` 与本人材料可执行
- **AND** 任务取消后进入不可逆 `CANCELLED` 终态并返回 `409 TASK_STATE_CONFLICT` 拒绝重复取消, 凭证撤销后依新高度拒绝使用该凭证的访问

### Requirement: 链码严格编码解析与受控读取边界

登记链码 (`grad/chaincode/registry`) SHALL 采用与协议核一致的零第三方依赖严格 JSON 解码规则, 拒绝重复键, 未知字段 (含已移除 `schemaVersion`), 大小写变形键及超安全整数. `Read` SHALL 校验调用者 X.509 身份, 仅允许读取公开前缀 (`bootstrap`, `mode/`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`, `probe/`), 拒绝 `binding/` 并透传存储错误规范码.

#### Scenario: 链码拒绝重复键与大小写变形 JSON 载荷

- **WHEN** 客户端向登记链码任一写方法提交含重复键, 未知字段或大小写变化字段名 (如 `"DomainId"` 替代 `"domainId"`) 的 JSON 载荷
- **THEN** 链码直接返回规范 `INVALID_STRUCTURE` 或 `INVALID_SCHEMA` 错误码, 不执行任何状态写入

#### Scenario: 未认证客户端或内部键前缀被 Read 拒绝

- **WHEN** 未携带合法通道身份的请求调用 `Read`, 或合法通道客户端尝试通过 `Read` 查询 `binding/...` 等内部状态键
- **THEN** 链码拒绝该请求并返回 `UNAUTHORIZED` 或 `INVALID_STRUCTURE`, 不泄露内部映射状态

#### Scenario: 信任管理越权与状态读取失败返回一致规范错误码

- **WHEN** 非 T 身份调用任一域准入/域认证/域状态管理方法, 或底层 `GetState` 返回存储错误
- **THEN** 同类信任管理越权统一返回规范权限拒绝码, 底层状态读取错误显式返回状态不可用规范码而不被吞并转成无权拒绝

## REMOVED Requirements

### Requirement: 固定根与最小登记路径

**Reason**: 原需求硬编码 `purchasingAuthority`, RP/BM 双模式与单一 U 任务创建者, 阻碍框架通用化与授权模式扩展.
**Migration**: 迁移至新增的 `固定根与可扩展声明式登记路径` 需求.
