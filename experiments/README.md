# 论文实验

实验通过通用框架, 采购应用和独立 Agent 的公开接口运行. 原始记录按运行 ID 留存, 派生数据通过 `exp analyze` 从原始文件离线复算.

## 实验索引

| 入口 | 核心问题 | 证据 |
| --- | --- | --- |
| C0/B0/B1 | 集中式与固定高度验证的同输入对照 | 注册快照等价性, 允许/拒绝, 业务行与签名缓存 |
| Exp-1 | 双模式经远程 MCP 的采购闭环及第二业务 | 工具轨迹, 800 元成单, 1200 元拒单, 受控文档读取 |
| Exp-2 | SG1 至 SG6 安全边界 | 代表性拒绝用例, 结构化错误码及副作用核对 |
| Exp-3 | 动态状态调整与撤销窗口 | 暂停/恢复/撤销/改派/风险升级, 原探针期限及定案时点 |
| Exp-4 | 鉴权延迟与可扩展性 | 分阶段延迟, 1/2/4/8 跳, 链上登记与链下开销 |

C0 从中心化 PostgreSQL 读登记, B0 与 B1 从 Fabric 固定高度视图验证. B1 只缓存静态签名数学结果. 实验场景和观测定义见 [实验计划](实验计划.md), 需求和安全目标见 [设计文档](../docs/DESIGN.md).

## 运行与复算

```sh
mise run experiment:build
mise run experiment:test
mise run experiment:baseline -- --help
mise run experiment:run -- --help
mise run experiment:analyze -- --help
```

运行从仓库根解析路径. 为同期对照选择同一构建和输入, 为不同轮次分配新的隔离实例与运行目录. 真实模型使用统一 Agent 配置和独立进程. [Agent 配置](../docs/AGENT.md)

实验 CLI 启动时将可执行文件的 Git 修订号和修改标记与工作区核对. 更换提交后需从该工作区重建二进制. `--workspace-sut` 允许未提交的调试构建, 并记录其可执行文件和源码快照各自的摘要.

Exp-1 读取私有工作台连接配置和 Agent 角色配置. `--workbench` 指向隔离 A 域的 HTTPS 入口, 浏览器 CA 及采购员口令文件, `--agent-config` 指向 A1/B1 的 MCP 与模型配置. 1200 元配对用例仅对该轮 F07 运行启用原价订单超额提交场景. 模拟模型运行使用 `--synthetic-model` 标记溯源, 用于验证工具和确定性业务链路. Exp-2 按 22 个固定 S 编号记录覆盖 SG1 至 SG6 的回归断言, 由隔离测试数据库核对挑战消费, 业务执行及定案副作用. 对应断言尚缺的用例记为缺测. Exp-3 和 Exp-4 用各自的 Fabric 实例采样.

Exp-1 的私有连接 JSON 包含 `origin`, `caFile`, `loginFile`, `deploymentId` 和 `backendSha256`. 使用所选部署配置中的 `deploymentId`, 并从正式被测的后端构建计算 `backendSha256`. 镜像部署可用 `docker run --rm --entrypoint sha256sum <backend-image-id> /usr/local/bin/procurement-node` 计算可执行文件的摘要. 实验前后经已登录的 A 域工作台读取三域实际摘要. `driver-metadata.json` 保存固定值, 两次实测值和独立 Agent 二进制摘要. 任一域不匹配时该轮无法通过. `summary.json` 保留脱敏失败阶段和原因, 包括工作台登录失败及身份核验失败.

例如, 为 Exp-3 分配独立的实例路径和空闲端口, 运行后关闭网络并复算.

```sh
mise run experiment:run -- --experiment Exp-3 --instance .local/exp3-fabric --port 18700 --run-id dynamic-check
FABRIC_INSTANCE="$PWD/.local/exp3-fabric" mise run fabric:down
mise run experiment:analyze -- --experiment Exp-3 --run-dir experiments/exp3_dynamic/runs/dynamic-check --out .local/exp3-tables
```

`--workspace-sut` 可对当前工作树采样, 清单会记录未提交的源码快照. Exp-3 以 `window-summary.csv` 汇总 3 档探针期限的样本数, 删失轮数, 实测分辨率及违规数. Exp-4 在 `phases.csv` 输出各组分阶段延迟和委托深度开销.

运行清单记录实例, 构建和驱动. 离线分析校验原始 `summary.json` 的运行 ID 与终态, 只读原始记录, 把汇总和图表数据写到独立输出目录. 保留历史原始样本, 失败原因及缺测原因. [实验退出条件](TODO.md)
