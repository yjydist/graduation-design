## ADDED Requirements

### Requirement: 持续活动下可读观测

持续活动 SHALL 允许控制台刷新观测. 单次刷新 SHALL 保持至多一个观测请求在途. 订单历史 SHALL 使用只读查询.

#### Scenario: 连续收到活动
- **WHEN** 相邻活动间隔持续短于刷新延迟
- **THEN** 控制台仍发起观测刷新

## MODIFIED Requirements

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
