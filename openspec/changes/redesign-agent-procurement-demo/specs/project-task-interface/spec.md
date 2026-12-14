# project-task-interface 规范增量

## MODIFIED Requirements

### Requirement: 纯 Go 精简五任务入口
仓库根 `mise.toml` SHALL 仅声明 Go 工具链 (无需前端构建链或 Python), 并收敛为 5 个清晰顶层任务 (`build`, `test`, `demo`, `clean`, `exp`). `mise run build` 从单一 `go.mod` 编译 `build/grad` 与 `build/authregistry`. `mise run test` 在零 Docker 与零外部数据库环境下通过全部离线单测. `mise run exp` 以仓库根解析输出路径并在隔离临时实例运行.

#### Scenario: 零 Docker 环境下完成构建与离线单测
- **WHEN** 在未启动 Docker 的宿主机执行 `mise run build && mise run test`
- **THEN** 编译产出 `build/grad` 与 `build/authregistry`, 且全部离线单测与架构依赖测试通过并零残留文件

#### Scenario: 从仓库根发现极简任务列表
- **WHEN** 用户在仓库根运行 `mise tasks`
- **THEN** 仅展示 `build`, `test`, `demo`, `clean`, `exp` 等精简任务且均附清晰中文说明

## ADDED Requirements

### Requirement: 从仓库根目录一步进入采购演示

在现有 Fabric 和 Docker 前置环境就绪时, `mise run demo` SHALL 构建主程序与链码, 启动或恢复目标持久实例并请求打开可操作的本机 Web 演示. 操作者无需另开 Agent 客户端, 导入 MCP 配置或提供工具参数. 仅执行真实模型采购时需要 Pi 和支持工具调用的模型服务.

#### Scenario: 首次启动与重复体验

- **WHEN** 操作者在仓库根目录运行 `mise run demo`, 随后再次运行同一命令
- **THEN** 两次均指向同一个持久实例, 不重复初始化钱包或清空审计, 不因打开页面而自动触发模型请求或下单

#### Scenario: 未准备模型服务

- **WHEN** 未安装 Pi 或未配置模型的操作者启动演示
- **THEN** 页面明确标出模型执行不可用及缺失项, 仍可选用真实协议的预设演练. 构建, 离线测试和原有实验入口不依赖 Pi
