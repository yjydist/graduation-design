# embedded-demo-console Specification

## Purpose

提供单一 Go 二进制内嵌的本地回环演示观测与管控 Web 控制台, 零外部构建依赖地实时呈现跨组织信任层级, 动态委托树, 风控策略, 外部 MCP 工具调用, Fabric 链码事件与 C 网关决策审计, 并提供轻量链上与风控管控操作.

## Requirements

### Requirement: 单一 Go 二进制内嵌的零构建本地回环控制台
系统 SHALL 通过独立外层适配器包 (`internal/web`) 与 Go `//go:embed` 内嵌原生单页前端资产, 无需 Node.js, 前端打包链或新增 `go.mod` 依赖即可在持久化演示实例的独立回环端口 (`127.0.0.1:<HTTPBase+4>`) 提供四泳道玻璃箱采购透视台 (`A 域委托` -> `Fabric 账本` -> `B 域钱包代理` -> `C 域网关定案`). 透视台不内置 LLM 聊天框或托管模型子进程, 支持步进或一键触发真实协议采购演练并与外部 MCP 客户端联动.

#### Scenario: 访问持久化演示实例的嵌入式控制台
- **WHEN** 用户启动持久化演示实例并请求 `http://127.0.0.1:<ConsolePort>/`
- **THEN** 服务端直接返回内嵌单页 HTML 与静态样式/脚本资源, 无需外网 CDN 即可完整渲染四泳道玻璃箱采购透视台与可折叠辅助运维面板

#### Scenario: 控制台不向浏览器暴露私钥或 MCP 令牌明文
- **WHEN** 浏览器请求控制台页面与 `GET /api/state` 聚合状态接口
- **THEN** 响应仅包含脱敏的实例端口, `mcp.json` 路径, `A1`/`B1`/`B2` MCP 端点 URL, 商品目录与脱敏协议观测数据, 不包含任何私钥, 盐值或 `tokens.env` 明文令牌

### Requirement: 单一全系统只读聚合快照接口
控制台 SHALL 提供单一只读聚合接口 (`GET /api/state`), 返回商品目录, `T`/`A`/`B`/`C` 域链上状态, 10 个主体 DID 与密钥版本, 最多 20 条任务摘要与当前风控等级, C 网关决策与成交订单的首页, 近期 Fabric `RegistryChanged` 事件与实时活动缓冲. 决策包含规范码, 已记录的 `reason`, `failedObject`, `blockNumber`, `cacheHit`, `requestHash`, `chainHash` 及三维耗时. `verifiedDisclosures` 只记录逐笔验证通过的 SD-JWT 披露字段名. 辅助区 SHALL 用 `tasksBefore` 翻阅任务, 通过 `GET /api/tasks/{id}` 按需读取单个任务的委托树和完整约束. 查询 SHALL 在访问账本前按任务筛选委托记录. 辅助区 SHALL 通过 `GET /api/history/{section}` 按游标浏览完整审计和订单历史.

#### Scenario: 一次请求获取完整系统观测状态
- **WHEN** 浏览器加载页面或收到变更信号后请求 `GET /api/state`
- **THEN** 服务端返回 `200 OK` JSON 快照, 完整覆盖商品目录, 信任层级, 任务状态与金额上限, 任务风控, 网关决策三维耗时与协议证据字段, 订单及链码事件

#### Scenario: 账本瞬时不可用时优雅降级返回错误说明
- **WHEN** Fabric 共识暂时不可用导致链上状态读取失败, 浏览器请求 `GET /api/state`
- **THEN** 服务端返回结构化降级状态或清晰错误信息而不崩溃进程, 前端保留既有可观测信息并展示异常提示

#### Scenario: 翻阅超过首批快照范围的审计和订单
- **WHEN** 用户在决策或订单辅助面板沿游标查看早期记录, 且同时有新记录写入
- **THEN** 当前历史页保持稳定, 用户可依序访问更早记录直到最旧一条

#### Scenario: 持久化实例含大量历史任务

- **WHEN** 操作者打开控制台
- **THEN** 状态响应包含有限任务页, 旧任务可分页访问, 委托查询不扫描其他任务的账本记录.

### Requirement: 实时 SSE 活动流与外部 MCP 联动刷新
控制台 SHALL 提供 Server-Sent Events 接口 (`GET /api/stream`), 实时推送观测到的 `[FABRIC-EV]`, `[A-MCP]`, `[B-MCP]`, `[C-GATEWAY]` 与控制台管控活动事件, 使外部现成 Agent 通过 MCP 执行采购或页面步进演练时四泳道与证据面板自动同步刷新. 前端 SHALL 从首条待处理 SSE 活动开始计时, 合并这段时间内的事件再触发 `GET /api/state`, 避免高频查询风暴; 当服务优雅停止时服务端 SHALL 主动关闭活跃 SSE 流.

#### Scenario: 外部 Agent 通过 MCP 调用采购工具触发页面实时联动
- **WHEN** 外部 MCP 客户端向 `B` 域 `/mcp` 发起 `request_quote` 或 `create_order` 调用且浏览器已订阅 `GET /api/stream`
- **THEN** 控制台通过 SSE 实时推送对应的 MCP 与网关活动记录, 浏览器合并活动后刷新 `GET /api/state` 并点亮对应泳道与最新决策证据

#### Scenario: 本地管控期间收到外部决策
- **WHEN** 页面在本地写操作尚未完成时通过 SSE 读到新的外部 MCP 决策
- **THEN** 本地操作完成并刷新时, 泳道与证据面板同步到最新决策

#### Scenario: 链上委托变更事件触发实时推送与优雅断流
- **WHEN** Fabric 链码提交 `RegistryChanged` 事件或实例收到 `SIGTERM` 停止信号
- **THEN** 链码事件实时推送到已连接 SSE 客户端; 收到停机信号时全部 SSE 连接在关停超时前干净关闭

### Requirement: 本地同源受保护的轻量动态管控操作
控制台 SHALL 提供本地同源受保护的写接口 (`application/json` 且校验 `Sec-Fetch-Site` 与 `Origin`), 覆盖委托状态变更 (`POST /api/grants/{id}/status`), 原子改派 (`POST /api/tasks/{id}/replace`), 新建任务 (`POST /api/tasks`), 任务风控切换 (`POST /api/tasks/{id}/risk`), 域状态切换 (`POST /api/domains/{id}/status`), 主体密钥轮换 (`POST /api/actors/{id}/rotate`), 密钥轮换后重签身份凭证 (`POST /api/actors/{id}/reissue`), 以及步进采购演练 (`POST /api/demo/quote` 与 `POST /api/demo/order`).

#### Scenario: 通过控制台吊销委托并实时观察链上与拓扑更新
- **WHEN** 浏览器在同源页面发起 `POST /api/grants/{id}/status` 将某委托置为 `REVOKED`
- **THEN** 后端通过对应域隔离节点提交链上吊销交易, 返回成功状态并通过 SSE 推送事件, 委托树节点状态即时更新为已吊销

#### Scenario: 拒绝跨站来源的控制台写请求
- **WHEN** 请求携带非本地同源的 `Origin` 或非 `same-origin` 的 `Sec-Fetch-Site` 头调用控制台 `POST /api/*` 接口
- **THEN** 服务端拒绝执行并返回 `403 Forbidden` 与规范拒绝码 `UNAUTHORIZED`

#### Scenario: 页面步进采购并在询价与下单之间动态干预
- **WHEN** 用户在四泳道页面按序执行新建采购委托与 B1 询价, 随后触发撤销委托或升高风控, 再点击执行下单
- **THEN** 询价成功锁定报价并展示实际验证通过的披露字段. 升高风控后下单返回 `POLICY_DENIED` 和 `TASK_RISK_ELEVATED`. 撤销父委托后下单返回 `ANCESTOR_INACTIVE`, 原因为 `REVOKED`, 同时标明父委托和拦截阶段

#### Scenario: 轮换主体密钥后通过页面一键重签恢复身份
- **WHEN** 用户在控制台对主体 B1 执行 `POST /api/actors/B1/rotate`, 随后调用 `POST /api/actors/B1/reissue`
- **THEN** 轮换后旧凭证触发 `KEY_VERSION_STALE`, 重签新版本身份凭证后 B1 在新任务或有效委托下恢复正常访问

#### Scenario: 轮换域签发者密钥后恢复域内持有者凭证
- **WHEN** 用户轮换 B 域签发者 IB 的密钥, 再执行重新认证和重签
- **THEN** T 为当前签发者版本延续原有披露范围, B 为域内持有者重签身份凭证. 重试可复用已成功登记的认证与凭证. B1 和 B2 可在引用新凭证的委托下完成采购

### Requirement: 实例操作者凭据保护控制台写操作

控制台 SHALL 在同源检查之外验证该实例的操作者凭据. 操作端 CLI SHALL 提供会话入口.

#### Scenario: 本机进程缺少操作者凭据

- **WHEN** 本机进程发起控制台写请求且未提供有效凭据
- **THEN** 服务端返回 `UNAUTHORIZED`, 不执行写操作.

### Requirement: 任务标识与详情查询

采购场景和控制台创建任务 SHALL 拒绝 `.` 和 `..`, 并通过查询参数支持读取已有此类标识的详情.

#### Scenario: 点路径任务标识

- **WHEN** 操作者创建点路径标识的任务
- **THEN** 返回 `INVALID_SCHEMA`, 不提交账本.

### Requirement: 持续活动下可读观测

持续活动 SHALL 允许控制台刷新观测. 单次刷新 SHALL 保持至多一个观测请求在途. 订单历史 SHALL 使用只读查询.

#### Scenario: 连续收到活动
- **WHEN** 相邻活动间隔持续短于刷新延迟
- **THEN** 控制台仍发起观测刷新

### Requirement: 报价与观察一致性

控制台 SHALL 在切换商品时作废旧报价. 总览仅返回任务摘要, 事件读取失败 SHALL 标注缺失.

#### Scenario: 商品切换
- **WHEN** 获得 P1 报价后切换至 P2
- **THEN** 重新询价前不能下单.

### Requirement: 按创建参数重试采购任务

任务创建 SHALL 拒绝与已有任务或委托路径不匹配的重试. 采购方权威模式 SHALL 至少两跳.

#### Scenario: 以现有任务 ID 提交不同额度

- **WHEN** 操作者重新提交任务 ID 并改变签名额度
- **THEN** 返回 STATE_CONFLICT, 原任务保持原有额度.

### Requirement: 创建任务前检查派生标识长度

采购任务创建 SHALL 在账本写入前检查 UTF-8 ID 字节数, 为后续委托和改派的派生 ID 预留空间.

#### Scenario: 超长任务 ID

- **WHEN** 提交的任务 ID 超过 236 字节
- **THEN** 返回 INVALID_SCHEMA, 不登记任务.

### Requirement: 统一改派与重试
控制台 SHALL 独立展示委托树当前任务的到期时间和过期提示. 两个改派入口 SHALL 为当前任务同步新买家和叶委托, 旧报价保留原买家. 未知提交和待交付复用操作 ID. 确认未登记且签名密钥过旧的操作返回 STATE_CONFLICT 并结束重试.

#### Scenario: 委托树改派
- **WHEN** 在委托树中将演练任务从 B1 改派给 B2
- **THEN** 新询价由 B2 发起, 旧报价仍由 B1 提交

#### Scenario: 换钥后终止未登记的旧签名
- **WHEN** 改派提交前中断, 目标主体换钥, 重试的旧签名被拒且账本确认没有该委托
- **THEN** 返回操作 ID 和 STATE_CONFLICT, 下次新操作使用新 ID

### Requirement: 历史区块与控制台回执

控制台 SHALL 分别显示决策观测区块和登记事件本身的区块. 成功响应 SHALL 经 JSON 解析和必要字段检查后才能更新对应本地状态.

#### Scenario: 决策发生后撤权
- **WHEN** 决策观测到区块 10, 同任务最新撤销事件发生在区块 11
- **THEN** 观测值为 10, 撤销事件注明区块 11.

#### Scenario: 响应中断或回执不全
- **WHEN** HTTP 成功响应正文损坏, 必要回执字段缺失, 披露字段或决策耗时格式无效, 或操作, 数量, 金额与请求或决策不符
- **THEN** 控制台报告错误, 保留已有快照和有效回执, 一键演练遇到无效询价回执时停止下单.

#### Scenario: 活动或委托记录不完整
- **WHEN** 成功响应中活动缺少有效时间, 委托深度, 修订号, 权限集合或金额上限无效, 或任务摘要混入委托列表
- **THEN** 保留上次可用快照和对应缓存, 后续合法响应能正常刷新.

#### Scenario: 任务翻页失败后重试
- **WHEN** 向任一方向翻阅任务时响应损坏, 下一页游标超出正整数 int64 范围或未严格递减, 或服务报告任务页不可用
- **THEN** 当前任务页和分页位置保持不变, 重试成功后可一次返回原页.

#### Scenario: 写入或读取超出安全整数范围的金额
- **WHEN** 控制台创建或改派的金额上限不在 1 至 9007199254740991 分之间
- **THEN** 调用采购场景前返回 INVALID_SCHEMA. 已有超限任务的金额标为不可用, 同页其他任务仍能正常刷新.
