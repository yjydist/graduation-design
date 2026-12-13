# Design

## Context

动机见 [proposal.md](proposal.md). `decouple-and-harden-auth-framework` 已完成通用框架 (`internal/framework`) 与采购业务 (`internal/procurement`) 解耦, T/A/B/C 四节点通过独立 DB, 隔离钱包与本组织 Peer 运行. 当前 `internal/web/` 已具备零构建 `//go:embed` 单页服务, SSE `Hub` 与本地同源校验, 但缺乏业务流程主视角, 步进采购演练入口, 协议证据展开视图及换钥后重签恢复接口.

## Goals / Non-Goals

**Goals:**
- 用极简原生 HTML/CSS/JS (`//go:embed`, 零构建工具, 零新依赖) 把控制台重塑为"四泳道玻璃箱采购透视台", 让观看者在首屏 10 秒内看懂"买商品的故事"以及"授权框架在每一步具体做了什么".
- 支持"页面步进/一键演练"与"外部真实 MCP 客户端"双驱动, 两者走完全同一套隔离域节点 HTTP + Fabric 链路.
- 补齐"换钥后重签凭证"恢复闭环与前端 SSE 防抖合并刷新.

**Non-Goals:**
- 不引入 React/Vue/Node.js 构建链或任何新 `go.mod` 依赖.
- 不在后端托管 LLM 子进程 (`pi` / OpenAI SDK), 不做多账号登录系统或异步派单补偿核账队列.
- 保持原有授权裁决和信任边界. 新增的审计字段仅传递公开的拒绝原因与已验证披露字段名.

## Architecture Overview

```mermaid
flowchart TB
    UI["internal/web 玻璃箱四泳道页面 (//go:embed)"]
    API["internal/web HTTP/SSE (本地同源校验, 仅调用 Console 窄接口)"]
    Scene["internal/procurement.Scene (跨节点 HTTP 门面, 零私钥泄露)"]
    NodeA["Node A (任务/委托/A-MCP)"]
    NodeB["Node B (隔离钱包/B-MCP)"]
    NodeC["Node C (准入网关/采购插件/审计)"]
    Fabric["Fabric 3.1.5 + RegistryChanged"]
    UI --> API --> Scene
    Scene --> NodeA --> Fabric
    Scene --> NodeB --> NodeC --> Fabric
```

## Decisions

### 1. 界面布局: 首屏聚焦"四泳道玻璃箱", 运维拓扑退居辅助抽屉
- **决策**: 首屏分为上下两大块, 并配可切换的"运维与管控"辅助区:
  - **上部 (采购控制台 + 四泳道流程图)**: 顶部提供精简的发起栏 (选择模式 `RESOURCE_PREAUTH`/`DOMAIN_AUTHORITY`, 商品 `P1 800元`/`P2 1200元`, 单笔上限默认 1000 元, 跳数默认 3 跳, 代理 `B1`/`B2`), 提供 **分步按钮** (`1. 创建委托` -> `2. B 询价` -> `3. B 下单`) 与 **一键演练** 按钮. 下方以四列泳道 (`A 域: 委托签发` -> `Fabric: 账本与事件` -> `B 域: 钱包与出示` -> `C 域: 网关与定案`) 动态亮起当前采购单所处阶段与最近状态.
  - **中部 (动态干预条 + 协议证据玻璃箱抽屉)**: 紧贴泳道提供常用一键干预按钮 (挂起/恢复/撤销当前任务父委托, 改派 `B1<->B2`, 切换任务风控 `NORMAL`/`ELEVATED`/`BLOCKED`, 停用/恢复 B 域, 轮换/重签 B1 密钥), 让演示者在"已询价"与"下单"之间一键注入故障. 右侧/下方点击任意决策或当前步进结果, 展开脱敏协议透视卡: 委托链摘要与单笔上限, SD-JWT 披露字段 (`domain`, `role` 等), `KB-JWT` 绑定的 `requestHash`/`chainHash`, `VerifyChainState` 区块号与 `cacheHit`, `state_ms`/`crypto_ms`/`transaction_ms` 条形拆解, 以及最终 `code`/`reason` 与订单号.
  - **辅助标签页 (拓扑, 审计表, Fabric 事件与 MCP 接入)**: 完整保留现有信任层级 (含每个非 T 主体的"轮换密钥"与"重签凭证"成对按钮), 完整委托树 SVG, 决策与订单全量表, 实时活动流, 以及 `mcp.json` 路径与各节点端点说明.
- **理由**: 相比"伪装成只登录 A 的黑盒商城", 玻璃箱四泳道既讲清楚了采购业务流, 又把框架的密码学核验, Fabric 快照与 OPA 动态控制完全透明地呈现在眼皮底下, 且无需为"跨进程聚合黑盒状态"写复杂编排代码.

### 2. 扩展极简 `Console` 窄接口 (`internal/web/server.go`)
- **决策**: `web.Console` 通过 `procurement.Scene` 执行采购和观测操作. 节点, 钱包与存储通过各域适配器隔离.
  - `Catalog() []procurement.CatalogItem` (返回公开商品目录 `P1`/`P2` 名称与分价格, 随 `GET /api/state` 一并返回).
  - `Quote(ctx, actor, task, product, quantity) (procurement.Execution, error)` -> 映射 `POST /api/demo/quote`.
  - `Order(ctx, actor, task, quoteID) (procurement.Execution, error)` -> 映射 `POST /api/demo/order`.
  - `ReissueIdentity(ctx, actor) error` -> 映射 `POST /api/actors/{id}/reissue`. 持有者重签有效期为 24 小时. 签发者换钥恢复由 T 按原有范围重新认证, 所属域逐个为持有者签发凭证, 供新委托引用.
  - `AuditHistory(ctx, section, before)` -> 映射 `GET /api/history/{section}`. 快照返回决策与订单的首页. 历史按 SQLite 写入顺序分页, 游标指向下一页首条记录, 新插入记录不会改变已读取的历史页.
- **安全边界**: `POST /api/demo/quote` 与 `POST /api/demo/order` 复用现有同源校验中间件 (`Sec-Fetch-Site: same-origin` + 本地回环 `Origin` + `application/json`), 且仅返回脱敏后的 `quoteId`/过期时间/金额/决策证据摘要与 `orderId`, 绝不返回私钥, 盐值或原始签发令牌.
- **理由**: `Scene.Quote`, `Scene.Order` 与 `Scene.IssueIdentity` 本身已通过 `Peers` HTTP 客户端走真实 B->C 网关与对应域节点, 零重复代码, 且严格遵守 `architecture_test.go` 的单向依赖边界.

### 3. 前端 SSE 合并防抖刷新
- **决策**: 在 `internal/web/static/app.js` 中对 SSE `activity` 回调引入约 200ms 的定时器防抖 (`scheduleRefresh`), 并附带简单的并发去重标志 (`refreshInFlight` + `refreshQueued`), 确保一次完整下单触发的 3-5 条连续日志事件 (`[B-MCP]`, `[C-GATEWAY]`, `[FABRIC-EV]`) 只合并为 1-2 次 `GET /api/state` 请求, 消除链上查询放大.
- **理由**: 减少对 Fabric Peer `Evaluate` 的冗余查询. 本地写操作期间可以刷新审计. 最新决策在操作完成后的刷新中同步到泳道, 步进控件继续使用本地任务和报价.

## Risks / Trade-offs

- **[Risk] 步进演示中报价 30 秒过期, 讲解或动态干预时间稍长再点下单会触发 `QUOTE_EXPIRED`** -> **Mitigation**: 页面在"已询价"步骤卡片上显示 30 秒倒计时提示, 过期后既可顺势展示框架对过期报价的实时拦截 (SG5), 也可一键重新询价再下单.
- **[Risk] `internal/web/static/app.js` 体积变大导致难以阅读** -> **Mitigation**: 保持原生单文件极简 DOM 更新与清晰分区注释, 控制前端 JS 总量在合理可读范围 (约 550-750 行), 不手写微型前端框架.
