# Spec Delta

## REMOVED Requirements

### Requirement: 三域复用独立构建的前后端
**Reason**: 移除 1.1 万行 React/TypeScript 前端与 Caddy 反代, 降低本科毕设维护复杂度.
**Migration**: 改用单一 Go 主程序 `grad` 与 `multi-instance-demo-cli` 能力.

### Requirement: 浏览器会话绑定可信域身份和权限
**Reason**: 移除浏览器登录会话, Cookie 与 CSRF 体系.
**Migration**: 外部 Agent 使用 MCP Bearer Token 鉴权, 运维与演示使用本地 `grad` CLI.

### Requirement: 角色可见的采购与决策证据
**Reason**: 移除浏览器端脱敏投影与分页接口.
**Migration**: 通过 `grad inspect` 与 C 网关 `GET /decisions` 查验完整脱敏证据与审计记录.

### Requirement: 浏览器复现两种根和动态状态变化
**Reason**: 移除浏览器操作表单与状态控制页面.
**Migration**: 通过 `grad scenario run`, `grad grant` 与 `grad risk` 命令及外部 MCP 客户端复现全部动态场景.

### Requirement: 工作台前端组件体系, 双主题与完整交互状态
**Reason**: 移除前端工作台.
**Migration**: 改用终端高可读结构化演示日志与 ASCII 视图 (`grad inspect`).

### Requirement: 前端分层架构与 OpenAPI 单源契约
**Reason**: 移除前端代码库与 OpenAPI 代码生成链.
**Migration**: 后端接口简化为精简本地 HTTP 与标准 MCP 协议.

### Requirement: 请求取消安全轮询与根级异常聚合
**Reason**: 移除前端轮询与 React 错误边界.
**Migration**: 无前端替代需求.

### Requirement: 一条命令交付可登录的三域工作台
**Reason**: 移除 Python 编排与多容器工作台交付.
**Migration**: 参见 `multi-instance-demo-cli` 的 `幂等一键引导与状态检视` (`grad up`).

### Requirement: 重复启动与中断恢复沿用实例身份
**Reason**: 原浏览器工作台编排已迁移为 `grad` 原生多实例生命周期管理.
**Migration**: 参见 `multi-instance-demo-cli` 的 `命名多实例自包含隔离与自动端口分配` 与 `幂等一键引导与状态检视`.

### Requirement: 默认停机保留现场并支持显式彻底清理
**Reason**: 原 Python 演示停机清理已迁移为基于 Docker Label 的 Go 统一管理.
**Migration**: 参见 `multi-instance-demo-cli` 的 `托管实例盘点与按标签彻底清理` (`grad down` / `grad destroy` / `grad clean`).

### Requirement: 可以从新终端查看演示状态和日志
**Reason**: 原多容器日志查看能力已迁移至统一 Go CLI.
**Migration**: 参见 `multi-instance-demo-cli` 的 `托管实例盘点与按标签彻底清理` (`grad ps`) 与 `高可读实时演示日志与脚本化场景命令`.

### Requirement: 全角色统一 Agent 助手入口与 MCP 令牌中心
**Reason**: 移除内置聊天助手页面与浏览器令牌管理页面.
**Migration**: `grad up` 自动生成 `.local/instances/<name>/mcp.json` 与令牌文件供外部 MCP 客户端直接接入.

### Requirement: Agent 页面统一办理浏览器业务
**Reason**: 移除浏览器内嵌聊天助手与提议卡片确认状态机.
**Migration**: 直接在外部 MCP 客户端 (Claude Code / Cursor) 中调用 A/B 域暴露的标准 MCP 工具.

### Requirement: 采购运行呈现已核对的执行阶段和结果
**Reason**: 移除浏览器采购运行进度状态机与投影面板.
**Migration**: 使用结构化实时演示日志与 `grad inspect` 查看执行与决策结果.
