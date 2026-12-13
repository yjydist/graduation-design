## Why

改派重试可能撤销新授权, 实例恢复可能覆盖仍在运行的服务 PID. 网关还存在审计归属, 挑战配额与查询性能问题.

## What Changes

- **BREAKING** 改派要求提供 operationId, 采购挑战要求绑定主体的域间凭据.
- 恢复底座时复用所属进程, 保留委托查询错误, 统一订单存储入口.
- 隔离未验证的审计, 仅对待消费挑战计数, 买家查询使用索引.

## Capabilities

### Modified Capabilities

- `agent-tool-runtime` 固定改派来源并传播存储错误.
- `direct-access-gateway` 隔离挑战与审计.
- `multi-instance-demo-cli` 恢复未就绪实例.

## Impact

涉及 CLI, MCP, 控制台, 域间 HTTP, SQLite 和实例管理. 不改链码或引入依赖.
