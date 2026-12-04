# agent-tool-runtime Specification

## Purpose

为采购智能体 `A1` 与协作智能体 `B1` 提供基于标准 MCP 协议的确定性钱包与协议工具服务, 持久化意图防重放锁, 以及支持 OpenAI 与 Anthropic 双官方 SDK 的可控推理调用闭环.

## Requirements

### Requirement: Web 与 MCP 共用确定性业务操作

业务应用 SHALL 让浏览器, 工作台 Agent (`/api/assistant/chat`) 与外部 MCP 客户端共用确定性领域操作及身份, 授权和对象归属判据. 工作台 Agent 可用当前会话绑定的短命 `USER` Token 查询与准备本角色的业务提议. 对话中的业务写入 SHALL 由获准用户确认服务端记录的提议. 独立 worker 继续以自身 `ACTOR` Token 和当前租约执行授权动作. 未挂载助手时观察功能继续可用.

#### Scenario: 相同业务输入通过两个入口获得一致判据

- **WHEN** 同一主体通过浏览器, 工作台 Agent 和持相应 `USER` Token 的外部 MCP 客户端读取共同开放的采购证据或决定, 包括读取不属于自己的对象
- **THEN** 各入口 SHALL 依据同一领域服务与对象归属规则返回结果或拒绝读取. 助手的提议工具 SHALL 使用会话限定授权. 外部长命 `USER` Token SHALL 保持其获准的查询能力

#### Scenario: 对话中的写入提议必须由当前会话确认

- **WHEN** Agent 为获准的采购, 授权控制, 域治理或核账生成提议, 或模型文字声称用户已确认, 或试图确认过期, 他会话或目标已变更的提议
- **THEN** 服务端 SHALL 仅接受绑定部署, 域, 主体, 当前浏览器会话及已展示参数版本的有效确认. 确认时 SHALL 重核角色和对象资格, 复用原操作幂等约束, 同一确认重放回到原结果
- **AND** 助手令牌和对话历史 SHALL 无法代替浏览器确认. 模型 SHALL 无法导出令牌明文, 取得执行主体的 `ACTOR` Token 或提交采购订单

#### Scenario: 首次下单前重启后继续使用原报价

- **WHEN** `B1` 已取得有效报价并在首次下单前重启业务后端或独立 Agent
- **THEN** 恢复后仍可用原报价与原运行固定业务键提交首次订单, 网关继续校验报价有效期与当前授权, 同键重试仅对应一笔订单

#### Scenario: 网关在最终决定前观察到暂停

- **WHEN** 钱包完成本地授权检查后, 网关因祖先暂停返回无决策 ID 的 `ANCESTOR_INACTIVE`
- **THEN** 钱包 SHALL 保留原动作意图及发送记录, 恢复授权后可用新挑战和原请求重试
- **AND** 先前发送结果不明的订单仍按原意图核账

### Requirement: 工作台派单绑定各域智能体身份与当前任务
业务应用发起的运行 SHALL 在服务端维护持久化任务/派单状态与租约, 并将本域 `ACTOR` Token 与任务认领绑定到部署, 域, 智能体 DID, 已确认任务与当前有效授权 (`ExecutionScope`). 每次 MCP 调用复核该绑定. `A1` 经 MCP 交付 `G2` 后, B 域核对并入队, 由持 B1 `ACTOR` Token 的独立 Agent 认领执行.

#### Scenario: 两域智能体按已交付的授权执行

- **WHEN** `A1` 独立 Agent 使用已交付的 `G1` 通过 A 域 `/mcp` 签发并交付 `G2`, B 域接收并生成待执行派单供 `B1` 独立 Agent 认领
- **THEN** A 域记录 `A1` 的签发交付结果, B 域验证来源, 任务与收件绑定后由 `B1` 经本域钱包向 C 询价下单, C 网关验证展示材料与持有者证明
- **AND** 任一域暂未挂载 Agent 时任务清晰停留在待接入态, 可随时挂载独立 Agent 或第三方 MCP 客户端接管

#### Scenario: 伪造工具参数不能选择其它签名主体或任务

- **WHEN** 外部 Agent 在 MCP `tools/call` 参数中试图改变签名主体, 跨任务引用不属于当前认领运行的委托或越出 Token Scope 调用未授权工具
- **THEN** MCP 服务与 `ExecutionScope` 拒绝调用并记录结构化审计轨迹, 不以其他身份查询钱包, 签名或发起跨域请求

#### Scenario: 旧租约失效且授权状态发生变化

- **WHEN** 同一主体重新认领了已过期租约, 或队列中先出现暂停, 到期或撤销的授权
- **THEN** 认领后的动作, 完成及释放调用 SHALL 与当前认领返回的 `leaseId` 精确匹配, 延迟提交的旧租约不能作用于当前派单. 独立 Agent 在模型之外为每次调用附加该租约
- **AND** 暂停工作延后检查, 到期或撤销工作停止新发动作, 已发出且结果不明的订单仍可按原意图核账, 后续派单可继续认领

#### Scenario: 原报价已提交且响应丢失

- **WHEN** 已认领的智能体未收到询价响应, 并在有效授权下再次调用 `request_quote`
- **THEN** 钱包 SHALL 保留原业务键, 请求摘要和报价参数, 使用新挑战请求原报价或完成尚未提交的原请求
- **AND** 订单意图的未知结果仍通过 `reconcile_order` 核账

### Requirement: 平台全局 HTTP 异常处理与严格 mTLS 鉴权
框架与业务应用的所有 HTTP 服务 (通用网关, 登记管理, 采购工作台与域间 mTLS) SHALL 共享 `framework/transport/httpx` 单一全局错误映射器与有界 JSON 解码管道, 去除全部自研路由的 `/v1` 前缀. 相同规范错误码跨服务映射一致状态码与 `ErrorEnvelope`, 未编码错误映射为 `5xx`, 真实 X.509 mTLS 证书解析严格 fail-closed.

#### Scenario: 全站 L3 服务对相同规范错误码与未编码错误返回一致状态码

- **WHEN** 网关 (`/auth/challenges`, `/access/execute`), 管理 (`/registry/management/{method}`), 工作台 (`/api/*`) 与域间 mTLS 接口分别遇到相同规范错误码, 非法 `Content-Type`, 超 256 KiB 载荷或未编码数据库故障
- **THEN** 全部服务经唯一全局映射器返回一致 HTTP 状态码与 `ErrorEnvelope`, 未编码故障返回 `500`/`503`, 未知路由与非法方法统一返回 JSON 错误信封

#### Scenario: 真实 mTLS 证书缺失身份字段或含重复 MSP SAN 时被拒绝

- **WHEN** 内部 mTLS 端点收到缺失 `OU` 角色, 缺失 `did:` SAN, 缺失 MSP SAN 或携带多个 MSP SAN 的真实客户端证书
- **THEN** mTLS 身份解析返回未认证并由服务以 `403` 拒绝

### Requirement: 锁外异步任务生命周期与进程优雅停机
框架与业务应用的所有域内与域间编排 SHALL 禁止在 PostgreSQL 事务, 行锁或会话锁内执行远程 HTTP, Fabric gRPC 或 bcrypt 哈希, 改以短事务状态租约保证互斥. 后台协程绑定可取消上下文并经 `log/slog` 输出结构化日志. `fwctl`, `procurement-node` 与 `grad-agent` SHALL 响应 `SIGINT`/`SIGTERM` 优雅停机.

#### Scenario: 慢速外部调用不占用数据库连接池锁且进程可优雅停机

- **WHEN** 管理受理, 账号登录, 任务推进或独立 Agent 调用触发 Fabric gRPC, bcrypt 或远程 LLM/MCP 调用, 或向运行中的 `fwctl` / `procurement-node` / `grad-agent` 发送 `SIGTERM`
- **THEN** 外部调用前释放 PostgreSQL 事务与会话咨询锁, 后台错误写入结构化日志
- **AND** 收到 `SIGTERM` 后各进程取消上下文, 排空在途请求与连接池后干净退出

### Requirement: 框架零 MCP 隔离钱包与业务自建 Scoped MCP 服务
框架 `framework/wallet` SHALL 作为纯 Go 隔离密钥钱包 SDK (`AgentWallet` + `ExecutionScope`), 零 MCP SDK 与零 LLM SDK 依赖且不提供 `mcpkit`, 负责隔离私钥与披露盐值, 通用委托签发/替换, 通用 `InvokeAction` (先写 `client_actions` 意图锁) 与 `ReconcileAction`. 业务应用 (`apps/procurement/mcp`) SHALL 自行使用官方 MCP SDK 暴露 Streamable HTTP `/mcp`, 以 `USER`/`ACTOR` Scoped Bearer Token 绑定身份并按 Scope 裁剪 `tools/list`, 自动脱敏落库 `ToolTrace`. `fwctl` 不再包含 `mcp` 子命令.

#### Scenario: 框架钱包零 MCP 耦合且业务自建 Scoped MCP 服务隔离私钥

- **WHEN** 外部 MCP 客户端携带 `ACTOR` 或 `USER` Scoped Bearer Token 连接 `apps/procurement` 的 `/mcp` 并调用业务工具或委托工具
- **THEN** 服务端仅凭 Token 确定身份与可见工具集 (拒绝参数伪造 `actor`), 工具调用经 `framework/wallet` 完成签名与发送前意图锁持久化
- **AND** 工具输出与报错不含私钥, 披露盐值或令牌明文, 每次调用自动记录脱敏 `ToolTrace`

#### Scenario: 任意外部标准 MCP 客户端平权接入

- **WHEN** 独立参考 Agent (`grad-agent`) 或第三方标准 MCP 客户端通过 Streamable HTTP URL 与 Bearer Token 连接同一 `/mcp` 端点
- **THEN** 两类客户端获得一致的 Schema, 鉴权判据, 执行结果与服务端轨迹审计, 不存在同进程特权通道

### Requirement: 独立零依赖参考 Agent 运行时与统一配置
独立智能体模块 `agent/` (`grad/agent`) SHALL 零依赖本仓其他 Go 模块, 集成官方 OpenAI/Anthropic SDK 与 MCP Client SDK, 提供独立二进制 `build/grad-agent` (`worker`, `serve`, `doctor`) 与统一配置模板 `agent.example.yaml` (本地 `.local/agent.yaml`, 支持 `llm.default` + 按角色覆盖及环境变量/密钥文件优先级), 完成 BaseURL `/v1` 规范化, 超时控制与输出脱敏.

#### Scenario: 独立 grad-agent 通过统一配置与标准 MCP 完成采购中间流程

- **WHEN** 操作者准备 `.local/agent.yaml`, 运行 `grad-agent doctor` 校验连通性与鉴权, 再启动 `grad-agent worker` 连接 A/B 域 `/mcp`
- **THEN** `doctor` 输出清晰诊断, `worker` 自主认领待办任务完成 `A1` 签发/改派 `G2` 与 `B1` 询价, 800 元成单, 1200 元拒单及响应丢失后核账恢复, 全程零私钥/数据库/Fabric 接触

#### Scenario: 更换模型配置无需触碰链或工作台后端

- **WHEN** 演示运行期间修改 `.local/agent.yaml` 切换模型或服务地址并仅重启 `grad-agent`
- **THEN** 新模型配置秒级生效, Fabric 账本, 三域数据库, 域挂载摘要与工作台后端进程均保持运行

### Requirement: 六模块单向依赖与零镜像 DTO 整洁边界
仓库 SHALL 采用六模块单向依赖架构: `framework/` 内部遵循外向内依赖反转 (DIP), 核心深模块 (`ledger`, `identity`, `delegation`, `policy`, `gateway`, `wallet`) 禁止导入 `pgx`, `fabric-gateway`, `net/http`, MCP SDK, LLM SDK 或采购业务类型, 彻底消除全部 `internal/*model` 镜像 DTO 包与单文件微适配器包; `apps/procurement/` 禁导 LLM SDK; `agent/` 零本仓模块依赖; 全部红线由 `arch_test.go` 与 `infra/check_go_dependencies.py` 静态阻断.

#### Scenario: 六模块与框架内部依赖红线静态校验全绿

- **WHEN** 运行 `mise run test:arch` 静态扫描全部 Go 模块与包导入图
- **THEN** `protocol/`, `chaincode/`, `framework/` 零采购硬编码, 零 MCP SDK 与零 LLM SDK 导入; `framework/` 领域包零驱动导入且无 `*model` 镜像包
- **AND** `apps/procurement` 零 LLM SDK 导入, `agent/` 零本仓其他模块导入, 任一越层导入即刻失败

### Requirement: 派单失败有界重试并保留原业务意图

服务端 SHALL 按派单持久记录尝试次数, 当前执行阶段, 脱敏失败原因及下次可认领时间. 对尚未完成且可重试的 Agent 执行使用有界退避. 自动重试用尽后 SHALL 停止自动认领并允许有权用户在任务仍有效时恢复原运行. 已发出或可能已发出的订单 SHALL 继续核对原意图.

#### Scenario: 模型提前结束后持续失败

- **WHEN** 已认领的 Agent 仅完成查询, 在缺少可核验的阶段结果时请求完成, 并持续重复同一行为
- **THEN** 服务端 SHALL 拒绝伪完成, 在释放或回收该租约时至多计入一次失败, 按有界退避再次提供原派单. 达到预算后 SHALL 保持需要处理, 停止自动重新认领并保留最近失败和历史轨迹
- **AND** 进程重启或重复提交同一次释放 SHALL 不重置尝试预算, 且其他可执行派单能继续认领

#### Scenario: 恢复原运行前核对授权和已完成工作

- **WHEN** 有权用户确认继续一个停止自动重试的运行, 或 worker 在完成阶段动作后断线且未提交 `finish_task`
- **THEN** 服务端 SHALL 重查原运行, 授权有效期, 当前委托及已持久完成事实. 已完成的动作 SHALL 采用原结果. 可继续且未完成的工作 SHALL 沿原运行和有效委托恢复, 保留已产生证据
- **AND** 重复确认同一次恢复 SHALL 复用原恢复结果. 暂停, 撤销和到期按现有授权规则停止新动作

#### Scenario: 订单响应未知时停止新发并核账

- **WHEN** 释放或回收租约时发现订单可能已发送且尚无确认结果, 包括授权不可继续或模型重试已用尽
- **THEN** SHALL 停发并沿原订单意图核账. 仅在既有核账及授权规则确认无副作用且许可时继续原运行. 核账恢复 SHALL 不依赖模型重新规划, 不生成替代订单意图

### Requirement: 服务端根据可信事实投影执行进度

采购服务 SHALL 依据任务登记, 当前派单及租约, 跨域交付回执, 已持久报价或订单意图和 C 的业务决定投影公开进度. 投影 SHALL 包含可核对的执行方, 阶段, 尝试结果和证据引用, 并遵循原有对象及域的读取授权.

#### Scenario: 认领, 执行和等待重试可区分

- **WHEN** 采购员查询同一运行, 其 A1 或 B1/B2 派单先后进入可认领, 持有效租约, 已交付或待重试
- **THEN** 返回的阶段 SHALL 随可核对事实变化, 区分角色与进度, 并在适用时包含下次重试时间和脱敏原因. 模型文字及未确认的工具回复不得被用作成交或授权生效证据

#### Scenario: 跨域查询暂时失败

- **WHEN** A 域无法读取 B 域的新进度, 或在改派后收到旧执行人的延迟状态
- **THEN** SHALL 保留最近已核对的进度并标明新进度暂不可用, 使用当前授权绑定筛选执行阶段. 原订单及核账事实 SHALL 继续可追溯, 已确认终态不得被旧状态回退
