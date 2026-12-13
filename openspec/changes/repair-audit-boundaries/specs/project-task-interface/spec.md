## ADDED Requirements

### Requirement: 构建使用修补后的 Go 版本

构建任务 SHALL 使用 Go 1.27.5 或该分支的后续补丁.

#### Scenario: 通过 mise 构建

- **WHEN** 执行公开构建任务
- **THEN** 工具链包含 HTTP 和 JSON 的 Go 1.27.5 安全修复.
