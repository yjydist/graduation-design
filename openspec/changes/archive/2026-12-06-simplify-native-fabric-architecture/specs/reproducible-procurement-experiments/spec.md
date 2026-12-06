# Spec Delta

## ADDED Requirements

### Requirement: 四组核心论文实验套件与自动临时实例隔离
`grad exp` SHALL 提供与论文第 5 章对应的四组轻量实验 (`Exp-1` 双模式 800/1200 元 MCP 采购闭环, `Exp-2` 覆盖 SG1-SG6 的约 18 项安全边界回归, `Exp-3` 动态调整与原生事件实时撤销延迟, `Exp-4` 四配置性能对比与 1/2/4/8 跳开销), 默认自动创建独立 `--ephemeral` 实例并在结束后销毁, 导出脱敏 `summary.json` 与论文制表 CSV.

#### Scenario: 实验在隔离临时实例运行并自动清理
- **WHEN** 用户执行 `grad exp --suite Exp-1 --out .local/exp1`
- **THEN** 命令在独立临时实例跑通 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 双模式 800 元成单及 1200 元拒单, 写出脱敏 `summary.json` 与 CSV, 并自动销毁该临时实例

### Requirement: 原生事件驱动实时撤销延迟实测
`Exp-3` SHALL 执行暂停/恢复, 撤销, 原子改派 (B1->B2) 与风控等级切换 (`NORMAL`/`ELEVATED`/`BLOCKED`) 完整轨迹, 并多轮实测记录 `RevokeGrant` 提交 -> Fabric SmartBFT 确认 -> C 网关收到原生 `ChaincodeEvents` 失效缓存 -> 下一次凭失效路径请求被拒的端到端延迟与零漏放.

#### Scenario: 实测撤销提交到缓存失效拦截延迟
- **WHEN** `Exp-3` 执行多轮 `G1` 撤销并紧随事件到达后凭 `G2` 发起下单
- **THEN** 输出各轮提交与事件生效延迟 CSV, 且事件失效后的每次下单请求均返回 `ANCESTOR_INACTIVE`

### Requirement: 四配置同输入性能对照与委托深度扩展
`Exp-4` SHALL 在同一采购夹具与 OPA 策略下对比四组配置: `C0` (集中式 SQLite), `B0` (朴素逐键查链无缓存), `B1` (单次合约聚合 `VerifyChainState` 无缓存) 与 `B2` (合约聚合 + 原生 `ChaincodeEvents` 内存缓存 + 静态验签缓存), 校验四组业务放行/拒绝语义一致, 并测量 1/2/4/8 跳委托深度延迟与证据包字节开销.

#### Scenario: 四配置输出一致准入语义与分阶段延迟 CSV
- **WHEN** 执行 `grad exp --suite Exp-4 --out .local/exp4`
- **THEN** 四组配置对相同输入产生一致允许/拒绝结果, 并输出包含 P50/P95/均值分阶段延迟的 `comparison.csv` 与 1/2/4/8 跳 `depth.csv`

## REMOVED Requirements

### Requirement: 三种对照配置共享业务准入语义
**Reason**: 升级为更清晰的四配置对照 (`C0`/`B0`/`B1`/`B2`), 直观量化单次合约聚合与原生事件缓存两级轻量化收益.
**Migration**: 替换为 `四配置同输入性能对照与委托深度扩展`.

### Requirement: C0 使用可在锁后复核的中心化一致快照
**Reason**: PostgreSQL 中心化快照简化为 SQLite `BEGIN IMMEDIATE` 事务并合入四配置对照需求.
**Migration**: 替换为 `四配置同输入性能对照与委托深度扩展`.

### Requirement: 使用固定夹具和可查询的实验记录复跑
**Reason**: 合并入 `四组核心论文实验套件与自动临时实例隔离`.
**Migration**: 替换为 `四组核心论文实验套件与自动临时实例隔离`.

### Requirement: 首轮三组配对核对两档订单的业务结果
**Reason**: 合并入 `四组核心论文实验套件与自动临时实例隔离` 与 `四配置同输入性能对照与委托深度扩展`.
**Migration**: 替换为 `四组核心论文实验套件与自动临时实例隔离`.

### Requirement: 正式实验固定可重建的运行输入
**Reason**: 移除针对多容器浏览器工作台的 `backendSha256` 远端交叉校验与 Git 脏树阻断脚手架.
**Migration**: 在 `summary.json` 中简洁记录构建与实例参数.

### Requirement: 每次运行保留可核对的原始结果和缺测原因
**Reason**: 合并入 `四组核心论文实验套件与自动临时实例隔离`.
**Migration**: 替换为 `四组核心论文实验套件与自动临时实例隔离`.

### Requirement: 撤销窗口使用网关定案的实测证据
**Reason**: 移除旧版 1s/5s/15s 探针过期窗口与删失统计, 改为实测原生 `ChaincodeEvents` 实时撤销生效延迟.
**Migration**: 替换为 `原生事件驱动实时撤销延迟实测`.

### Requirement: 正式结果由可定位的原始文件离线复算
**Reason**: 不再拆分 `experiment:run` 与 `experiment:analyze` 双阶段管线, 由 `grad exp` 同步输出原始 JSON 与汇总 CSV.
**Migration**: 直接使用 `grad exp --suite <name> --out <dir>`.

### Requirement: 本科毕设精简四组核心实验套件
**Reason**: 升级为基于原生 Fabric 能力与自动临时实例隔离的新四组核心实验套件.
**Migration**: 替换为 `四组核心论文实验套件与自动临时实例隔离`.
