# reproducible-procurement-experiments Specification

## Purpose

为跨域采购协议提供可配对执行的中心化与 Fabric 实验配置, 使每次对照使用相同的授权和业务判据, 并使干净环境下的实验结果能够追溯到夹具, 请求, 状态版本及业务主库事实.

## Requirements

### Requirement: 四组核心论文实验套件与自动临时实例隔离
`grad exp` SHALL 提供与论文第 5 章对应的四组轻量实验 (`Exp-1` 双模式 800/1200 元 MCP 采购闭环, `Exp-2` 覆盖 SG1-SG6 含 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 双模式, SD-JWT 自定义披露属性约束, 业务拒因精细校验, 拒绝审计落库与 MCP 跨角色越权的安全回归, `Exp-3` 动态调整与多轮原生事件撤销延迟, `Exp-4` 四配置公平性能对照与 1/2/4/8 跳同路径开销), 默认自动创建独立 `--ephemeral` 实例并在结束后销毁, 导出脱敏 `summary.json` 与论文制表 CSV.

#### Scenario: 实验在隔离临时实例运行并自动清理
- **WHEN** 用户执行 `grad exp --suite Exp-1 --out .local/exp1`
- **THEN** 命令在独立临时实例跑通 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 双模式 800 元成单及 1200 元拒单, 写出脱敏 `summary.json` 与 CSV, 并自动销毁该临时实例

#### Scenario: Exp-2 覆盖双模式根授权, 自定义披露属性, MCP 越权与拒绝审计
- **WHEN** 用户执行 `grad exp --suite Exp-2 --out .local/exp2`
- **THEN** 套件校验 `RESOURCE_PREAUTH` 的资源域权威撤下以及 `DOMAIN_AUTHORITY` 的发起域权威更换, 验证两种模式下既有路径均失效且旧权威签发新根委托均被拒, 并验证 `RESOURCE_PREAUTH` 路径在资源权威恢复后重新放行
- **AND** 套件校验 SD-JWT 自定义披露属性约束放行与拒绝, MCP 跨角色工具越权拒绝, 精确业务拒因 (`QUOTE_EXPIRED`/`AMOUNT_LIMIT_EXCEEDED`), 且校验放行与代表性拒绝用例均产生可核验审计记录

### Requirement: 原生事件驱动实时撤销延迟实测
`Exp-3` SHALL 执行暂停/恢复, 撤销, 原子改派 (B1->B2) 与风控等级切换 (`NORMAL`/`ELEVATED`/`BLOCKED`) 完整轨迹, 并执行可配置多轮 (默认不少于 10 轮) 实测撤销延迟与零漏放. `request_to_confirmation_ms`, `request_to_event_ms` 和 `request_to_result_ms` SHALL 从客户端发起撤销管理请求开始计时, 分别止于客户端收到 Fabric 提交确认, C 网关收到原生 `ChaincodeEvents` 并失效缓存, 以及客户端收到下一次下单的实际结果. 实验驱动 SHALL 通过 C 网关受管理令牌保护的 `GET /events` 接口观测事件到达时间与区块号, 对跨进程时间差实施非负保护, 并导出单轮明细与汇总统计 CSV (`revocation_summary.csv`).

#### Scenario: 实测撤销提交到缓存失效拦截延迟
- **WHEN** `Exp-3` 执行默认不少于 10 轮 `G1` 撤销并通过 `GET /events` 确认失效事件到达后凭 `G2` 发起下单
- **THEN** 输出各轮明细 `revocation.csv` 与含均值/P50/P95/最大值的 `revocation_summary.csv`, 且事件失效后的每次下单请求均返回 `ANCESTOR_INACTIVE` 且零漏放

### Requirement: 四配置同输入性能对照与委托深度扩展
`Exp-4` SHALL 在同一采购夹具, OPA 策略与磁盘 WAL SQLite 存储下对比 `C0` (实验包内的集中式 SQLite 对照库), `B0` (逐键查链无缓存), `B1` (合约聚合核验无缓存) 和 `B2` (合约聚合核验, 原生事件快照缓存, 静态验签与 DID 摘要缓存). 四组 SHALL 校验放行与拒绝结果一致. `comparison.csv` SHALL 按配置与业务结果分别统计均值/P50/P95, 其中 `committed_transaction` SHALL 覆盖审计写入及 SQLite `COMMIT` 返回. `depth.csv` SHALL 使 1/2/4/8 跳全部执行同一 `ALLOW` 询价路径. `C0` 的集中式快照表 SHALL 仅存在于实验对照实现中, 不混入生产域数据库结构.

#### Scenario: 四配置输出一致准入语义与分阶段延迟 CSV
- **WHEN** 执行 `grad exp --suite Exp-4 --out .local/exp4`
- **THEN** 四组配置均在磁盘 WAL SQLite 上对相同输入产生一致允许/拒绝结果, `comparison.csv` 将 `P1 (ALLOW)` 与 `P2 (POLICY_DENIED)` 分开汇总至少 20 样本的 P50/P95/均值, `depth.csv` 中 1/2/4/8 跳全部返回 `ALLOW` 并输出对应延迟与证据字节开销, `summary.json` 中的 Exp-4 条目和所有 Exp-4 CSV 数据行均标为 `paper`

### Requirement: 撤权异常轮次可追溯

Exp-3 SHALL 保存已观测的撤权轮次, 包括响应放行或订单审计确认的成交, 并以实际结果计算汇总. `request_to_result_ms` 记录客户端收到下一次下单结果的时刻与发起撤销之间的间隔.

#### Scenario: 撤权事件后意外放行

- **WHEN** 撤权事件已观测但样本返回放行
- **THEN** 明细和汇总记录该结果, 实验命令返回失败.

#### Scenario: 拒绝响应与审计订单矛盾

- **WHEN** 撤权后下单返回预期或非预期拒绝码, 或结果不可用, 但审计查到本轮任务订单
- **THEN** 明细保留拒绝码, 本轮计为异常放行并进入汇总, 实验命令返回失败.

### Requirement: Exp-1 采购结果断言

Exp-1 的确定性客户端和模型客户端 SHALL 核对 P1 与 P2 的商品及报价金额, P1 对应报价的成交回执, 以及 P2 的 `AMOUNT_LIMIT_EXCEEDED` 拒绝原因.

#### Scenario: 工具返回空回执或其他拒绝原因
- **WHEN** P1 缺少成交回执或 P2 返回其他拒绝原因
- **THEN** Exp-1 报告失败

### Requirement: 采购样本与模型工具回传

Exp-4 配对样本与演示命令 SHALL 核对 P1 和 P2 报价, P1 成交回执及 P2 超额拒单原因. Exp-1 模型客户端 SHALL 校验并保留函数工具类型和调用 ID.

#### Scenario: 过期报价
- **WHEN** P2 返回 QUOTE_EXPIRED
- **THEN** 判定失败, 排除该样本.

#### Scenario: 回传询价结果
- **WHEN** 模型以 function 类型调用询价
- **THEN** 下一轮保留原类型和调用 ID, 工具响应引用同一 ID.

### Requirement: 风险拒绝与深度采样校验

实验 SHALL 校验风险拒绝的具体原因, 深度预热和计时样本 SHALL 校验 B1 的 P1 单件报价和任务.

#### Scenario: 错误证据
- **WHEN** 风险测试因报价过期而拒绝或深度采样返回空报价
- **THEN** 实验失败并给出原因.

### Requirement: 论文采样与冒烟采样标识
`Exp-4` 论文采样 SHALL 每配置每结果及每跳数至少各采集 20 个预热后有效样本并标为 `paper`. `--samples` 小于 20 SHALL 仅用于冒烟验证并标为 `smoke`. 两种标识 SHALL 写入 `summary.json` 的 Exp-4 条目和每张 Exp-4 CSV 的 `sampling_mode` 列.

#### Scenario: 标明低于论文下限的冒烟数据
- **WHEN** 执行 `grad exp --suite Exp-4 --samples 1 --out .local/exp4-smoke`
- **THEN** 每配置每结果及每跳数均采集 1 个预热后有效样本, `summary.json` 中的 Exp-4 条目和所有 Exp-4 CSV 数据行均标为 `smoke`

### Requirement: 隔离实验输出并记录委托路径拓扑

一次实验 SHALL 写入独立的运行子目录. 深度样本 SHALL 记录实际核验的身份与域认证数量.

#### Scenario: 在同一输出根目录重复运行实验

- **WHEN** 后一次实验开始并在写入部分文件后失败
- **THEN** 先前运行的报告和数据保持成套可读.

#### Scenario: 比较 1, 2, 4, 8 跳询价路径

- **WHEN** 生成 depth.csv
- **THEN** 每行同时提供跳数, 路径涉及的身份数与域认证数.

### Requirement: 区分凭证摘要与签名拒绝证据

Exp-2 SHALL 将与登记凭证摘要不一致的用例标明为摘要核对. 离线协议测试须单独验证签发者签名拒绝.

#### Scenario: 凭证摘要不匹配

- **WHEN** 改动出示中的签发者令牌导致其摘要与登记不同
- **THEN** Exp-2 记录摘要不符用例的拒绝结果.

### Requirement: 模型实验输入与证据
模型端点和模型名 SHALL 配对提供且仅用于包含 Exp-1 的运行. 论文选用的正式批次须可追溯到输入参数与产物摘要, 确定性与真实模型调用分开标注.

#### Scenario: 只提供模型名
- **WHEN** 命令仅指定模型名
- **THEN** 启动 Fabric 前拒绝, 不生成确定性结果
