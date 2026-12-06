# Tasks

## 1. 服务层观测聚合与架构依赖守卫

- [x] 1.1 在 `internal/service` 中新增只读聚合方法 `Cluster.Observe(ctx)` 及领域观测结构体 (`Observation`, `DomainSummary`, `ActorSummary`, `TaskSummary`), 封装域状态, 10 个主体 DID 与密钥版本, 任务风控/委托树, C 网关决策与成交订单读取, 并在 `internal/service` 单测中验证正常聚合与账本不可用降级行为 (`go test ./internal/service/...`)
- [x] 1.2 在 `internal/protocol/architecture_test.go` 中将 `internal/web` 加入静态依赖边界表 (仅允许 Go 标准库, `grad/internal/protocol` 与 `grad/internal/service`), 并运行 `go test ./internal/protocol/...` 验证守卫生效

## 2. 嵌入式控制台后端 (`internal/web`)

- [x] 2.1 创建 `internal/web/hub.go`, 实现带容量有界近期活动缓冲 (64 条) 的非阻塞 SSE 广播中心 (`Hub`), 支持心跳保活与 `Close()` 主动断流, 并编写并发发布/订阅/关闭单测 (`go test -race ./internal/web/...`)
- [x] 2.2 创建 `internal/web/server.go`, 定义窄 `Console` 接口并实现 `Handler` (`GET /health`, `GET /`, `GET /static/*`, `GET /api/state`, `GET /api/stream` 与 6 个管控写接口: 委托状态, 原子改派, 新建任务, 任务风控, 域状态, 密钥轮换), 落实 `application/json` + 同源 `Origin`/`Sec-Fetch-Site` 写校验且不输出私钥或 `tokens.env` 明文, 并补充 HTTP 单测覆盖正常状态, 规范错误映射与跨站拒绝 (`403 UNAUTHORIZED`) (`go test -race ./internal/web/...`)

## 3. 原生零构建单页前端 (`internal/web/static/`)

- [x] 3.1 在 `internal/web/static/` 中编写零外部依赖原生 `index.html`, `app.css`, `app.js` 并通过 `//go:embed` 嵌入 `internal/web`, 实现一屏四区布局: 顶部实例/MCP 接入概览, 左侧信任层级与 SVG 实时委托树及行内管控按钮, 右侧任务风控切换与 MCP/Fabric 实时活动流 (SSE 订阅 + 150ms 防抖刷新 `/api/state`), 底部 C 网关决策审计 (含三维耗时条与证据展开) 及订单表, 不含 LLM 聊天框或询价/下单执行按钮; 通过 `go test ./internal/web/...` 验证嵌入资源路由与静态响应头正确

## 4. 实例生命周期接入与 CLI 输出

- [x] 4.1 更新 `internal/lifecycle/manager.go` 与 `internal/lifecycle/process.go`: 保持 `Instance.Ports()` 仅返回 `T`/`A`/`B`/`C`, 新增 `Instance.ConsolePort()` 返回 `HTTPBase + 4`, 将 `Manager.reserve()` 端口预留区间扩为 5 个, 在 `Manager.ready()` 中对非 `ephemeral` 实例同步探测控制台 `/health`; 补充 `internal/lifecycle/manager_test.go` 验证 5 端口隔离分配与 `LocalDIDs` 白名单隔离 (`go test ./internal/lifecycle/...`)
- [x] 4.2 更新 `internal/lifecycle/app.go`: 在 `App.Serve()` 中为非 `ephemeral` 实例启动第 5 个本地回环 HTTP 监听 (`WriteTimeout: 0`), 通过轻量 `slog.Handler` 旁路将 `[FABRIC-EV]`, `[A-MCP]`, `[B-MCP]`, `[C-GATEWAY]` 日志桥接到 `web.Hub`, 并在退出路径先关闭 `Hub` 再优雅停机; 保持 `ephemeral` 实例不启控制台; 补充单元或集成测试验证 `ephemeral` 不监听控制台及 SSE 停机不阻塞 (`go test ./internal/lifecycle/...`)
- [x] 4.3 更新 `cmd/grad/main.go` 使 `grad up` 对持久化实例输出控制台访问地址 (`控制台 http://127.0.0.1:<port>`), 并同步更新 `README.md` 与 `docs/DESIGN.md`/`docs/IMPLEMENTATION.md` 中关于控制台入口与边界的说明; 通过 `go test ./cmd/grad/...` 与 `mise run build` 验证构建与输出正确

## 5. 全量离线检验与真实实例端到端验收

- [x] 5.1 运行 `mise run test` 与 `mise run build`, 确认全仓离线单测, 依赖边界守卫与单二进制构建全部通过且 `go.mod` 无新增外部依赖
- [x] 5.2 在独立隔离实例 (`grad up --name <verify-console>`) 上端到端验证控制台页面可访问, `GET /api/state` 完整返回状态, 外部 MCP 或 CLI 触发动作后 `GET /api/stream` 实时推送刷新, 网页管控操作生效且无私钥/令牌泄露, 随后清理本次创建的验证实例并确认保留用户原有实例
