# project-task-interface Specification

## Purpose

开发者, 演示者和实验操作者可以在同一个仓库根目录发现并运行本项目公开的命令. 每个入口说明执行目标和前置条件, 保留所属模块的参数, 执行结果和可追溯的产物位置.

## Requirements

### Requirement: 纯 Go 精简五任务入口
仓库根 `mise.toml` SHALL 仅依赖 Go 工具链 (移除 Node.js 与 Python), 并收敛为 5 个清晰顶层任务 (`build`, `test`, `demo`, `clean`, `exp`). `mise run build` 从单一 `go.mod` 编译 `build/grad` 与 `build/authregistry`; `mise run test` 在零 Docker 与零外部数据库环境下通过全部离线单测; `mise run exp` 以仓库根解析输出路径并在隔离临时实例运行.

#### Scenario: 零 Docker 环境下完成构建与离线单测
- **WHEN** 在未启动 Docker 的宿主机执行 `mise run build && mise run test`
- **THEN** 编译产出 `build/grad` 与 `build/authregistry`, 且全部离线单测与架构依赖测试通过并零残留文件

#### Scenario: 从仓库根发现极简任务列表
- **WHEN** 用户在仓库根运行 `mise tasks`
- **THEN** 仅展示 `build`, `test`, `demo`, `clean`, `exp` 等精简任务且均附清晰中文说明

### Requirement: 构建使用修补后的 Go 版本

构建任务 SHALL 使用 Go 1.27.5 或该分支的后续补丁.

#### Scenario: 通过 mise 构建

- **WHEN** 执行公开构建任务
- **THEN** 工具链包含 HTTP 和 JSON 的 Go 1.27.5 安全修复.
