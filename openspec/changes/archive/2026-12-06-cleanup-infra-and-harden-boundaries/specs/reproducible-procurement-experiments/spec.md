# reproducible-procurement-experiments Spec Delta

## MODIFIED Requirements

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
