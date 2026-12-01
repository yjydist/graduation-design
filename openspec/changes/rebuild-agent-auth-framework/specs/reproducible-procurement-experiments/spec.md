# Spec Delta

## ADDED Requirements

### Requirement: 本科毕设精简四组核心实验套件

正式实验体系 SHALL 收敛为四组面向本科毕设答辩与 R1-R5 的核心实验 (`Exp-1` ~ `Exp-4`): `Exp-1` 验证采购双模式闭环 (含独立 `grad-agent` 经 Streamable HTTP `/mcp`) 及第二业务 (`doc.read`) 零框架修改通用性; `Exp-2` 运行约 20 条覆盖 `SG1-SG6` 的代表性攻防回归; `Exp-3` 验证动态调整轨迹与 3 档 `deltaState` (`1s`/`5s`/`15s`) 撤销窗口; `Exp-4` 评测 `C0`/`B0`/`B1` 分阶段延迟, 委托深度 (`1/2/4/8` 跳) 扩展及链上/链下开销对比.

#### Scenario: 运行四组精简核心实验并输出可复算论文图表数据

- **WHEN** 操作者通过统一实验 CLI 依次运行 `Exp-1`, `Exp-2`, `Exp-3` 与 `Exp-4`
- **THEN** 每组实验产出独立运行 ID, 原始记录及可直接用于毕业论文第 5 章的汇总表与图表数据
- **AND** `Exp-1` 明确验证采购应用与第二业务共用零修改的 `framework/` 核心

## MODIFIED Requirements

### Requirement: 正式实验固定可重建的运行输入

实验模块 (`experiments/` -> `grad/experiments`) SHALL 仅通过 `protocol/`, `framework/`, `apps/procurement/` 与 `agent/` 公开 API, `fwctl`, HTTP 或 MCP 调用被测系统, 严禁导入私有包, `chaincode/`, `pgx/v5` 或 `fabric-protos-go-apiv2`, 并由 `experiments/arch_test.go` 静态阻断. `exp` CLI 承载 `baseline` 与 `Exp-1` ~ `Exp-4` 的运行与离线复算. 真实模型实验复用 `agent/` 统一配置 (`.local/agent.yaml`), 移除硬编码的 `experiments/llm.env`.

#### Scenario: 在干净环境复跑配对配置

- **WHEN** 操作者通过统一实验 CLI 以相同输入在干净环境复跑 `baseline` 或 `Exp-1` ~ `Exp-4`
- **THEN** 两份清单均可定位被测系统, 驱动配置和各自实际的实例或数据库, 新轮次采用新运行 ID, 原轮样本保持可查

#### Scenario: 记录真实智能体驱动与确定性驱动

- **WHEN** `Exp-1` 或 `Exp-3` 通过独立 `grad-agent` 与 `.local/agent.yaml` 调用真实模型及 MCP 工具, 或其余实验采用确定性框架驱动
- **THEN** 清单标明驱动方式, 提供方, 服务地址, 请求/响应模型与脱敏工具轨迹, 对外记录排除 API 密钥, 私钥, 账号盐, 完整披露和访问令牌

#### Scenario: 编译期隔离实验与平台内部实现

- **WHEN** 运行 `mise run test:arch` 检查六模块依赖图
- **THEN** `protocol/`, `chaincode/`, `framework/`, `apps/procurement/` 与 `agent/` 零实验依赖, `experiments/` 仅调用公开 API 且不触碰私有实现, `chaincode`, `pgx/v5` 或 `fabric-protos-go-apiv2`

### Requirement: 撤销窗口使用网关定案的实测证据

`Exp-3` 撤销窗口子实验 SHALL 分别记录撤销提交, 可信 Peer 首次观测 VALID, 视图应用, 网关采用, 网关定案 (`decision_at`) 及响应时点, 关联撤销块 `r`, 视图高度 `h` 与原探针期限, 在 `deltaState` 为 `1s`/`5s`/`15s` 下执行多轮采样 (每档 5-10 轮) 核对 `0` 违规放行并报告分辨率与删失情况.

#### Scenario: 旧视图定案后延迟响应

- **WHEN** 一次允许决定使用 `h < r` 的视图, 且响应发生在撤销确认或视图采用之后
- **THEN** 窗口使用该决定的定案时点计算, 响应时点单独记录, 定案距原探针期限基于该决定所用原探针判定
- **AND** 采用 `h >= r` 后的旧路径放行, 或到达原探针期限时及之后的放行, 均判为失败 (`0` 违规放行)

#### Scenario: 确认后未观测到可用的允许样本

- **WHEN** 撤销确认后在某档 `deltaState` (`1s`/`5s`/`15s`) 未观测到允许样本, 或样本精度不足以区分先后
- **THEN** 报告注明未观测或时间分辨率不足, 附实际采样分辨率及删失原因, 并输出三档窗口与可用性权衡汇总

### Requirement: 正式结果由可定位的原始文件离线复算

正式实验 (`Exp-1` ~ `Exp-4`) SHALL 提供脱离在线环境的原始记录离线复算途径. 驱动与复算共享强类型 JSON/CSV 记录结构与结构化用例状态码, 移除历史 `e1-analyzer/v2` / `e6-analyzer/v2` 等版本字段. 离线复算遇原始文件损坏或观测查询错误时 SHALL 显式报错, 原始目录保持只读完整.

#### Scenario: 实验服务已停止后重算结果

- **WHEN** 停止运行中的 Fabric, PostgreSQL 与 Agent 服务后, 仅凭运行清单与原始记录执行 `Exp-1` ~ `Exp-4` 离线复算
- **THEN** 复算输出确定性汇总表与图表数据, 原始运行目录文件 SHA-256 保持不变

#### Scenario: 原始记录损坏或上游级联失败在离线复算中确定性呈现

- **WHEN** 原始证据 JSON 损坏, 采样富化读取失败, 或用例因前置失败被结构化标记为 `upstream_blocked`
- **THEN** 离线复算显式报告损坏文件与解析错误, 并依据结构化分类码精确归类 `upstream_blocked`, 不依赖脆弱错误消息匹配
