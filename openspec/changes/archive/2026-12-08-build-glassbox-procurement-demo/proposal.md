# Proposal

## Why

完成 `decouple-and-harden-auth-framework` 后, 底层框架已与采购业务及 Fabric 底座解耦, T/A/B/C 四节点实现了无跨库直读写的隔离运行. 但当前内嵌控制台 (`internal/web`) 仍停留在"纯运维观测"形态: 首屏信息偏向端口与拓扑列表, 既不能在页面发起或分步演练一笔真实的跨域委托采购 (导致审计与订单表初始全空), 也无法直观展示框架在采购每一步中完成的密码学核验与策略裁决细节; 同时, 控制台点击"轮换密钥"后缺乏重签凭证恢复入口会导致角色永久失效, 且每条 SSE 活动都直接触发全量链上观测查询. 本变更在不引入前端构建链, 不引入后端 LLM 子进程编排与复杂分布式核账的前提下, 将 `internal/web` 升级为极简轻量的**四泳道玻璃箱采购透视台**, 用最短链路讲清"采购业务流 + 框架做了什么".

## What Changes

- **玻璃箱四泳道主视图 (`internal/web/static`)**:
  - 将控制台首屏升级为直观的四泳道业务流程视图 (`A 域发起与委托` -> `Fabric 账本锚定与事件` -> `B 域隔离钱包与代理` -> `C 域准入网关与定案`), 清晰呈现一笔模拟采购如何穿过通用框架完成认证, 委托, 询价与下单.
  - 保留原有信任层级, 委托树, 风控列表, 活动流, Fabric 事件与 `mcp.json` 接入信息作为可折叠/切换的辅助观测区, 不喧宾夺主.
- **步进演练 + 外部 MCP 双驱动闭环 (`internal/web`, `internal/procurement`)**:
  - 控制台新增轻量采购演练入口 (从真实商品目录 `P1`/`P2` 读取商品与价格, 选择 `RESOURCE_PREAUTH`/`DOMAIN_AUTHORITY` 模式, 单笔上限与跳数), 支持**分步推进** (`1. 登记任务与委托` -> `2. B 域钱包询价` -> `3. B 域持报价下单`) 或一键完整跑通; 所有动作均通过各隔离域节点公开接口走真实 Fabric 链码与 HTTP 协议栈, 不在后端托管 LLM 子进程.
  - 在"已委托/已询价"与"下单"之间天然支持随时暂停并触发动态干预 (暂停/撤销委托, 改派 `B1`/`B2`, 切换任务风控, 停用域或轮换密钥), 直观观察下一跳请求如何被框架拦截.
  - 保持与外部标准 MCP 客户端 (Claude Code / Cursor / Pi) 的实时 SSE 联动: 外部 Agent 自主调用 A/B 节点 `/mcp` 时, 四泳道与证据面板同步亮灯刷新.
- **协议证据玻璃箱透视面板 (`internal/web`, `internal/procurement`)**:
  - 为每次决策与演示步骤提供脱敏的协议证据展开视图: 展示委托链逐跳收缩范围, SD-JWT 披露属性集合, `KB-JWT` 挑战绑定摘要 (`requestHash`/`chainHash`), `VerifyChainState` 区块号与缓存命中标志 (`cacheHit`), 三维耗时拆分 (`state_ms`/`crypto_ms`/`transaction_ms`), 当前风控与 OPA 裁决 (`code` + 业务 `reason`) 及成交回执.
- **管控补全与查询节流 (`internal/web`, `internal/procurement`)**:
  - 新增主体密钥轮换后重签凭证接口 (`POST /api/actors/{id}/reissue`). 签发者换钥后由 T 域重新认证, 再由所属域重签持有者凭证.
  - 实时快照保留首页决策和订单, 辅助区按游标查看更早记录.
  - 前端对高频 SSE 活动信号增加轻量防抖合并刷新 (约 200ms), 避免单次业务交互引发多次全量 `Observe` 链上查询风暴.
  - 继续严守零外部构建链 (`//go:embed`), 零新增 `go.mod` 依赖, 本地回环同源保护与零私钥/盐值/明文令牌泄露红线.

## Capabilities

### New Capabilities

### Modified Capabilities
- `embedded-demo-console`: 将内嵌控制台升级为四泳道玻璃箱采购透视台, 支持步进/一键采购演练与外部 MCP 双驱动联动, 协议与策略证据展开透视, 密钥轮换后重签凭证恢复及 SSE 节流刷新.

## Impact

- **受影响代码**: `internal/web/` (`server.go`, `server_test.go`, `static/index.html`, `static/app.css`, `static/app.js`), `internal/procurement/` (按需暴露只读目录查询与单步报价/下单/重签给 `Console` 窄接口, 不破坏域节点隔离与框架边界), `internal/lifecycle/` (装配 `Console` 回调).
- **审计链路**: 协议, 链码和 Fabric 保留失败对象与拒绝原因, 框架保存已验证的披露字段名, 策略提供结构化风控拒因, 存储支持控制台历史分页. 沿用既有依赖.
- **文档**: 同步更新 `docs/DESIGN.md` 第 4.1 节与 `README.md` 控制台使用说明.
