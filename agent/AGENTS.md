# 独立 Agent

`grad/agent` 不导入任何其他本仓 Go 模块. 仅通过标准 MCP 或助手 HTTP 契约与示范应用交互.

- `config/` 负责统一配置, 角色覆盖, 服务地址和密钥来源解析.
- `llm/` 负责模型协议及工具循环. `mcpclient/` 负责 MCP 会话及通知.
- `runtime/` 负责工作进程与助手生命周期. `doctor/` 检查配置与连接. `cmd/grad-agent/` 提供二进制入口.
- 仓库只保留示例配置. 本机配置放在 `.local/agent.yaml`, 工具轨迹和错误输出排除运行凭据.
