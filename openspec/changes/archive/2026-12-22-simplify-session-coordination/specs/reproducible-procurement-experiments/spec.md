## MODIFIED Requirements

### Requirement: 原生事件驱动实时撤销延迟实测
`Exp-3` SHALL 执行暂停/恢复, 撤销, 原子改派 (B1->B2) 与风控等级切换 (`NORMAL`/`ELEVATED`/`BLOCKED`) 完整轨迹, 并执行可配置多轮 (默认不少于 10 轮) 实测撤销延迟与零漏放. `request_to_confirmation_ms`, `request_to_event_ms` 和 `request_to_result_ms` SHALL 从客户端发起撤销管理请求开始计时, 分别止于客户端收到 Fabric 提交确认, C 网关收到原生 `ChaincodeEvents` 并失效缓存, 以及客户端收到下一次下单的实际结果. 实验驱动 SHALL 通过 C 网关进程内只读事件接口观测事件到达时间与区块号, 对观测时间差实施非负保护, 并导出单轮明细与汇总统计 CSV (`revocation_summary.csv`).

#### Scenario: 实测撤销提交到缓存失效拦截延迟
- **WHEN** `Exp-3` 执行默认不少于 10 轮 `G1` 撤销并通过 只读事件接口 确认失效事件到达后凭 `G2` 发起下单
- **THEN** 输出各轮明细 `revocation.csv` 与含均值/P50/P95/最大值的 `revocation_summary.csv`, 且事件失效后的每次下单请求均返回 `ANCESTOR_INACTIVE` 且零漏放
