## ADDED Requirements

### Requirement: 轮换过期 MCP 令牌并保留撤销

域节点 SHALL 轮换到期且未撤销的 MCP 角色令牌, 并由独立操作端进程更新 MCP 连接配置. 各域进程只读取本域令牌文件.

#### Scenario: 已有 MCP 令牌到期

- **WHEN** 域节点监测到已配置令牌过期
- **THEN** 写入新配置和有效令牌, 旧令牌保持不可使用, 显式撤销不被覆盖.
