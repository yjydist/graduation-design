## MODIFIED Requirements

### Requirement: 纯 Go 精简五任务入口
仓库根 `mise.toml` SHALL 仅声明 Go 工具链 (无需前端构建链或 Python), 并收敛为 5 个清晰顶层任务 (`build`, `test`, `demo`, `clean`, `exp`). `mise run build` 从单一 `go.mod` 编译 `build/grad` 与 `build/authregistry`. `mise run test` 在零 Docker 与零外部数据库环境下通过全部离线单测. `mise run exp` 在隔离临时实例运行, 输出固定在仓库根目录下的 `.local/experiments/run-*`.

#### Scenario: 零 Docker 环境下完成构建与离线单测
- **WHEN** 在未启动 Docker 的宿主机执行 `mise run build && mise run test`
- **THEN** 编译产出 `build/grad` 与 `build/authregistry`, 且全部离线单测与架构依赖测试通过并零残留文件

#### Scenario: 从仓库根发现极简任务列表
- **WHEN** 用户在仓库根运行 `mise tasks`
- **THEN** 仅展示 `build`, `test`, `demo`, `clean`, `exp` 等精简任务且均附清晰中文说明

### Requirement: 从仓库根目录一步进入采购演示

在 Fabric 和 Docker 前置环境就绪时, `mise run demo` SHALL 构建主程序与链码, 启动或复用本工作区唯一的持久演示 `demo` 并请求打开可操作的本机 Web 演示. 演示和实验均不依赖外部智能体客户端或工具服务. 仅显式启动模型采购或选择 Exp-1 受控模型实验时需要支持函数调用的 OpenAI 兼容模型服务.

#### Scenario: 首次启动与重复体验

- **WHEN** 操作者在仓库根目录运行 `mise run demo`, 随后再次运行同一命令
- **THEN** 首次就绪时没有采购任务或委托, 再次启动复用同一个健康演示, 不重复初始化钱包或清空审计, 不因打开页面而自动触发模型请求或下单

#### Scenario: 未准备模型服务

- **WHEN** 未配置模型的操作者启动演示
- **THEN** 页面标出模型执行不可用及缺失项, 仍可使用正常采购, 超额采购和询价后撤权三种真实协议演练

#### Scenario: 直接运行确定性实验

- **WHEN** 操作者未配置模型, 在仓库根目录执行 `mise run exp -- --suite all`
- **THEN** 实验在独立临时实例运行四组套件并打印本次新建的独立批次目录, 写出各套件报告, 不依赖演示实例, 不启动浏览器或调用模型

#### Scenario: 启动发现演示数据不兼容

- **WHEN** 启动发现现有登记, 钱包或链码不符合复用条件
- **THEN** 返回非零并说明原因和 `mise run clean` 的数据删除范围, 不自动销毁, 覆写或迁移演示数据

### Requirement: 默认演示可独立重置

`mise run clean` SHALL 无需先停机, 传实例名或额外选项即可重置本工作区当前的默认演示. 旧版演示目录和历史实验资料均保留. 任务说明和清理开始时 SHALL 明示会删除演示钱包, 账本, 订单和审计历史. 清理不得依赖构建或启动应用与链码.

#### Scenario: 应用无法构建

- **WHEN** Go 工具链和 Docker 可用, 但应用或链码编译失败且没有旧构建产物
- **THEN** 执行 `mise run clean` 仍可清除已有演示, 不执行应用或链码构建, 不启动域服务, 浏览器或模型

#### Scenario: 从未启动或反复清理

- **WHEN** 在没有演示资源的工作区连续执行两次 `mise run clean`, 且资源查询均正常
- **THEN** 两次均以 0 退出, 不产生新演示目录, 进程, 容器或账本

#### Scenario: 从失败现场重新开始

- **WHEN** 在能从零启动的代码和外部环境下, 当前演示启动被中断或因可确认归属的残留失败, 随后依次执行 `mise run clean` 和 `mise run demo`
- **THEN** 无需手动修文件, 查端口或删除资源即可进入新的可操作控制台. 旧钱包, 任务, 订单和审计均未复用, 无模型也能完成正常采购

#### Scenario: 清理本身被打断

- **WHEN** 进程退出后或部分资源删除后清理中断, 操作者再次执行 `mise run clean`
- **THEN** 命令处理剩余资源并复查, 已删除的资源不构成失败, 成功后可直接重新演示

#### Scenario: 无法确认已清空

- **WHEN** Docker 不可用, 权限不足, 操作受阻或清后仍查到目标资源
- **THEN** 返回非零, 在本次命令输出中指出阻塞步骤, 具体对象或不可用的服务, 原因及重试方式, 不宣称已清空
