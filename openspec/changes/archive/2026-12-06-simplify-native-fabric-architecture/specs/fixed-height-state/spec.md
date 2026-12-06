# Spec Delta

## REMOVED Requirements

### Requirement: 所有依赖固定同一高度
**Reason**: 不再由 C 端自建 PostgreSQL 区块重放镜像来拼装固定高度视图, 改由 Fabric Peer 原生单个 `TxSimulator` 执行 `EvaluateTransaction("VerifyChainState")` 原子获取同一世界状态快照下的完整校验结果.
**Migration**: 参见 `authorization-registry` 的 `单次原子快照协同核验查询` 需求.

### Requirement: 历史复查与在线检查分离
**Reason**: 移除自建 `fabric_block` 与 `fabric_version` 全量区块历史表, 直接使用 Fabric 链码原生 `stub.GetHistoryForKey` 提供历史变更审计.
**Migration**: 参见 `authorization-registry` 的 `原生链码变更事件发布与键历史审计` 需求.

### Requirement: 查询失败不退回最新状态
**Reason**: 已移除自建多表快照视图, 链码单次 `VerifyChainState` 本身要么在单快照内完整成功要么直接报错 (fail-closed).
**Migration**: 参见 `authorization-registry` 的 `单次原子快照协同核验查询` 需求.

### Requirement: 检查点异常停止在线检查
**Reason**: 不再维护 PostgreSQL `fabric_head` 区块检查点重放状态机.
**Migration**: 参见 `direct-access-gateway` 的 `原生链码事件驱动内存缓存与断流降级` 需求.

### Requirement: 验证结果可追溯
**Reason**: 不再在决策表中保存探针交易与自建区块检查点元数据; 精简后的审计记录直接由 `direct-access-gateway` 的 SQLite `decisions` 表保存.
**Migration**: 参见 `direct-access-gateway` 的 `不可变报价, 额度核验与唯一幂等下单` 需求.

### Requirement: 提交探针限定状态新鲜度
**Reason**: 移除每 1 秒向账本刷屏提交空探针交易及单调时钟过期窗口机制, 改由 Fabric 原生 `network.ChaincodeEvents` 在撤销/状态变更提交瞬间推送失效本地缓存, 断流自动降级直查链码.
**Migration**: 参见 `direct-access-gateway` 的 `原生链码事件驱动内存缓存与断流降级` 需求.

### Requirement: 状态源抽象与底层持久化机制解耦
**Reason**: 不再需要为 PostgreSQL 区块镜像和中心化镜像维护重型双层状态源接口, 改为 `internal/service` 依赖极简 `LedgerClient` 接口 (分别由 `internal/fabric` 和 `Exp-4` 的 `C0` SQLite 实现).
**Migration**: 参见 `agent-tool-runtime` 的单向依赖边界与 `reproducible-procurement-experiments` 的 `C0` 基线需求.
