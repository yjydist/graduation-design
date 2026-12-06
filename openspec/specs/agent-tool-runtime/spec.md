# agent-tool-runtime Specification

## Purpose

为采购智能体 `A1` 与协作智能体 `B1` 提供标准 MCP 采购工具与隔离钱包, 通过角色范围令牌约束工具调用, 并在实验中支持可选的 OpenAI 兼容模型接入.

## Requirements

### Requirement: 本地 HTTP 标准 MCP 服务与隔离钱包
A 域与 B 域服务 SHALL 在本地明文 HTTP (`http://127.0.0.1:<port>/mcp`) 使用官方 MCP SDK 暴露标准 Streamable HTTP MCP Server, 并签发绑定主体 DID 与角色范围的 Bearer Token 供 Claude Code / Cursor 等现成 Agent 客户端零证书直连. 全部私钥保管, 凭证组装, SD-JWT 披露选择, 委托签名, 挑战 `KB-JWT` 签名与幂等键管理 SHALL 严格封闭在确定性本地钱包 (`internal/service`) 内.

#### Scenario: 外部 MCP 客户端凭 Bearer Token 执行受限采购工具
- **WHEN** 外部 MCP 客户端携带 B1 Bearer Token 连接 B 域 `/mcp` 并调用 `request_quote` 与 `create_order`
- **THEN** MCP 服务端按令牌绑定身份自动由隔离钱包完成凭证出示, 挑战签名与 C 网关调用, 返回业务回执且不泄露私钥或盐值

#### Scenario: 令牌角色越权调用其他角色工具被拒绝
- **WHEN** 仅绑定 B1 角色的 MCP Token 尝试调用 A1 专属工具 `delegate_grant`
- **THEN** MCP 服务端在工具裁剪与调用鉴权阶段均予以拒绝并返回 `UNAUTHORIZED`

### Requirement: 单一 go.mod 深模块单向依赖边界
单一 `go.mod` 仓库 SHALL 保持清晰的单向内向依赖边界: `internal/protocol` 禁止导入 Fabric, SQLite, HTTP, OPA 或 MCP 包; `internal/chaincode` 仅依赖 `internal/protocol` 与链码 SDK; `internal/fabric` 仅依赖 `internal/protocol`, Fabric Gateway SDK, Fabric Protos 与 gRPC; `internal/service` 通过窄接口 (`WalletStore`, `GatewayStore`, `Ledger`, `Policy`, `VerificationState`) 调用账本, 存储与策略, 不直接依赖底层驱动或 MCP SDK; 最外层 `internal/web` 适配器仅依赖 Go 标准库, `internal/protocol` 与 `internal/service`; 边界由轻量 Go 架构单元测试静态守卫.

#### Scenario: Go 架构单测守卫单向包依赖
- **WHEN** 执行 `go test ./...` 中的依赖守卫测试
- **THEN** 验证 `internal/protocol`, `internal/chaincode`, `internal/fabric`, `internal/service`, `internal/policy`, `internal/store`, `internal/mcp` 与 `internal/web` 全部符合单向依赖规则
