## MODIFIED Requirements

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
`Exp-3` SHALL 执行暂停/恢复, 撤销, 原子改派 (B1->B2) 与风控等级切换 (`NORMAL`/`ELEVATED`/`BLOCKED`) 完整轨迹, 并执行可配置多轮 (默认不少于 10 轮) 实测撤销延迟与零漏放. `request_to_confirmation_ms`, `request_to_event_ms` 和 `request_to_deny_ms` SHALL 从客户端发起撤销管理请求开始计时, 分别止于客户端收到 Fabric 提交确认, C 网关收到原生 `ChaincodeEvents` 并失效缓存, 以及客户端收到下一次下单的拒绝. 实验驱动 SHALL 通过 C 网关受管理令牌保护的 `GET /events` 接口观测事件到达时间与区块号, 对跨进程时间差实施非负保护, 并导出单轮明细与汇总统计 CSV (`revocation_summary.csv`).

#### Scenario: 实测撤销提交到缓存失效拦截延迟
- **WHEN** `Exp-3` 执行默认不少于 10 轮 `G1` 撤销并通过 `GET /events` 确认失效事件到达后凭 `G2` 发起下单
- **THEN** 输出各轮明细 `revocation.csv` 与含均值/P50/P95/最大值的 `revocation_summary.csv`, 且事件失效后的每次下单请求均返回 `ANCESTOR_INACTIVE` 且零漏放

### Requirement: 四配置同输入性能对照与委托深度扩展
`Exp-4` SHALL 在同一采购夹具, OPA 策略与磁盘 WAL SQLite 存储下对比 `C0` (实验包内的集中式 SQLite 对照库), `B0` (逐键查链无缓存), `B1` (合约聚合核验无缓存) 和 `B2` (合约聚合核验, 原生事件快照缓存, 静态验签与 DID 摘要缓存). 四组 SHALL 校验放行与拒绝结果一致. `comparison.csv` SHALL 按配置与业务结果分别统计均值/P50/P95, 其中 `committed_transaction` SHALL 覆盖审计写入及 SQLite `COMMIT` 返回. `depth.csv` SHALL 使 1/2/4/8 跳全部执行同一 `ALLOW` 询价路径.

#### Scenario: 四配置输出一致准入语义与分阶段延迟 CSV
- **WHEN** 执行 `grad exp --suite Exp-4 --out .local/exp4`
- **THEN** 四组配置均在磁盘 WAL SQLite 上对相同输入产生一致允许/拒绝结果, `comparison.csv` 将 `P1 (ALLOW)` 与 `P2 (POLICY_DENIED)` 分开汇总至少 20 样本的 P50/P95/均值, `depth.csv` 中 1/2/4/8 跳全部返回 `ALLOW` 并输出对应延迟与证据字节开销, `summary.json` 中的 Exp-4 条目和所有 Exp-4 CSV 数据行均标为 `paper`

## ADDED Requirements

### Requirement: 论文采样与冒烟采样标识
`Exp-4` 论文采样 SHALL 每配置每结果及每跳数至少各采集 20 个预热后有效样本并标为 `paper`. `--samples` 小于 20 SHALL 仅用于冒烟验证并标为 `smoke`. 两种标识 SHALL 写入 `summary.json` 的 Exp-4 条目和每张 Exp-4 CSV 的 `sampling_mode` 列.

#### Scenario: 标明低于论文下限的冒烟数据
- **WHEN** 执行 `grad exp --suite Exp-4 --samples 1 --out .local/exp4-smoke`
- **THEN** 每配置每结果及每跳数均采集 1 个预热后有效样本, `summary.json` 中的 Exp-4 条目和所有 Exp-4 CSV 数据行均标为 `smoke`
