# Spec Delta

## ADDED Requirements

### Requirement: 纯 Go 精简五任务入口
仓库根 `mise.toml` SHALL 仅依赖 Go 工具链 (移除 Node.js 与 Python), 并收敛为 5 个清晰顶层任务 (`build`, `test`, `demo`, `clean`, `exp`). `mise run build` 从单一 `go.mod` 编译 `build/grad` 与 `build/authregistry`; `mise run test` 在零 Docker 与零外部数据库环境下通过全部离线单测; `mise run exp` 以仓库根解析输出路径并在隔离临时实例运行.

#### Scenario: 零 Docker 环境下完成构建与离线单测
- **WHEN** 在未启动 Docker 的宿主机执行 `mise run build && mise run test`
- **THEN** 编译产出 `build/grad` 与 `build/authregistry`, 且全部离线单测与架构依赖测试通过并零残留文件

#### Scenario: 从仓库根发现极简任务列表
- **WHEN** 用户在仓库根运行 `mise tasks`
- **THEN** 仅展示 `build`, `test`, `demo`, `clean`, `exp` 等精简任务且均附清晰中文说明

## REMOVED Requirements

### Requirement: 从仓库根发现并执行公开项目命令
**Reason**: 收敛原数十个分散的底层子任务为 5 个极简顶层入口.
**Migration**: 替换为 `纯 Go 精简五任务入口`.

### Requirement: 项目构建与验证可按环境独立执行
**Reason**: 移除六模块与 PostgreSQL `test:db` 独立任务, 离线单测零数据库容器即可全量执行.
**Migration**: 替换为 `纯 Go 精简五任务入口`.

### Requirement: 前端开发和校验任务完整映射
**Reason**: 已移除 React/TypeScript 前端工作台与 Node.js 工具链.
**Migration**: 使用 `mise run demo` 与 `grad` CLI / 外部 MCP 客户端交互.

### Requirement: 实验参数和证据位置以仓库根为准
**Reason**: 合并入 `纯 Go 精简五任务入口`.
**Migration**: 替换为 `纯 Go 精简五任务入口`.
