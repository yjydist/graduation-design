# Spec Delta

## MODIFIED Requirements

### Requirement: 单一 go.mod 深模块单向依赖边界
单一 `go.mod` 仓库 SHALL 保持清晰的单向内向依赖边界: `internal/protocol` 禁止导入 Fabric, SQLite, HTTP, OPA 或 MCP 包; `internal/chaincode` 仅依赖 `internal/protocol` 与链码 SDK; `internal/fabric` 仅依赖 `internal/protocol`, Fabric Gateway SDK, Fabric Protos 与 gRPC; `internal/service` 通过窄接口 (`WalletStore`, `GatewayStore`, `Ledger`, `Policy`, `VerificationState`) 调用账本, 存储与策略, 不直接依赖底层驱动或 MCP SDK; 最外层 `internal/web` 适配器仅依赖 Go 标准库, `internal/protocol` 与 `internal/service`; 边界由轻量 Go 架构单元测试静态守卫.

#### Scenario: Go 架构单测守卫单向包依赖
- **WHEN** 执行 `go test ./...` 中的依赖守卫测试
- **THEN** 验证 `internal/protocol`, `internal/chaincode`, `internal/fabric`, `internal/service`, `internal/policy`, `internal/store`, `internal/mcp` 与 `internal/web` 全部符合单向依赖规则
