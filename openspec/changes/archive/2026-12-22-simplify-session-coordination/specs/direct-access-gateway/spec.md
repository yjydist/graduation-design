## ADDED Requirements

### Requirement: 事件失效与会话观测
C 网关 SHALL 通过官方 `fabric-gateway` SDK 订阅 `network.ChaincodeEvents(ctx, "authregistry")`, 对 `VerifyChainState` 返回的原子快照与静态验签结果维护容量有界的内存缓存, 并以具名核验结果返回快照, 缓存命中标志与最近观测区块号. 收到已提交的 `RegistryChanged` 事件后 SHALL 立即失效受影响的缓存条目并记录到容量有界的近期事件缓冲中. 事件流中断时 SHALL 立即清空缓存并自动降级直调 `VerifyChainState`, 直到事件流重连成功. C 网关 SHALL 向会话内的观察者提供只读事件接口, 返回近期观测到的结构化 `RegistryChanged` 事件 (`txId`, `block`, `kind`, `id`, `status`, `observedUnixNs`).

#### Scenario: 撤销事件即时失效网关缓存
- **WHEN** `G2` 已命中 C 网关内存缓存, 随后 `RevokeGrant(G1)` 在 Fabric 提交确认
- **THEN** C 网关收到 `RegistryChanged` 事件后立即清除关联缓存, 下一次凭 `G2` 发起的请求返回 `ANCESTOR_INACTIVE`

#### Scenario: 事件流断连自动安全降级
- **WHEN** C 网关与 Peer 的 `ChaincodeEvents` 流异常断开
- **THEN** C 网关清空本地缓存并改为直接调用 `EvaluateTransaction("VerifyChainState")` 完成核验

#### Scenario: 读取事件

- **WHEN** 实验或控制台需要撤权事件
- **THEN** 通过同进程只读端口获得近期观测, 不开放管理 HTTP.

## MODIFIED Requirements

### Requirement: 一次性挑战签发与防重放消费
通用资源准入网关 SHALL 通过 `POST /auth/challenges` 签发包含 32 字节无填充 base64url 随机 `nonce` 与 30 秒有效期的一次性挑战, 绑定 `actor`, `taskId`, `requestHash` 与受众 `aud`, 并实施过期挑战自动清理与轻量请求频率保护. 持有者 `KB-JWT` 验证通过后, 挑战 SHALL 在本地事务内原子标记为已消费, 重复使用返回 `CHALLENGE_REPLAY`.

#### Scenario: 已消费挑战重放被拦截
- **WHEN** 客户端携带已被消费的 `challengeId` 再次提交 `POST /access/execute`
- **THEN** 网关拒绝执行并返回 `CHALLENGE_REPLAY`, 不产生业务副作用

#### Scenario: 过期挑战清理与风控写入任务存在性校验
- **WHEN** 历史挑战超过有效期后网关受理新请求, 或管理端对不存在的任务 ID 设置风险
- **THEN** 过期挑战记录被安全清理, 不存在的任务风控写入被网关拒绝并返回明确错误

#### Scenario: 任务详情读取风险
- **WHEN** 管理端对已登记任务更新风险并刷新任务详情
- **THEN** 详情反映新风险, 准入在事务中读取最新值. 系统 SHALL 停止提供独立 GET /risk/{task}.

### Requirement: 有界准入审计读取

网关 SHALL 限制未经验证的审计标识. 审计列表 SHALL 限制返回体积, 会话内决策和订单读取 SHALL 统一按提交顺序倒序分页, 每页最多 40 条, before 指向首个未返回行. 终页无后续游标. 不再提供 /scene/history/{section}. 单条旧记录的可选业务事实或披露字段如超出整页预算, SHALL 保留决策及其请求和委托摘要.

#### Scenario: 审计含超长历史字段
- **WHEN** 读取含超长输入的既有决定及其他审计行
- **THEN** 响应仍能在传输限额内读取, 分页仍可到达所有记录

#### Scenario: 续读期间追加数据
- **WHEN** 首次读取后插入新行再用 before 续读
- **THEN** 已有记录无遗漏或重复. 非法游标报错. 订单页缺少订单数组, 任务 ID 或报价 ID 时查账失败, 不能推断没有下单.

### Requirement: 挑战配额与审计归属

采购网关 SHALL 校验绑定申请主体的域间凭据, 每主体最多 64 个待消费挑战, 全局最多 1024 个. 已消费挑战 SHALL 保留重放标记至过期. 原始订单和决策 SHALL 仅供管理端查阅.

#### Scenario: 单一主体用尽额度

- **WHEN** 一个主体耗尽配额或提交未通过绑定验证的证据
- **THEN** 其他主体可申请挑战, 未验明身份的拒绝只在管理审计可见.

#### Scenario: 旧凭据不能读取审计
- **WHEN** 调用方尝试通过域 HTTP 指定 actor 或携带买家令牌获取审计
- **THEN** 无法读取决策和订单, 不返回审计内容.

## REMOVED Requirements

### Requirement: 原生链码事件驱动内存缓存与断流降级

**Reason** 会话不跨次恢复, 进程内管理调用不需要重复传输和补交协议.

**Migration** 新开会话并使用新任务. 用显式签发, 链上状态和当前钱包核验结果.
