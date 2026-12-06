# embedded-demo-console Specification

## Purpose

提供单一 Go 二进制内嵌的本地回环演示观测与管控 Web 控制台, 零外部构建依赖地实时呈现跨组织信任层级, 动态委托树, 风控策略, 外部 MCP 工具调用, Fabric 链码事件与 C 网关决策审计, 并提供轻量链上与风控管控操作.

## Requirements

### Requirement: 单一 Go 二进制内嵌的零构建本地回环控制台
系统 SHALL 通过独立外层适配器包 (`internal/web`) 与 Go `//go:embed` 内嵌原生单页前端资产, 无需 Node.js, 前端打包链或新增 `go.mod` 依赖即可在持久化演示实例的独立回环端口 (`127.0.0.1:<HTTPBase+4>`) 提供 Web 观测与管控控制台, 且 SHALL 仅提供状态观测与动态管控能力, 不内置 LLM 聊天界面或模拟业务询价/下单执行入口.

#### Scenario: 访问持久化演示实例的嵌入式控制台
- **WHEN** 用户启动持久化演示实例并请求 `http://127.0.0.1:<ConsolePort>/`
- **THEN** 服务端直接返回内嵌单页 HTML 与静态样式/脚本资源, 无需外网 CDN 即可完整渲染一屏四区控制台

#### Scenario: 控制台不向浏览器暴露私钥或 MCP 令牌明文
- **WHEN** 浏览器请求控制台页面与 `GET /api/state` 聚合状态接口
- **THEN** 响应仅包含脱敏的实例端口, `mcp.json` 路径, `A1`/`B1`/`B2` MCP 端点 URL 及业务观测数据, 不包含任何私钥, 盐值或 `tokens.env` 明文令牌

### Requirement: 单一全系统只读聚合快照接口
控制台 SHALL 提供单一只读聚合接口 (`GET /api/state`), 返回当前实例的完整观测快照, 包含 `T`/`A`/`B`/`C` 域链上状态, 10 个主体 DID 与密钥版本, 全部任务及其当前风控等级与链上委托树, C 网关决策审计列表 (含放行/拒绝码, `failedObject`, `blockNumber`, `cacheHit` 及三维耗时), 成交订单列表, 近期 Fabric `RegistryChanged` 事件与实时活动缓冲.

#### Scenario: 一次请求获取完整系统观测状态
- **WHEN** 浏览器加载页面或收到变更信号后请求 `GET /api/state`
- **THEN** 服务端返回 `200 OK` JSON 快照, 完整覆盖信任层级, 委托树节点状态与金额上限, 任务风控, 网关决策三维耗时, 订单及链码事件

#### Scenario: 账本瞬时不可用时优雅降级返回错误说明
- **WHEN** Fabric 共识暂时不可用导致链上状态读取失败, 浏览器请求 `GET /api/state`
- **THEN** 服务端返回结构化降级状态或清晰错误信息而不崩溃进程, 前端保留既有可观测信息并展示异常提示

### Requirement: 实时 SSE 活动流与外部 MCP 联动刷新
控制台 SHALL 提供 Server-Sent Events 接口 (`GET /api/stream`), 实时推送服务进程内观测到的 `[FABRIC-EV]`, `[A-MCP]`, `[B-MCP]`, `[C-GATEWAY]` 与控制台管控活动事件, 使外部现成 Agent 通过 MCP 执行采购或 CLI 变更状态时页面自动同步刷新; 当服务优雅停止时 SHALL 主动关闭活跃 SSE 流以避免阻塞停机.

#### Scenario: 外部 Agent 通过 MCP 调用采购工具触发页面实时联动
- **WHEN** 外部 MCP 客户端向 `B` 域 `/mcp` 发起 `request_quote` 或 `create_order` 调用且浏览器已订阅 `GET /api/stream`
- **THEN** 控制台通过 SSE 实时推送对应的 MCP 与网关活动记录, 浏览器自动刷新 `GET /api/state` 展示最新决策审计与耗时拆分

#### Scenario: 链上委托变更事件触发实时推送与优雅断流
- **WHEN** Fabric 链码提交 `RegistryChanged` 事件或实例收到 `SIGTERM` 停止信号
- **THEN** 链码事件实时推送到已连接 SSE 客户端; 收到停机信号时全部 SSE 连接在关停超时前干净关闭

### Requirement: 本地同源受保护的轻量动态管控操作
控制台 SHALL 提供轻量管控写接口, 支持对委托执行挂起/恢复/吊销 (`POST /api/grants/{id}/status`), 原子改派 (`POST /api/tasks/{id}/replace`), 新建演示任务 (`POST /api/tasks`), 任务风控切换 (`POST /api/tasks/{id}/risk`), 域状态切换 (`POST /api/domains/{domain}/status`) 与主体密钥轮换 (`POST /api/actors/{actor}/rotate`). 所有写接口 SHALL 要求 `application/json` 请求体并校验本地同源请求头 (`Sec-Fetch-Site` 与 `Origin`), 拒绝跨站请求.

#### Scenario: 通过控制台吊销委托并实时观察链上与拓扑更新
- **WHEN** 浏览器在同源页面发起 `POST /api/grants/{id}/status` 将某委托置为 `REVOKED`
- **THEN** 后端通过隔离钱包提交链上吊销交易, 返回成功状态并通过 SSE 推送事件, 委托树节点状态即时更新为已吊销

#### Scenario: 拒绝跨站来源的控制台写请求
- **WHEN** 请求携带非本地同源的 `Origin` 或非 `same-origin` 的 `Sec-Fetch-Site` 头调用控制台 `POST /api/*` 接口
- **THEN** 服务端拒绝执行并返回 `403 Forbidden` 与规范拒绝码 `UNAUTHORIZED`
