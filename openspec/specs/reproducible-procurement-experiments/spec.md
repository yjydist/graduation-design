# reproducible-procurement-experiments Specification

## Purpose

为跨域采购协议提供可配对执行的中心化与 Fabric 实验配置, 使每次对照使用相同的授权和业务判据, 并使干净环境下的实验结果能够追溯到夹具, 请求, 状态版本及业务主库事实.

## Requirements

### Requirement: 四组核心论文实验套件与自动临时实例隔离
`grad exp` SHALL 提供与论文第 5 章对应的四组轻量实验 (`Exp-1` 双模式 800/1200 元 MCP 采购闭环, `Exp-2` 覆盖 SG1-SG6 的约 18 项安全边界回归, `Exp-3` 动态调整与原生事件实时撤销延迟, `Exp-4` 四配置性能对比与 1/2/4/8 跳开销), 默认自动创建独立 `--ephemeral` 实例并在结束后销毁, 导出脱敏 `summary.json` 与论文制表 CSV.

#### Scenario: 实验在隔离临时实例运行并自动清理
- **WHEN** 用户执行 `grad exp --suite Exp-1 --out .local/exp1`
- **THEN** 命令在独立临时实例跑通 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 双模式 800 元成单及 1200 元拒单, 写出脱敏 `summary.json` 与 CSV, 并自动销毁该临时实例

### Requirement: 原生事件驱动实时撤销延迟实测
`Exp-3` SHALL 执行暂停/恢复, 撤销, 原子改派 (B1->B2) 与风控等级切换 (`NORMAL`/`ELEVATED`/`BLOCKED`) 完整轨迹, 并多轮实测记录 `RevokeGrant` 提交 -> Fabric SmartBFT 确认 -> C 网关收到原生 `ChaincodeEvents` 失效缓存 -> 下一次凭失效路径请求被拒的端到端延迟与零漏放. 实验驱动 SHALL 通过 C 网关受管理令牌保护的结构化 `GET /events` 接口观测事件到达时间与区块号, 而非解析进程文本日志.

#### Scenario: 实测撤销提交到缓存失效拦截延迟
- **WHEN** `Exp-3` 执行多轮 `G1` 撤销并通过 `GET /events` 确认失效事件到达后凭 `G2` 发起下单
- **THEN** 输出各轮提交与事件生效延迟 CSV, 且事件失效后的每次下单请求均返回 `ANCESTOR_INACTIVE`

### Requirement: 四配置同输入性能对照与委托深度扩展
`Exp-4` SHALL 在同一采购夹具与 OPA 策略下对比四组配置: `C0` (隔离在实验包内的集中式 SQLite 对照库), `B0` (朴素逐键查链无缓存), `B1` (单次合约聚合 `VerifyChainState` 无缓存) 与 `B2` (合约聚合 + 原生 `ChaincodeEvents` 内存缓存 + 静态验签缓存), 校验四组业务放行/拒绝语义一致, 并测量 1/2/4/8 跳委托深度延迟与证据包字节开销. `C0` 的集中式快照表 SHALL 仅存在于实验对照实现中, 不混入生产域数据库结构.

#### Scenario: 四配置输出一致准入语义与分阶段延迟 CSV
- **WHEN** 执行 `grad exp --suite Exp-4 --out .local/exp4`
- **THEN** 四组配置对相同输入产生一致允许/拒绝结果, 并输出包含 P50/P95/均值分阶段延迟的 `comparison.csv` 与 1/2/4/8 跳 `depth.csv`

### Requirement: 撤权异常轮次可追溯

Exp-3 SHALL 保存已观测的撤权轮次, 包括异常放行, 并以实际结果计算汇总. `request_to_result_ms` 记录客户端收到下一次下单结果的时刻与发起撤销之间的间隔.

#### Scenario: 撤权事件后意外放行

- **WHEN** 撤权事件已观测但样本返回放行
- **THEN** 明细和汇总记录该结果, 实验命令返回失败.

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
