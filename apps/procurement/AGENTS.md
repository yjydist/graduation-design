# 三域采购示范应用

`grad/procurement` 依赖 `grad/framework` 与 `grad/protocol` 的公开 API. 模型推理由独立进程经 MCP 访问, 业务代码不得导入 LLM SDK.

- `domain/` 维护采购约束, 动作处理器, 业务策略, 表单确认, 派单状态及证据投影.
- `auth/` 维护浏览器会话与按身份绑定的 Scoped MCP Token. 令牌明文仅在签发时交付, 存储与审计不得保留明文.
- `api/` 与 `mcp/` 共享确定性领域操作. `api/openapi.json` 是前端契约源, MCP 工具身份由令牌决定.
- `storage/postgres/schema.sql` 维护采购专属表, 框架表由框架适配器负责.
- `testkit/` 提供采购集成测试夹具及实验可运行的公开验证入口.
- `seed/` 管理三域夹具, `cmd/procurement-node/` 负责进程装配和服务生命周期.
