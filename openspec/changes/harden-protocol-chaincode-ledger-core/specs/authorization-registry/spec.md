# Spec Delta

## ADDED Requirements

### Requirement: 链码严格编码解析与受控读取边界

登记链码 (`grad/chaincode/registry`) SHALL 采用与 `grad-auth-v1` 一致的零第三方依赖严格 JSON 解码规则, 拒绝重复 JSON 键, 未知字段, 大小写不敏感字段匹配以及超出 IEEE 754 安全整数范围的数值, 并与协议核共享负载大小上限与角色/实体类型常量. 链码 `Read` 方法 SHALL 在访问世界状态前校验调用者的通道 X.509 身份, 且仅允许读取公开登记键前缀 (`bootstrap`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`, `probe/`), 拒绝读取内部绑定键 (`binding/`) 或非法键. 链码内部所有状态读取错误与反序列化异常 SHALL 返回规范错误码且不得被吞并伪装成鉴权否定.

#### Scenario: 链码拒绝重复键与大小写变形 JSON 载荷

- **WHEN** 客户端向登记链码任一写方法提交含重复键, 未知字段或大小写变化字段名 (如 `"DomainId"` 替代 `"domainId"`) 的 JSON 载荷
- **THEN** 链码直接返回规范 `INVALID_STRUCTURE` 或 `INVALID_SCHEMA` 错误码, 不执行任何状态写入

#### Scenario: 未认证客户端或内部键前缀被 Read 拒绝

- **WHEN** 未携带合法通道身份的请求调用 `Read`, 或合法通道客户端尝试通过 `Read` 查询 `binding/...` 等内部状态键
- **THEN** 链码拒绝该请求并返回 `UNAUTHORIZED` 或 `INVALID_STRUCTURE`, 不泄露内部映射状态

#### Scenario: 信任管理越权与状态读取失败返回一致规范错误码

- **WHEN** 非 T 身份调用任一域准入/域认证/域状态管理方法, 或底层 `GetState` 返回存储错误
- **THEN** 同类信任管理越权统一返回规范权限拒绝码, 底层状态读取错误显式返回状态不可用规范码而不被吞并转成无权拒绝

## MODIFIED Requirements

### Requirement: 撤销权限与版本竞争

委托撤销 SHALL 按调用者当前登记身份检查 issuer, grantee, 本路径根签发者或资源方权限, 核对 `expectedRevision` 及可选的预期摘要, 并读取目标记录以参与提交时版本校验. 处于 `ACTIVE` 或 `SUSPENDED` 状态的委托均 SHALL 允许被有权调用者终态撤销为 `REVOKED` 并增加 `revision`; 对已 `REVOKED` 委托重复撤销 SHALL 确定性返回 `ALREADY_REVOKED`. 只有原 issuer SHALL 可原子撤销旧授权并登记符合父, 根, 任务及模式约束的新 ID. T 的身份根角色 SHALL 不获得采购委托撤销权.

#### Scenario: 合法撤销和终态

- **WHEN** 有权调用者使用当前 `revision` 和摘要撤销 `ACTIVE` 或 `SUSPENDED` 的 `G1` 并提交为 `VALID`
- **THEN** 撤销区块末尾 `G1` 为 `REVOKED` 且 `revision` 增加, 旧高度保留撤销前状态
- **AND** 后续恢复该 ID 被拒绝, 再次撤销已 `REVOKED` 的 `G1` 返回 `ALREADY_REVOKED`

#### Scenario: 两笔交易竞争同一版本

- **WHEN** 两笔合法独立交易在同一有效 `expectedRevision` 上获背书, 随后均进入区块
- **THEN** 至多一笔为 `VALID`, 同一目标已由先排序交易修改时另一笔以 `MVCC_READ_CONFLICT` 无效, 最终记录只变更一次

#### Scenario: 已许可账户仍无合约权限

- **WHEN** 有通道写入资格的无关客户端或 T 直接提议撤销 `G1`
- **THEN** 授权检查拒绝该提案, 无法取得所需的成功背书, `G1` 的状态, 摘要及 `revision` 保持原值

#### Scenario: 替换原子性

- **WHEN** 分别提交原 issuer 的合法替换, 仅有撤销权的调用者发起的替换, 新授权不合规或背书后旧记录变更的替换
- **THEN** 只有有效提交同时产生旧授权 `REVOKED` 和新授权 `ACTIVE`, 其它情形均无替换写入
