# Design: Embedded Demo Console

## Context

参见 `proposal.md` 中的动机与范围. 当前系统已经收敛为单一 Go 模块 (`go.mod`), 运行时由 `grad serve --name <instance>` 单一后台进程托管:
- `T`, `A`, `B`, `C` 四个本地回环 HTTP 服务监听在 `HTTPBase + 0..3`;
- `A` 域与 `B` 域挂载标准 Streamable HTTP MCP 入口 (`/mcp`), 供 Claude Code / Cursor 等外部现成 Agent 直连;
- `C` 网关订阅 Fabric `network.ChaincodeEvents(ctx, "authregistry")`, 并在 `serve.log` 中以 `slog` 结构化输出 `[FABRIC-EV]`, `[A-MCP]`, `[B-MCP]`, `[C-GATEWAY]` 实时活动日志.

核心约束:
1. 必须保持 `internal/protocol/architecture_test.go` 的严格单向依赖边界, 不允许核心包依赖 UI 或新增第三方 Go/Node 依赖.
2. 私钥与 `tokens.env` 必须继续封闭在后端本地钱包内, 不暴露给浏览器.
3. 论文性能实验 (`grad exp`, 使用 `ephemeral` 临时实例) 必须不受控制台影响.

## Goals / Non-Goals

**Goals:**
- 以零前端构建工具链, 零新增 `go.mod` 依赖的方式, 在单一 `build/grad` 二进制内提供实时观测与动态管控 Web 控制台.
- 采用"单一聚合快照 (`GET /api/state`) + SSE 信号 (`GET /api/stream`)"架构, 消除前端复杂状态管理, 使外部 MCP 客户端调用, CLI 操作与网页管控操作都能毫秒级反映在界面上.
- 保持 `T/A/B/C` 协议域端口纯净, 将控制台隔离在独立回环端口 (`HTTPBase + 4`).

**Non-Goals:**
- 不提供内置 LLM 聊天框, 不提供网页侧模拟询价/下单执行按钮 (业务执行统一由外部 Agent 经 MCP 或 CLI 完成).
- 不引入 Node.js, Vite, React/TypeScript, 多页面路由, 用户登录鉴权系统或前后端契约代码生成.
- 不修改链码接口, 协议签名格式, OPA 策略规则或 MCP 工具定义.

## Decisions

### Decision 1: 独立第 5 回环端口 (`HTTPBase + 4`) 且仅对持久化实例启用
- **选择**: 保持 `Instance.Ports()` 仅返回 `T/A/B/C` 四个协议域端口, 新增 `Instance.ConsolePort()` 返回 `HTTPBase + 4`; `Manager.reserve()` 每次预留 5 个连续空闲端口 (`HTTPBase..HTTPBase+4`). `App.Serve()` 仅在 `!app.Instance.Ephemeral` 时启动第 5 个监听, `Manager.ready()` 同步检查该端口的 `/health` 与 `X-Grad-Instance` 头.
- **理由**: `service.LocalDIDs` 直接使用 `Instance.Ports()` 作为 DID 解析允许端口白名单, 分离 `ConsolePort()` 可确保控制台端口绝不会被当作合法 DID 域; 跳过 `ephemeral` 实例保证 `grad exp` 性能基线零额外开销.
- **替代方案**: (1) 将控制台挂在 `C` 域 HTTP 服务下: 会污染协议域路由并混淆安全边界; (2) 独立子命令 `grad ui`: 独立进程无法直接接入 `grad serve` 内的实时 `ChaincodeEvents` 与 `MCP/Gateway` 事件流, 只能退化为轮询且多占一个终端.

### Decision 2: 零构建 `//go:embed` 原生单页 + 单一快照 API + SSE 推流
- **选择**: 新增 `internal/web` 包, 内嵌 `static/index.html`, `static/app.css`, `static/app.js` 三个原生文件 (无外部 CDN). 后端只暴露:
  - `GET /health` (探活)
  - `GET /` 与 `GET /static/*` (静态资源)
  - `GET /api/state` (全系统聚合只读快照)
  - `GET /api/stream` (SSE 实时活动流)
  - 6 个窄管控接口 (`POST /api/grants/{id}/status`, `POST /api/tasks/{id}/risk`, `POST /api/tasks/{id}/replace`, `POST /api/tasks`, `POST /api/domains/{domain}/status`, `POST /api/actors/{actor}/rotate`).
- **理由**: 任何途径触发的状态变更都会向 SSE 推送一条轻量 `activity` 事件, 前端防抖调用一次 `GET /api/state` 全量重绘 DOM/SVG 拓扑, 彻底消灭前端缓存一致性与多接口拼装复杂度.
- **替代方案**: (1) `html/template` + HTMX: SVG 委托树重绘与实时活动流追加反而更绕且仍需内嵌 HTMX 库; (2) 精简 Vite SPA: 重新引入双工具链与构建维护成本.

### Decision 3: 通过 `slog.Handler` 旁路桥接实时活动流, 零侵入 `mcp` 与 `gateway`
- **选择**: 在 `internal/lifecycle/app.go` 启动持久化实例的 `App.Serve()` 时, 用轻量 `slog.Handler` 包装原有 `stderr` logger, 将带有 `[FABRIC-EV]`, `[A-MCP]`, `[B-MCP]`, `[C-GATEWAY]` 标签的日志记录转为结构化 `web.Activity` 推送给内存 `web.Hub` (维护容量有界的近期活动环形缓冲, 如 64 条, 并向在线 SSE 订阅者非阻塞广播); 控制台自身的写操作完成后同样向 `Hub` 发送通知.
- **理由**: `internal/mcp` 与 `internal/service/gateway.go` 无需增加任何回调参数或反向依赖; 无浏览器连接时仅做常数时间环形缓冲写入, 零额外 goroutine 与网络开销.
- **替代方案**: 修改 `Gateway` 与 `mcp.Handler` 签名注入事件总线: 增加跨包耦合且与 `serve.log` 日志记录重复.

### Decision 4: 在 `internal/service` 提供只读 `Observe` 聚合方法以隐藏账本键格式
- **选择**: 在 `internal/service` 新增 `Cluster.Observe(ctx) (Observation, error)` 只读方法, 统一读取 `T/A/B/C` 域状态, 10 个主体 DID 与 `KeyVersion`, 任务列表及对应委托树/风控等级, C 网关近期决策与成交订单. `internal/web` 仅定义窄 `Console` 接口, 由 `internal/lifecycle` 将 `Cluster`, `Gateway.EventLog` 与脱敏后的 `Instance`/`MCP` 元信息适配注入.
- **理由**: 遵循深度信息隐藏原则, 账本键前缀 (`domain/`, `identity/`, `grant/`, `task/`) 严格收敛在 `internal/service` 内部, `internal/web` 不直接访问 `Ledger` 或 `store`.
- **替代方案**: 在 `internal/web` 或 `internal/lifecycle` 中直接拼接账本键调用 `Ledger.Read`: 会造成协议存储细节泄漏到外层.

### Decision 5: 本地回环同源防护替代登录系统
- **选择**: 控制台仅绑定 `127.0.0.1`, 且绝不在响应中返回私钥或 `tokens.env` 明文 (MCP 接入面板仅显示 `mcp.json` 路径及 `A1/B1/B2` 端点 URL). 所有 `POST /api/*` 写操作要求 `Content-Type: application/json`, 校验 `Sec-Fetch-Site` (若存在必须为 `same-origin`) 与 `Origin` (若存在必须匹配当前回环 `Host`), 拒绝跨站请求.
- **理由**: 本地单人演示台引入登录页会显著拖慢答辩操作流畅度; 同源头 + JSON Content-Type 校验足以阻止浏览器跨站请求伪造 (CSRF).

### Decision 6: SSE 长连接与优雅关闭
- **选择**: 控制台 `http.Server` 设置 `ReadHeaderTimeout: 5s`, `IdleTimeout: 60s`, 显式不设 `WriteTimeout` (保持 `0`) 以免切断 SSE 长连接; SSE 处理函数监听 `r.Context().Done()` 与 `hub.Done()` 并在 20s 间隔发送 `: ping` 心跳. `App.Serve()` 退出时先调用 `hub.Close()` 主动关闭全部活跃 SSE 流, 再执行 `server.Shutdown(shutdownCtx)`.
- **理由**: 防止 `grad down` / `SIGTERM` 因浏览器保持 SSE 长连接而卡住直至关闭超时.

## Risks / Trade-offs

- [并发多实例旧元数据端口区间为 4 个, 新逻辑预留 5 个] -> `Manager.reserve()` 读取已存在实例时按 5 个端口计入已用表 (并跳过被其他进程占用的端口), 对存量 `demo` 实例若 `+4` 端口空闲可直接复用, 若冲突则提示重建或显式报错.
- [高频事件 (如脚本化批量操作) 触发 SSE 频繁刷新] -> 前端对收到的 `activity` 事件做 150ms 防抖合并后再请求 `GET /api/state`, 同时实时活动条即时追加事件文本, 兼顾顺滑与低负载.
- [账本或 Fabric 节点暂时不可用 (如容错演练 `scenario fault` 期间)] -> `GET /api/state` 对部分域/链上读取失败进行降级标记 (返回错误提示与本地已缓存的 SQLite 决策/订单/事件), 不让整个页面白屏.
- [控制台写操作失败 (如乐观锁版本冲突或重复吊销)] -> 后端透传规范 `protocol.Error` 码与 HTTP 状态映射, 前端以轻量 toast 展示规范码并自动刷新最新状态.

## Migration Plan

- 纯增量内部重构与新包引入, 无需数据迁移.
- 现有 `grad up`, `grad down`, `grad destroy`, `grad inspect`, `grad scenario`, `grad exp` 命令参数与行为保持兼容; 持久化实例重新 `grad up` 后即自动开启控制台并在终端摘要输出地址.
- 如需回滚, 移除 `internal/web` 及 `lifecycle`/`cmd/grad` 挂载点即可恢复原 4 端口行为, 不影响任何持久化 SQLite 或链上数据格式.
