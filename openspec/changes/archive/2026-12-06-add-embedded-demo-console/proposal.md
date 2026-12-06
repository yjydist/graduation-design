# Proposal

## Why

当前系统通过 `grad inspect` 与 `serve.log` 在终端展示信任链, 委托树, 决策审计与链码事件, 适合自动化验证与论文实验, 但在现场演示与答辩场景中缺乏直观的全局可视化视角. 引入一个零外部构建工具链, 单二进制内嵌的极简 Web 观测与管控控制台, 既能配合外部现成 Agent (如 Claude Code, Cursor) 通过标准 MCP 执行采购任务, 又能在一屏内实时展示跨组织信任层级, 动态委托树, 风控策略, 网关决策耗时与 Fabric 事件失效全过程.

## What Changes

- 新增最外层适配器包 `internal/web`, 通过 Go `//go:embed` 内嵌零打包原生单页界面 (`index.html`, `app.css`, `app.js`), 不引入 Node.js, 前端构建链或新的 `go.mod` 依赖.
- 控制台定位为"纯观测 + 动态管控", 不内置 LLM 对话框, 不提供业务询价/下单执行按钮; 业务执行仍完全由外部 MCP 客户端或 CLI 驱动.
- 为持久化演示实例在 `grad serve` 中新增独立第 5 个本地回环监听端口 (`HTTPBase + 4`, 如默认 `demo` 实例为 `http://127.0.0.1:18104`), 与 `T/A/B/C` 四个协议域端口物理隔离; `ephemeral` 临时实验实例不启动控制台监听, 保持实验零干扰.
- 控制台提供单一全系统只读聚合快照接口 (`GET /api/state`), SSE 实时事件推流 (`GET /api/stream`) 与轻量管控写接口 (委托挂起/恢复/吊销, 原子改派, 新建演示任务, 任务风控切换, 域状态切换, 主体密钥轮换), 写接口仅接受本地同源请求且不向浏览器暴露私钥或 `tokens.env`.
- 更新 `grad up` 摘要输出以展示持久化实例的控制台访问地址, 并将 `internal/web` 纳入 `internal/protocol/architecture_test.go` 的单向依赖静态守卫.

## Capabilities

### New Capabilities
- `embedded-demo-console`: 提供单 Go 二进制内嵌的本地回环观测与管控 Web 控制台, 通过单一快照 API 与 SSE 实时流直观呈现信任层级, 委托树拓扑, 风控等级, 外部 MCP/Fabric 活动与 C 网关决策审计, 并提供轻量链上/风控管控操作.

### Modified Capabilities
- `multi-instance-demo-cli`: 持久化演示实例扩展端口段分配以容纳独立控制台回环端口 (`HTTPBase + 4`), `grad up` 就绪探活与摘要面板包含控制台入口, `ephemeral` 临时实例保持不启用控制台.
- `agent-tool-runtime`: 架构依赖守卫扩展纳入最外层 `internal/web` 适配器包, 约束其仅依赖 Go 标准库, `internal/protocol` 与 `internal/service` 窄接口, 禁止穿透依赖底层存储, 策略引擎, Fabric 或 MCP SDK.

## Impact

- 新增包与资产: `internal/web/` (Go HTTP/SSE 服务端, 窄接口定义与内嵌静态前端资产).
- 受影响代码: `internal/lifecycle/` (5 端口段分配, `Instance.ConsolePort()`, `App.Serve()` 挂载控制台与事件通知桥接, `ready()` 探活), `cmd/grad/main.go` (`grad up` 输出控制台 URL), `internal/service/` (若需补充只读观测聚合方法, 保持零外部依赖), `internal/protocol/architecture_test.go` (加入 `web` 边界守卫).
- 不影响内容: `internal/protocol` 协议核, `internal/chaincode` 链码契约, `internal/fabric`, `internal/policy`, `internal/store`, `internal/mcp` 协议行为以及 `grad exp` 自动化实验路径与 `go.mod` 依赖集合.
