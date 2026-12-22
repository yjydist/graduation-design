# direct-access-gateway Specification

## Purpose

为供应商 C 访问网关提供持有者绑定挑战与一次性消费, 通过 Fabric 原生事件维持核验缓存, 并在 SQLite 原子事务内结合可信时钟, 风险上下文与 OPA/Rego 策略完成询价, 幂等下单及决策审计.

## Requirements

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

### Requirement: 内嵌 OPA 动态准入与 SQLite 原子提交

通用框架准入网关 SHALL 通过 `VerificationState`, `Store`, `PolicyEvaluator` 与 `BusinessHandler` 完成请求准入, 不耦合具体业务表或商品语义. 存储端口仅要求写入挑战, 读取挑战, 原子提交准入和记录拒绝. 无需提供风控管理, 审计查询, 事件读取或日志服务. 挑战和准入 HTTP 入口 SHALL 支持独立装配业务网关. 存储适配器 SHALL 将业务处理器绑定到当前事务, 框架端口仅接收业务事实和待授权的写入操作. 网关在本地 `BEGIN IMMEDIATE` 原子事务内结合可信时钟源 (到期当秒拒绝), 挑战消费, 任务风控等级 (`NORMAL`/`ELEVATED`/`BLOCKED`), 通用委托约束核验 (按签名键前缀 `request.`, `disclosed.`, `business.` 分别读取请求属性, 已验签披露和可信业务事实, 禁止跨来源回退) 及 OPA 策略求值完成最终裁决, 通过后执行业务写入并同事务提交审计记录.

#### Scenario: SD-JWT 可选披露属性参与委托约束与策略核验
- **WHEN** 委托 `Rights.Constraints` 包含可选属性约束 (如 `disclosed.department == "procurement"`), 持有者在 SD-JWT 中披露匹配值与隐藏/不匹配值分别发起请求
- **THEN** 披露匹配值时约束核验通过并进入业务执行. 未披露或值不匹配时网关在最终事务内拒绝并返回 `POLICY_DENIED`

#### Scenario: 风险升级为 ELEVATED 后拒单但允许询价
- **WHEN** 采购业务插件挂载到 C 节点网关且任务风控等级更新为 `ELEVATED`, B1 持有效委托先后发起 `quote.read` 与 `order.create`
- **THEN** 询价通过, 下单被 OPA 策略拒绝并返回 `POLICY_DENIED`

#### Scenario: 到期当秒在最终事务内拒绝执行
- **WHEN** 请求进入最终事务时网关统一时钟已到达或超过委托或报价的有效期
- **THEN** 网关返回 `GRANT_EXPIRED` 或业务拒绝原因 `QUOTE_EXPIRED`, 不产生业务写入

#### Scenario: 独立业务只提供准入所需的存储能力
- **WHEN** 替代存储仅实现四项准入操作并绑定非采购业务
- **THEN** 网关可正常签发挑战, 核验请求并记录允许或拒绝. 无需模拟管理接口, 事件服务或日志.

### Requirement: 不可变报价, 额度核验与唯一幂等下单
采购业务插件 (`internal/procurement`) SHALL 作为外挂 `BusinessHandler` 实现本地商品目录 (P1=80000 分, P2=120000 分) 询价与下单. 为 `quote.read` 生成绑定 `actor`, `taskId` 与商品的不可变报价. 处理 `order.create` 时, 网关 SHALL 在同一事务内先按 `(actor, taskId, action, idempotencyKey)` 检查既有幂等订单 (同键同摘要直接返回原回执, 不受后续报价过期或风控变化阻断. 同键异摘要返回 `IDEMPOTENCY_CONFLICT`). 对首次提交, 采购插件 SHALL 核验原报价归属, 有效期和唯一消费 (`quote` 唯一约束), 并提供可信总额. 网关 SHALL 强制执行签名额度约束与策略后调用业务写入. 采购节点 SHALL 仅向会话内受控调用者提供原始决策与订单读取. 页面按任务查询经核对的证据.

#### Scenario: 800 元成单与 1200 元超额拒单
- **WHEN** `G2` 单笔上限为 1000 元, B1 分别凭有效报价提交 800 元 (P1) 与 1200 元 (P2) 下单请求
- **THEN** 800 元订单成功落库并记录 `ALLOW` 决策. 1200 元订单返回 `POLICY_DENIED` (业务原因 `AMOUNT_LIMIT_EXCEEDED`) 且无订单写入

#### Scenario: 相同业务键重试保持幂等
- **WHEN** B1 订单已成交, 即使随后超过报价 30 秒有效期或任务风控升级, B1 使用相同 `idempotencyKey` 与相同请求摘要持新挑战重试 `order.create`
- **THEN** 网关直接返回已提交的原 `orderId` 回执且不生成重复订单

#### Scenario: 同一张报价无法更换幂等键重复下单
- **WHEN** B1 凭已成功下单的 800 元报价 `quoteId`, 更换新的 `idempotencyKey` 与新挑战再次发起 `order.create`
- **THEN** 采购业务插件拒绝重复消费该报价, 不创建第二笔订单

### Requirement: 挑战配额与审计归属

采购网关 SHALL 校验绑定申请主体的域间凭据, 每主体最多 64 个待消费挑战, 全局最多 1024 个. 已消费挑战 SHALL 保留重放标记至过期. 原始订单和决策 SHALL 仅供管理端查阅.

#### Scenario: 单一主体用尽额度

- **WHEN** 一个主体耗尽配额或提交未通过绑定验证的证据
- **THEN** 其他主体可申请挑战, 未验明身份的拒绝只在管理审计可见.

#### Scenario: 旧凭据不能读取审计
- **WHEN** 调用方尝试通过域 HTTP 指定 actor 或携带买家令牌获取审计
- **THEN** 无法读取决策和订单, 不返回审计内容.

### Requirement: 区分账本读取故障与授权状态

网关 SHALL 将状态读取故障记录为 STATE_UNAVAILABLE, 保留实际缺失或无效授权记录的既有拒绝码.

#### Scenario: 读取委托路径期间底层状态暂不可用

- **WHEN** 某一域记录或凭证读取失败
- **THEN** 返回并记录 STATE_UNAVAILABLE.

### Requirement: 回执与提交结果一致
网关 SHALL 仅返回已提交的合法 JSON 回执. 无回执允许省略. 扩展业务返回无效回执时须在提交前失败. HTTP 层在发送成功状态前完成编码.

#### Scenario: 业务写入后拒绝
- **WHEN** 处理器同时返回拒绝与临时回执
- **THEN** 有无幂等键均回滚业务, 消费挑战并写拒绝审计, 响应省略回执.

#### Scenario: 无效回执
- **WHEN** 扩展业务返回无法编码的回执或导致准入响应超限
- **THEN** 保存拒绝审计并报告 STATE_UNAVAILABLE, 本次写入和新增幂等行均回滚. 已提交历史记录仍可供核对.

#### Scenario: 业务事实超限或无法解码
- **WHEN** 业务事实导致响应失效, 或幂等记录中的业务事实损坏
- **THEN** 不提交新业务, 不重做已提交业务. 保留拒绝审计和挑战消费, 必要时省略无法返回的业务事实.

#### Scenario: 早期拒绝
- **WHEN** 请求在进入账本状态核验前被拒绝
- **THEN** 决策记录 stateRead 为假, 不能把该记录解释成实际缓存未命中.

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

### Requirement: 页面有界观测与会话内定向查账

网关 SHALL 限制未经验证的审计标识. 页面按任务及体积上限读取, 实验按订单总量, 任务或决策标识直接读取完整所需记录. 不暴露原始审计 HTTP.

#### Scenario: 展示上限外的记录

- **WHEN** 存在早于最近 200 条的订单或所需决策
- **THEN** 实验仍能核对原始记录. 无法完成查账须报错, 不得推断无成交.
