# multi-instance-demo-cli Specification

## Purpose

提供单一 Go 命令行入口 (`grad`) 与多实例隔离生命周期管理, 使开发者, 演示者与自动化实验能够通过极简且幂等的命令并发运行多个互不干扰的本地 Fabric 与三域 MCP 演示实例, 并在结束时彻底清理全部容器, 卷与本地状态.

## Requirements

### Requirement: 命名多实例自包含隔离与自动端口分配
系统 SHALL 将每个演示或验证实例的全部运行状态 (实例元数据 `instance.json`, Fabric 加密材料, 创世块, SQLite 数据, `mcp.json` 与令牌文件) 隔离存放在独立实例目录下, 并为全部关联 Docker 容器, 网络与卷打上统一的托管实例标签. 启动非默认实例或临时实例时, 系统 SHALL 自动探测并分配无冲突端口段 (包含 `T`/`A`/`B`/`C` 四个协议域端口及持久化实例使用的独立第 5 回环控制台端口 `HTTPBase + 4`, 且 `Instance.Ports()` 仅暴露四个协议域端口), 确保多个实例并发运行互不干扰.

#### Scenario: 并发启动两个互不干扰的演示实例
- **WHEN** 用户先启动默认 `demo` 实例, 再以 `--name demo2` 启动第二个实例
- **THEN** 两个实例拥有各自独立的实例目录, Docker Compose 项目名与无冲突的 5 端口本地段 (含各自独立控制台端口), 且业务数据与账本状态完全隔离

#### Scenario: 临时验证实例自动隔离与标签标记
- **WHEN** Agent 或实验以 `--ephemeral` 启动临时实例
- **THEN** 系统自动生成唯一临时实例名与空闲端口, 在 Docker 资源中标记临时属性, 不启动控制台回环监听, 且不读取或修改用户默认 `demo` 实例

### Requirement: 幂等一键引导与状态检视
系统 SHALL 提供单一幂等启动命令 (`grad up`), 自动按序完成 Fabric 工具与加密材料准备, 通道与 CCaaS 链码启动部署, 链上根与三域身份/凭证/业务初始化以及本地 HTTP/MCP (持久化实例含内嵌 Web 控制台) 服务就绪, 并在终端输出包含服务端口, 持久化实例控制台 URL, `mcp.json` 路径与常用命令的摘要面板. 重复执行该命令对已就绪步骤 SHALL 无副作用跳过.

#### Scenario: 从零一键启动默认演示实例
- **WHEN** 用户在干净工作区执行 `grad up`
- **THEN** 系统自动完成 Fabric 启动, 链码部署与三域初始化, 等待 `T`/`A`/`B`/`C` 及控制台健康探活就绪, 并输出包含控制台地址与外部 MCP 客户端配置路径的运行摘要

#### Scenario: 对运行中实例重复执行启动命令
- **WHEN** 用户对已就绪的 `demo` 实例再次执行 `grad up`
- **THEN** 命令直接复用现有通道与初始化状态而不报错或重置数据, 并输出包含控制台地址在内的当前运行摘要

### Requirement: 托管实例盘点与按标签彻底清理
系统 SHALL 提供实例列表命令 (`grad ps`) 与清理命令 (`grad down`, `grad destroy`, `grad clean`), 通过实例目录与 Docker 托管标签准确识别运行中, 已停止与异常中断遗留的孤立容器/卷, 支持按名称, 仅临时实例或全部实例一键彻底销毁. 销毁实例时 SHALL 在不破坏并发文件锁语义的前提下同步清理对应的实例本地锁文件, 且 `infra/` 目录 SHALL 仅保存环境引导资产而不提交运行时证据文件.

#### Scenario: 清理异常中断遗留的临时验证实例
- **WHEN** 某临时实例进程异常退出但容器仍残留, 用户执行 `grad clean --ephemeral`
- **THEN** 系统依据 Docker 标签停止并删除全部临时实例的容器, 网络, 卷, 本地实例目录与对应实例锁文件, 同时保持默认 `demo` 实例正常运行

#### Scenario: 并发销毁与重建不残留失效锁文件
- **WHEN** 某实例执行 `grad destroy --name <instance>` 完成销毁
- **THEN** 对应的 `.local/locks/instance-<instance>` 锁文件被安全移除, 且后续针对同名实例的并发 `grad up` 仍保持互斥安全

### Requirement: 高可读实时演示日志与脚本化场景命令
系统 SHALL 在服务运行期间输出带时间戳, 域标签, 动作摘要, 耗时拆分及规范放行/拒绝码的结构化演示日志, 并提供终端检视 (`grad inspect`), 动态控制 (`grad grant`, `grad risk`) 与一键全流程演练 (`grad scenario run`) 命令.

#### Scenario: 终端检视完整信任链与委托树
- **WHEN** 用户执行 `grad inspect`
- **THEN** 系统以清晰 ASCII 结构展示当前实例的 `T -> IA/IB/IC -> 主体` 身份信任链, `G0 -> G1 -> G2` 委托树状态及最近决策审计表
