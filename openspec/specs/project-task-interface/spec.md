# project-task-interface Specification

## Purpose

开发者, 演示者和实验操作者可以在同一个仓库根目录发现并运行本项目公开的命令. 每个入口说明执行目标和前置条件, 保留所属模块的参数, 执行结果和可追溯的产物位置.

## Requirements

### Requirement: 纯 Go 精简五任务入口
仓库根 `mise.toml` SHALL 仅声明 Go 工具链 (无需前端构建链或 Python), 并收敛为 5 个清晰顶层任务 (`build`, `test`, `demo`, `clean`, `exp`). `mise run build` 从单一 `go.mod` 编译 `build/grad` 与 `build/authregistry`. `mise run test` 在零 Docker 与零外部数据库环境下通过全部离线单测. `mise run exp` 以仓库根解析输出路径并在隔离临时实例运行.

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

### Requirement: 从仓库根目录一步进入采购演示

在 Fabric 和 Docker 前置环境就绪时, `mise run demo` SHALL 构建主程序与链码, 启动或恢复目标持久实例并请求打开可操作的本机 Web 演示. 演示和实验均不依赖外部智能体客户端或工具服务. 仅显式启动模型采购或选择 Exp-1 受控模型实验时需要支持函数调用的 OpenAI 兼容模型服务.

#### Scenario: 首次启动与重复体验

- **WHEN** 操作者在仓库根目录运行 `mise run demo`, 随后再次运行同一命令
- **THEN** 两次均指向同一个持久实例, 不重复初始化钱包或清空审计, 不因打开页面而自动触发模型请求或下单

#### Scenario: 未准备模型服务

- **WHEN** 未配置模型的操作者启动演示
- **THEN** 页面标出模型执行不可用及缺失项, 仍可使用正常采购, 超额采购和询价后撤权三种真实协议演练

#### Scenario: 直接运行确定性实验

- **WHEN** 操作者未配置模型, 在仓库根目录执行 `mise run exp -- --suite all --out <新目录>`
- **THEN** 实验在独立临时实例运行四组套件并写入指定目录, 不依赖演示实例, 不启动浏览器或调用模型
