# Spec Delta

## ADDED Requirements

### Requirement: 采购员表单直达发起任务与独立 Agent 接力执行

工作台 SHALL 允许采购员 `U` 通过直接结构化表单创建并显式确认采购任务 (商品, 数量, 模式, 单笔上限, 期限与受托者), 无需依赖任何 LLM 对话即可发起采购. 后端完成任务登记, 获取 `G0` 与签发交付 `G1` 后, SHALL 原子发布 `A1` 派单并进入等待认领状态; 挂载外部助手时用户亦可通过全角色统一"Agent 助手入口"辅助交互.

#### Scenario: 采购员无 LLM 直接表单发起采购并交由独立 Agent 推进中间流程

- **WHEN** `U` 在工作台填写采购表单并点击确认, 随后刷新页面或重试相同确认
- **THEN** 无需配置 LLM 即可完成任务登记, `G0` 获取与 `G1` 签发交付, 重新加载不重复创建任务, 委托或订单
- **AND** 当独立 `A1`/`B1` Agent 通过 `/mcp` 接入时自动认领并推进 `G2` 委派与询价下单; 未接入 Agent 时页面明确显示等待外部 MCP Agent 认领

#### Scenario: 演示中的买方批准改派

- **WHEN** 已挂载 Agent 的演示中, 买方批准将执行方从 B1 改派为 B2
- **THEN** 演示 SHALL 提供持独立 B2 ACTOR Token 的 worker, 认领 B2 派单并发起新询价及下单

#### Scenario: 采购已到截止期限

- **WHEN** 采购截止期限已过
- **THEN** 尚不能推进且没有待核账订单的运行 SHALL 记录 `EXPIRED`. 已成单的运行保留订单, 未知订单由 B 的后台恢复服务使用原意图登记核账, 无须有效的 Agent 令牌或执行租约. 没有订单或未决订单意图时保留实际的下单或询价拒绝决定

#### Scenario: 买方重试已提交的授权控制

- **WHEN** 已提交的暂停, 恢复或撤销响应丢失后买方以原键重试
- **THEN** 控制请求 SHALL 按原方法和原登记版本恢复, 精确重试返回原定案响应
- **AND** 后台 SHALL 用原交易日志恢复未结算的控制, 独立更新授权状态, 保留采购定案

#### Scenario: 长证据历史下定案采购运行

- **WHEN** C 已定案且运行的证据历史超过单次域间响应上限
- **THEN** 协调器 SHALL 通过有界结果查询更新运行状态, 工作台可独立分页读取证据

#### Scenario: 有效任务收到暂时的订单拒绝

- **WHEN** 有效任务因授权暂时失效或当前策略限制而被拒绝下单
- **THEN** 工作台 SHALL 保留采购进度, 在授权恢复后接受继续执行或按现有资格改派. 已确定超出任务下单上限时终结本轮运行

### Requirement: 全角色统一 Agent 助手入口与 MCP 令牌中心

工作台 SHALL 为全部登录角色 (`admin`, `u`, `auditor`) 提供统一的"Agent 助手入口" (未挂载外部助手服务时优雅降级提示, 零阻塞手动操作) 与"MCP 接入与令牌中心", 支持展示本域 `/mcp` 端点地址, 当前角色可见工具清单, 签发/吊销本角色权限范围内的 Scoped MCP Token (`USER` 或管理员签发的 `ACTOR`) 以及一键复制标准 `mcp.json` 配置片段.

#### Scenario: 任意登录角色使用 MCP 接入中心与降级助手入口

- **WHEN** `admin`, `u` 或 `auditor` 登录工作台打开 MCP 接入中心创建或吊销 Token, 或在未配置 LLM 助手时打开 Agent 助手入口
- **THEN** 新建 Token 明文仅展示一次且服务端仅存哈希, 生成的 `mcp.json` 可供外部标准 MCP 客户端直接连接本域 `/mcp`; 越权申请超出本角色 Scope 的 Token 被拒绝
- **AND** 令牌弹窗提供本地演示的本域 CA 文件位置, 以及客户端信任库, `NODE_EXTRA_CA_CERTS` 和 `SSL_CERT_FILE` 的配置指引
- **AND** 未挂载外部助手时助手入口清晰展示降级提示与外部 MCP 接入指引, 全部手动操作与 B 域管理员协作派单队列视图完全不受影响

#### Scenario: 一个本域 Actor 不再具备签发资格

- **WHEN** 管理员读取 MCP 接入信息, 且一个本域 Actor 无权取得 Token
- **THEN** 接口 SHALL 省略该 Actor, 继续返回 USER 与其他合格 Actor 的作用域, 并报告真实的状态读取错误

#### Scenario: 同一页面内向助手追问

- **WHEN** 登录用户在当前助手页面已有成功对话时发送下一条消息
- **THEN** 浏览器 SHALL 按时间顺序附上最近四轮对话, 每条历史消息最多 4000 字符, 后端通过当前用户的临时 USER Token 将历史转发给助手

#### Scenario: 助手短暂不可用后恢复

- **WHEN** 助手状态查询或消息发送遇到暂时故障
- **THEN** 工作台 SHALL 保留已有输入并支持在原页面重新检查状态或重发消息

## MODIFIED Requirements

### Requirement: 三域复用独立构建的前后端

采购示范应用 (`apps/procurement` 与 `web/`) SHALL 提供分别构建的零 LLM 依赖前后端容器镜像, 使 A/B/C 用同一 Compose 模板和镜像独立启动. 前端采用 `node -> caddy` 多阶段构建, 支持 SPA 回退, 转发 `/api/*` 与 `/mcp` 并保持严格 CSP (`default-src 'self'`, 无 `'unsafe-inline'`). 浏览器请求经有 OpenAPI 契约的无版本号 `/api/*` 接口进入本域后端.

#### Scenario: 同一组镜像启动三域工作台

- **WHEN** 部署者在未提供任何 LLM 配置的情况下, 用相同前后端镜像摘要分别加载 A/B/C 的配置, 存储和凭据并启动三个实例
- **THEN** 每个工作台报告自己的域及就绪状态 (`/api/health/ready`), 各域用户在同一套界面中看到自己的数据和可用操作
- **AND** 切换后端地址或部署另一域无需重建前端镜像, 前后端交付物不含数据库, Fabric, 钱包或模型凭据, 静态资源与字体在严格 CSP 下离线加载正常

### Requirement: 浏览器会话绑定可信域身份和权限

工作台 SHALL 支持 A/B/C 域管理员, A 域采购主体 `U` 及 C 域审计员登录和退出. 后端将会话绑定本域已验证主体及获准操作 (含 B 域管理员查看协作派单队列与各角色管理自身 Scope MCP Token 的权限), 在读写时复核域, 角色与对象权限, 并对浏览器写操作强制 CSRF 防护.

#### Scenario: 三域管理员办理本域操作并核对原交易

- **WHEN** A/B/C 域管理员分别登录并提交本域管理写操作, 查看 B 域协作派单队列或签发/吊销本域 `ACTOR` MCP Token
- **THEN** 各工作台展示对应原 `operationId`, `txId` 与入块校验结果, 只有有效确认后显示生效, 重复提交同键同内容回到原操作

#### Scenario: 越权读写与无效会话被拒绝

- **WHEN** 未登录用户访问受保护数据, `U` 调用管理员写操作, 管理员请求他域对象, 或用户尝试签发超范围 MCP Token / 缺失 CSRF 发起写操作
- **THEN** 后端拒绝请求, 不披露私有对象或产生管理交易, 页面菜单权限与后端校验一致

#### Scenario: 采购员查找已确认运行

- **WHEN** 采购员查询自己的运行或按运行 ID, 任务 ID, 商品, 描述, 状态或授权模式筛选
- **THEN** 工作台 SHALL 在该采购员全部已确认运行上筛选, 按确认时间和运行 ID 倒序分页, 并提供较早运行的入口

#### Scenario: 任务登记有已确认的失败结果

- **WHEN** Fabric 日志记录原任务登记操作已失败
- **THEN** 运行 SHALL 保存 `FAILED` 步骤, 错误码与可用的原交易 ID, 此后不再调度该运行
- **AND** 尚未确定结果的原操作继续用同一键恢复, 遵循任务期限

#### Scenario: 采购员核对较早运行的决策

- **WHEN** 决策属于该采购员, 但对应运行不在分页列表内
- **THEN** 工作台 SHALL 依据决策的任务 ID 直接核对归属并允许读取, 对其他主体仍拒绝提供该决策

### Requirement: 工作台前端组件体系, 双主题与完整交互状态

工作台 Web 前端 SHALL 遵循 `web/AGENTS.md` 工程与视觉基线, 基于语义 Design Tokens 构建浅色/暗色双模式界面, 保持后端接口客户端与可选助手客户端分离. `AppShell` 承载登录, 管理, B 域派单队列, 采购表单与运行, 五类证据视图, 统一助手入口与 MCP 令牌中心, 保证完整状态反馈与 WCAG 2.2 AA 可访问性.

#### Scenario: 采购员在首条网关决定前查看已锚定额度

- **WHEN** 采购员查看已锚定授权且尚无网关决定的任务证据
- **THEN** 委托树 SHALL 展示从实际签发或已验证的收件材料中按链上摘要核对的额度
- **AND** RP 根委托尚未送达时, A 域可读取 C 域核对任务锚点后提供的额度摘要

#### Scenario: 浅色与暗色主题切换且无首屏闪烁

- **WHEN** 用户首次访问工作台或手动切换浅色/暗色主题后刷新页面
- **THEN** 页面在首屏渲染前通过符合严格 CSP 的外链初始化脚本应用 `dark` 类与 `color-scheme`, 无白屏闪烁
- **AND** 浅色与暗色模式下所有文本, 边框, 徽章与表格行均使用语义 token, 保持对比度与视觉层级清晰

#### Scenario: 完整状态矩阵, 响应式布局与键盘可访问性

- **WHEN** 用户在 320px, 768px, 1024px 与 1440px 视口宽度下分别经历加载, 空态, 错误态, 筛选分页, 采购表单提交与危险操作确认流程, 或仅用键盘操作主流程
- **THEN** 数据页面依次呈现 Skeleton, EmptyState 与带 `requestId`/`decisionId` 的 ErrorState, 筛选变化重置分页, 危险操作提供二次确认弹窗
- **AND** 各视口零横向溢出, 所有交互控件具备清晰的 `focus-visible` 焦点环与语义 ARIA 属性

### Requirement: 前端分层架构与 OpenAPI 单源契约

工作台前端 (`web/`) SHALL 按 `api/`, `domain/`, `hooks/`, `features/` 与 `pages/` 单向分层, 严禁在传输层混入中文 UI 文案, `sessionStorage` 或全局回调. 前端 DTO, 无版本号 `/api/*` 端点路径, 状态词典, 目录与错误码映射 SHALL 以 `apps/procurement/api/openapi.json` 为单一事实源同步核对.

#### Scenario: 前端契约与后端 OpenAPI 保持单源同步

- **WHEN** 运行前端契约与领域单元测试 (`mise run web:test`)
- **THEN** 前端类型, 无版本 `/api/*` 端点路径与规范错误码清单与 `apps/procurement/api/openapi.json` 一致, `src/domain/` 在零 React 依赖下独立通过测试

### Requirement: 一条命令交付可登录的三域工作台

系统 SHALL 提供 `mise run demo:up`. 即使操作者未提供任何 LLM 模型配置, 此命令 SHALL 完成隔离 Fabric 网络, 通用链码, 三域采购材料, 前后端镜像及三域工作台服务的准备并就绪. 若存在 `.local/agent.yaml`, `demo:up` SHALL 自动挂载独立 `grad-agent` sidecar 并向 `A1`, `B1`, `B2` 注入各自签发的 `ACTOR` Token. 未提供时正常就绪并输出后续挂载指引.

#### Scenario: 从空环境启动并核对三域入口

- **WHEN** 操作者在满足基础依赖 (无论是否提供 `.local/agent.yaml`) 且没有演示实例的主机运行 `mise run demo:up`
- **THEN** 任务经每域入口验证该域 CA, 请求 `/api/health/ready`, 核对 `ready=true` 及 `domainId`, 三域均通过后返回成功并输出账号, 口令位置, 根证书与 Agent/MCP 接入指引 (不含凭据明文)
- **AND** 若存在 `.local/agent.yaml`, 独立 `grad-agent` sidecar 同步就绪. 各 worker 的就绪探针通过本域 MCP 鉴权且能通过 `tools/list` 发现 `claim_task`, 探针只读工具列表

#### Scenario: 已挂载的 worker 无法认证或缺少认领权限

- **WHEN** 已配置的 worker 连接 MCP 失败, 令牌被拒绝或 `tools/list` 不包含 `claim_task`
- **THEN** 该 worker 无法通过健康检查. 启动命令不能返回就绪, `demo:status` 报告未就绪服务

#### Scenario: 启动前即可定位配置缺失或端口冲突

- **WHEN** 首次启动时缺少基础工具链/Docker 依赖, 提供的 `.local/agent.yaml` 格式非法, 或目标端口已由其他实例占用
- **THEN** 任务在创建演示服务前指出缺失项, 非法配置或冲突端口并以非零状态退出 (无 `.local/agent.yaml` 不视为缺失错误)

#### Scenario: 有一个域未就绪

- **WHEN** 部署过程中某域超时, HTTPS 证书校验失败或返回另一域的标识
- **THEN** 命令以非零状态指出失败域和阶段, 可用 `demo:status` 和 `demo:logs` 继续定位

### Requirement: 重复启动与中断恢复沿用实例身份

再次执行 `demo:up` 时, 系统 SHALL 核对演示归属, 部署标识, 密码学材料摘要 (`material_digest`, 严禁包含任何 LLM 配置或模型密钥) 及有效期. 完整有效部署复用原账本, 各域数据库, 口令和证书. 增删或修改 `.local/agent.yaml` SHALL 不触发 `material_digest` 冲突, 仅需重启独立 Agent 容器立即生效.

#### Scenario: 在就绪和中断两种状态下重跑

- **WHEN** 操作者对就绪实例修改 `.local/agent.yaml` 后重跑 `demo:up`, 或在某域启动中断后再次运行
- **THEN** 已完成的有效部署与账本/数据库/运行记录全部复用, 无 `material_digest` 冲突, 更新后的 Agent 配置立即生效
- **AND** 并发启动与清理有确定先后结果或返回实例忙反馈

#### Scenario: 旧实例的在线采购材料已过期

- **WHEN** 恢复实例时演示夹具已经超过记录的有效期
- **THEN** `demo:up` 返回非零状态, 报告到期时间及清理后重新部署的命令, 并保留旧账本和业务记录供复核

### Requirement: 默认停机保留现场并支持显式彻底清理

`mise run demo:down` SHALL 关闭独立 Agent sidecar, 三域工作台及其 Fabric 网络, 释放端口并保留数据. `mise run demo:clean` SHALL 一次关闭并删除该演示所属容器, 网络, 卷及生成目录并保留用户的 `.local/agent.yaml`. 两个操作 SHALL 可在模型服务不可用时正常执行.

#### Scenario: 停机后继续同一场演示

- **WHEN** 操作者在材料有效期内先运行 `demo:down`, 再运行 `demo:up`
- **THEN** 停机时端口释放, 恢复后部署标识, 浏览器 CA 和账号口令与停机前一致, 原运行及订单可按原 ID 查询

#### Scenario: 在其他实例并存时一键清理并重建

- **WHEN** 独立实验实例与演示实例并存, 操作者直接运行 `demo:clean`, 再次运行 `demo:clean`, 然后执行 `demo:up`
- **THEN** 两次清理均成功, 演示资源和生成私有文件已清除, 下一次部署得到新部署标识, 用户 `.local/agent.yaml` 与其他实例保持完好

#### Scenario: 对部分部署清理时出现故障

- **WHEN** 演示只创建了部分服务, 删除其中一个归属明确的资源时 Docker 返回失败
- **THEN** 清理以非零状态返回可定位的剩余资源, 修复后可重跑直至清空; 遇归属不明资源报告原因并保留

## REMOVED Requirements

### Requirement: 采购员确认结构化任务后派发智能体

**Reason**: 原需求强绑 A 域采购起点必须先经内嵌 LLM 文字对话生成草稿再确认, 与"起点表单直达, 中间流程独立 Agent 接力"的新设计冲突.
**Migration**: 迁移至新增的 `采购员表单直达发起任务与独立 Agent 接力执行` 与 `全角色统一 Agent 助手入口与 MCP 令牌中心` 需求.
