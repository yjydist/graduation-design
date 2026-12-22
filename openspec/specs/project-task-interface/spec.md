# project-task-interface Specification

## Purpose

开发者, 演示者和实验操作者可以在同一个仓库根目录发现并运行本项目公开的命令. 每个入口说明执行目标和前置条件, 保留所属模块的参数, 执行结果和可追溯的产物位置.

## Requirements

### Requirement: 纯 Go 精简五任务入口
仓库根 `mise.toml` SHALL 仅声明 Go 工具链 (无需前端构建链或 Python), 并收敛为 5 个清晰顶层任务 (`build`, `test`, `demo`, `clean`, `exp`). `mise run build` 从单一 `go.mod` 编译 `build/grad` 与 `build/authregistry`. `mise run test` 在零 Docker 与零外部数据库环境下通过全部离线单测. `mise run exp` 在隔离临时实例运行, 输出固定在仓库根目录下的 `.local/experiments/run-*`.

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

### Requirement: 前台一键演示

mise run demo SHALL 一条命令构建主程序和链码, 准备真实 Fabric 并在就绪后请求打开本机控制台. 页面加载不触发采购.

#### Scenario: 自动打开失败

- **WHEN** 缺少桌面打开工具
- **THEN** 保持会话可用并提供本机手动入口, 不打印模型密钥.

### Requirement: 回收未完成的临时会话

mise run clean SHALL 独立于主程序及链码构建, 仅回收本工作区可确认的闲置会话.

#### Scenario: 旧数据存在

- **WHEN** 清理工作区中未正常退出的会话
- **THEN** 旧版 demo, 命名实例和历史实验不变.

### Requirement: 模型配置前置检查

mise run demo SHALL 在分配 Fabric 网络之前检查 LLM_BASE_URL, LLM_MODEL 和 LLM_API_KEY, 支持进程环境优先于本地 .env. 不在提示或日志打印密钥.

#### Scenario: 配置不完整

- **WHEN** 演示未配置必要字段或格式不合法
- **THEN** 非零退出并说明修复方式, 不创建演示分配. 无模型时 grad up --ephemeral 和默认四组实验仍可执行.
