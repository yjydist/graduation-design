# agent-tool-runtime Specification

## Purpose

为采购智能体 `A1` 与协作智能体 `B1` 和 `B2` 提供标准 MCP 采购工具与隔离钱包, 通过角色范围令牌约束工具调用, 并在实验中支持可选的 OpenAI 兼容模型接入.

## Requirements

### Requirement: 本地 HTTP 标准 MCP 服务与隔离钱包
通用框架 SHALL 以可配置的单一域节点 `Node` 取代跨库上帝对象: 每个域节点独享本域存储, 本域钱包与本域账本客户端, 禁止任何跨库直接读写或共享他域私钥; 域节点间仅通过 HTTP 协议与 `Ledger` 交互. 域钱包 SHALL 持久化本域账号承诺盐值并支持域内打开核验, 私钥, 盐值与签名材料严格封闭在节点边界内. 域钱包 SHALL 在提交换钥前保存待启用私钥, 依据链上应用密钥确认切换, 并支持在本域恢复未完成的切换. 在采购场景中, A/B 节点通过官方 MCP SDK 暴露自闭环工具集: A 提供 `inspect_wallet`, `list_tasks`, `list_grants`, `delegate_grant`, `replace_grant`, `revoke_grant`; B 提供 `inspect_wallet`, `list_tasks`, `list_catalog`, `request_quote`, `create_order`, `query_decisions` (经 HTTP 查询 C 只读审计接口).

#### Scenario: 外部 MCP 客户端凭 Bearer Token 执行受限采购工具
- **WHEN** 外部 MCP 客户端分别凭 A1 与 B1 的 Bearer Token 连接 A/B 节点 `/mcp`, 调用 `list_tasks`, `list_grants`, `list_catalog`, `request_quote`, `create_order` 与 `query_decisions`
- **THEN** A1 与 B1 可各自自闭环发现任务, 委托与商品并完成委托或询价下单, 隔离钱包自动完成凭证出示与挑战签名且不泄露私钥或盐值

#### Scenario: 令牌角色越权调用其他角色工具被拒绝
- **WHEN** 仅绑定 B1 角色的 MCP Token 尝试调用 A1 专属工具 `delegate_grant`
- **THEN** MCP 服务端在工具裁剪与调用鉴权阶段均予以拒绝并返回 `UNAUTHORIZED`

#### Scenario: 域节点严格隔离且账号承诺盐值可打开验证
- **WHEN** A 签发或改派委托给 B, B 查询决策审计, 且域内对主体账号承诺发起打开核验
- **THEN** A 经 HTTP 交付委托到 B, B 经 HTTP 查询 C 审计接口 (全程零跨库读写), 且域钱包使用持久化盐值复算通过且不泄露盐值

#### Scenario: 换钥提交中断后恢复本域钱包
- **WHEN** 换钥提交未生效时持有者重试, 或链上已确认但本地切换前节点重启
- **THEN** 未生效时钱包继续使用已有密钥并在重试时复用候选密钥. 已确认时钱包恢复与账本公钥和文档摘要匹配的候选私钥, 发布对应的 DID 文档.

### Requirement: 单一 go.mod 深模块单向依赖边界
单一 `go.mod` 仓库 SHALL 遵循"核心框架与业务及底层底座双解耦"与"本科毕设精简"准则: `internal/protocol` 仅依赖 Go 标准库与 `go-jose`; `internal/framework` 仅依赖 Go 标准库与 `internal/protocol`, 通过 `Ledger`, `Store`, `PolicyEvaluator`, `BusinessHandler` 窄接口反转依赖, 严禁导入 Fabric, SQLite, OPA, MCP 或采购业务包, 严禁硬编码固定域拓扑; `internal/chaincode` 仅依赖 `internal/protocol` 与链码 SDK; `internal/fabric` 与 `internal/store` 作为底座适配器, `internal/procurement`, `internal/policy`, `internal/mcp`, `internal/web` 作为业务与演示层依赖框架公开接口, 由 Go AST 架构单测静态守卫.

#### Scenario: Go 架构单测守卫单向包依赖
- **WHEN** 执行 `go test ./...` 中的依赖守卫测试
- **THEN** 验证 `internal/protocol` 与 `internal/framework` 零底座驱动与零采购业务导入, 且全部内部包严格满足单向依赖规则

### Requirement: 委托操作身份与交付恢复

MCP 委托 SHALL 接收 `operationId`. 同一任务内重复使用同一操作 ID 时复用原签发, 不同操作 ID 可在原授权撤销后按相同条款签发新委托. 已提交的改派在钱包暂时交付失败时 SHALL 返回 `DELIVERY_PENDING` 和新委托 ID.

#### Scenario: 相同条款重新签发

- **WHEN** 原委托已撤销, A 使用新操作 ID 再次提交同一组参数
- **THEN** 登记新委托并保留原委托的撤销状态.

#### Scenario: 改派先提交后交付失败

- **WHEN** 改派提交成功, 新钱包暂时无法接收
- **THEN** 返回待交付状态和已登记 ID, 相同请求可恢复交付.

### Requirement: 钱包任务保留提交态

域钱包 SHALL 保存账本确认后的任务状态及修订号.

#### Scenario: 首次创建任务

- **WHEN** 新任务登记完成
- **THEN** 注册域和接收域的本地任务均包含提交态.

### Requirement: 未登记草稿恢复与交付冲突

钱包 SHALL 仅在确认账本未登记时替换过期的签名草稿. 域认证延迟提交成功时 SHALL 按账本摘要交付原签名. 改派已提交且接收钱包路径被其他操作替换时 SHALL 返回 `STATE_CONFLICT`, 携带已提交的委托 ID 和原因 `WALLET_PATH_CHANGED`. MCP 撤销说明 SHALL 匹配链码权限.

#### Scenario: 账本恢复后重试签发
- **WHEN** 账本恢复时未登记的签名草稿已过期
- **THEN** 重试签发生成有效签名并完成登记

#### Scenario: 改派等待期间路径变更
- **WHEN** 改派已提交且目标钱包安装了其他操作的新路径
- **THEN** 重试报告终态冲突并保留已安装路径

### Requirement: 改派来源绑定

A 钱包 SHALL 按任务与 operationId 绑定首次改派的入参, 源委托与修订号, 同键异参返回 STATE_CONFLICT. 查询委托时 SHALL 保留账本不可用错误.

#### Scenario: 原买家已获得新授权

- **WHEN** 同一改派交付后原买家又取得新委托, 随后重试原操作
- **THEN** 返回原改派 ID, 保留新委托.

### Requirement: 任务与改派重试隔离

采购任务 SHALL 在首次登记前绑定完整创建参数. 改派 SHALL 按任务和操作 ID 隔离签名及目标路径预期. 已提交且永久失效的改派 SHALL 返回带委托 ID 的 STATE_CONFLICT.

#### Scenario: 登记后交付中断
- **WHEN** 用同一任务 ID 修改目标或跳数后重试
- **THEN** 返回 STATE_CONFLICT, 原请求可以继续.

#### Scenario: 放弃未提交的改派
- **WHEN** 目标取得新路径后以新操作 ID 发起同条款改派
- **THEN** 使用新操作开始时的目标路径, 不复用旧草稿.

#### Scenario: 反向改派后重放
- **WHEN** 已交付的改派被反向改派撤销后重试
- **THEN** 明确返回终态冲突与原改派的委托 ID.

### Requirement: 任务发现与钱包预检

MCP SHALL 读取任务的当前登记状态. 域间委托查询 SHALL 按页返回完整记录. 询价缺少钱包路径时 SHALL 在申请挑战前失败.

#### Scenario: 取消与大量委托
- **WHEN** 任务已取消或单任务历史超过单次响应限制
- **THEN** 任务列表显示已取消状态, 终端与控制台可读取完整委托历史.

#### Scenario: 路径缺失
- **WHEN** 同一主体连续对无路径任务询价
- **THEN** 不消耗该主体的挑战配额.

### Requirement: 签发与出示的边界

认证 SHALL 核对域, 签发者版本及声明集合. 委托与任务 SHALL 在签发前固定首次入参, 不因跳数改变而跨钱包重绑. 钱包启动 SHALL 核对已登记密钥与文档. 改派绑定的凭证永久撤销时返回原委托 ID 与 STATE_CONFLICT. 出示按路径选认证. list_tasks 支持 after 和 next 游标并限制每页读取量与字节数.

#### Scenario: 中断重试
- **WHEN** 委托在远端凭证查询中断后用原操作 ID 提高限额
- **THEN** 拒绝异参, 原参数可继续.

#### Scenario: 直达路径
- **WHEN** A 的新认证尚未交付, C0 直达 B1 的任务仍有效
- **THEN** 仅使用 B 和 C 的认证完成出示.

#### Scenario: 查询大任务
- **WHEN** 一个钱包页超过 20 条或编码预算 256 KiB
- **THEN** 客户端用响应的 next 作为下一页 after, 从首条未返回任务继续.

#### Scenario: 恢复旧密钥
- **WHEN** 本地已引导的钱包版本早于登记版本且没有匹配的候选密钥
- **THEN** 拒绝启用该钱包.

#### Scenario: 重试认证
- **WHEN** 同一认证 ID 改变了允许披露的声明集合
- **THEN** 返回 STATE_CONFLICT, 保留原认证范围.

### Requirement: 轮换过期 MCP 令牌并保留撤销

域节点 SHALL 轮换到期且未撤销的 MCP 角色令牌, 并由独立操作端进程更新 MCP 连接配置. 各域进程只读取本域令牌文件.

#### Scenario: 已有 MCP 令牌到期

- **WHEN** 域节点监测到已配置令牌过期
- **THEN** 写入新配置和有效令牌, 旧令牌保持不可使用, 显式撤销不被覆盖.

### Requirement: 安全重试委托交付

委托交付 SHALL 校验当前完整链上路径. 对同一次签发的重试, 钱包仅在仍符合初次交付预期时更新路径, 相同路径重复交付保持幂等.

#### Scenario: 旧委托重试遇到新路径

- **WHEN** 旧委托交付重试时, 买方钱包已安装更新的有效路径
- **THEN** 拒绝旧写入, 保留新路径. 已失效的旧委托不能重新绑定.

### Requirement: 钱包恢复和关联终态
已登记主体恢复时 SHALL 核对本地盐值与链上账号承诺. 身份关联仅对有效记录幂等成功, 待审批记录继续审批, 有效期内已撤销返回 STATE_CONFLICT, 超出窗口返回 GRANT_EXPIRED, 不得自动重建关联.

#### Scenario: 损坏的恢复材料
- **WHEN** 已登记主体的本地账号盐值缺失, 不足 16 字节或与链上账号承诺不匹配
- **THEN** 停止该钱包的恢复, 返回 STATE_CONFLICT 和主体名, 不生成新盐值

#### Scenario: 复用撤销后的关联
- **WHEN** 双方密钥版本不变, 已撤销的身份关联在期限内被再次请求
- **THEN** 返回 STATE_CONFLICT, 不产生新的审批或恢复操作

### Requirement: 已提交材料交付与改派结果确认

交付已登记材料时 SHALL 对接收方 Peer 暂不可见的锚点进行有界重试. 改派 SHALL 区分查无记录与查询失败.

#### Scenario: 接收方稍后同步
- **WHEN** 任务已提交, 接收方 Peer 在第一次查询时还没有此记录
- **THEN** 随后的查询可完成交付, 摘要或其他校验失败仍被拒绝.

#### Scenario: 并发改派的提交结果未知
- **WHEN** 改派提交冲突且无法查询新委托
- **THEN** 返回可重试的 STATE_UNAVAILABLE, 使用原操作 ID 继续确认和交付.

### Requirement: 多跳出示包容量校验

采购场景 SHALL 在绑定创建请求及写入账本前按路径深度核对任务和每跳签名共同占用的完整出示包预算.

#### Scenario: 约束重复编码导致超限
- **WHEN** 合法约束在多跳路径上使出示包超过 256 KiB
- **THEN** 返回 INVALID_SCHEMA, 同一任务 ID 仍可用容量合规的参数创建.
