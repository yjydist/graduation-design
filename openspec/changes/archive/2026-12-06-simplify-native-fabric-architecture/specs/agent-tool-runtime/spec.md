# Spec Delta

## ADDED Requirements

### Requirement: 本地 HTTP 标准 MCP 服务与隔离钱包
A 域与 B 域服务 SHALL 在本地明文 HTTP (`http://127.0.0.1:<port>/mcp`) 使用官方 MCP SDK 暴露标准 Streamable HTTP MCP Server, 并签发绑定主体 DID 与角色范围的 Bearer Token 供 Claude Code / Cursor 等现成 Agent 客户端零证书直连. 全部私钥保管, 凭证组装, SD-JWT 披露选择, 委托签名, 挑战 `KB-JWT` 签名与幂等键管理 SHALL 严格封闭在确定性本地钱包 (`internal/service`) 内.

#### Scenario: 外部 MCP 客户端凭 Bearer Token 执行受限采购工具
- **WHEN** 外部 MCP 客户端携带 B1 Bearer Token 连接 B 域 `/mcp` 并调用 `request_quote` 与 `create_order`
- **THEN** MCP 服务端按令牌绑定身份自动由隔离钱包完成凭证出示, 挑战签名与 C 网关调用, 返回业务回执且不泄露私钥或盐值

#### Scenario: 令牌角色越权调用其他角色工具被拒绝
- **WHEN** 仅绑定 B1 角色的 MCP Token 尝试调用 A1 专属工具 `delegate_grant`
- **THEN** MCP 服务端在工具裁剪与调用鉴权阶段均予以拒绝并返回 `UNAUTHORIZED`

### Requirement: 单一 go.mod 深模块单向依赖边界
单一 `go.mod` 仓库 SHALL 保持清晰的单向内向依赖边界: `internal/protocol` 禁止导入 Fabric, SQLite, HTTP, OPA 或 MCP 包; `internal/chaincode` 仅依赖 `internal/protocol` 与链码 SDK; `internal/service` 通过窄接口调用账本与存储, 不直接依赖底层驱动或 MCP SDK; 边界由轻量 Go 架构单元测试静态守卫.

#### Scenario: Go 架构单测守卫单向包依赖
- **WHEN** 执行 `go test ./...` 中的依赖守卫测试
- **THEN** 验证 `internal/protocol`, `internal/chaincode` 与 `internal/service` 全部符合单向依赖规则

## REMOVED Requirements

### Requirement: 框架零 MCP 隔离钱包与业务自建 Scoped MCP 服务
**Reason**: 合并框架与采购双层钱包/MCP 边界为单模块清晰架构, 移除 `USER` 助手令牌与 `ToolTrace` 浏览器落库.
**Migration**: 替换为 `本地 HTTP 标准 MCP 服务与隔离钱包`.

### Requirement: 六模块单向依赖与零镜像 DTO 整洁边界
**Reason**: 移除 `go.work` 六模块工作区与 Python 依赖检查脚本, 回归单一 `go.mod` 包边界守卫.
**Migration**: 替换为 `单一 go.mod 深模块单向依赖边界`.

### Requirement: Web 与 MCP 共用确定性业务操作
**Reason**: 移除 React Web 工作台与工作台对话助手提议卡片流.
**Migration**: 使用外部 MCP 客户端与 `grad` CLI 驱动确定性领域操作.

### Requirement: 工作台派单绑定各域智能体身份与当前任务
**Reason**: 移除服务端派单收件箱与 `claim_task`/`finish_task` 租约抢占队列.
**Migration**: A 域 MCP 工具交付 `G2` 至 B 域钱包后, 外部 Agent 直接通过 B 域 MCP 工具执行询价与下单.

### Requirement: 平台全局 HTTP 异常处理与严格 mTLS 鉴权
**Reason**: 本地原型移除自签 CA 与域间 mTLS, 依赖应用层密码学签名与 MCP Bearer Token 鉴权.
**Migration**: 本地服务统一使用轻量 HTTP 错误响应辅助函数与 Bearer Token 鉴权.

### Requirement: 锁外异步任务生命周期与进程优雅停机
**Reason**: 移除 PostgreSQL 行锁外后台轮询器与多进程租约状态机.
**Migration**: `grad` 主进程统一通过 `signal.NotifyContext` 响应 `SIGINT`/`SIGTERM` 优雅停机.

### Requirement: 独立零依赖参考 Agent 运行时与统一配置
**Reason**: 移除自研 `agent/` 模块及 OpenAI/Anthropic 双官方 SDK.
**Migration**: 使用 `grad up` 生成的 `.local/instances/<name>/mcp.json` 接入 Claude Code / Cursor 等现成 MCP 客户端.

### Requirement: 派单失败有界重试并保留原业务意图
**Reason**: 移除服务端派单队列与失败退避状态机.
**Migration**: 外部 Agent 或 `grad scenario` 根据 C 网关返回的结构化错误码直接决策.

### Requirement: 服务端根据可信事实投影执行进度
**Reason**: 移除面向浏览器轮询的运行进度投影状态机.
**Migration**: 使用实时结构化演示日志与 `grad inspect` 查看最新委托状态与决策审计表.
