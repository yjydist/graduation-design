## ADDED Requirements

### Requirement: 模型配置前置检查

mise run demo SHALL 在分配 Fabric 网络之前检查 LLM_BASE_URL, LLM_MODEL 和 LLM_API_KEY, 支持进程环境优先于本地 .env. 不在提示或日志打印密钥.

#### Scenario: 配置不完整

- **WHEN** 演示未配置必要字段或格式不合法
- **THEN** 非零退出并说明修复方式, 不创建演示分配. 无模型时 grad up --ephemeral 和默认四组实验仍可执行.
