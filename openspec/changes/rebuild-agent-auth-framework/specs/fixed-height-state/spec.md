# Spec Delta

## MODIFIED Requirements

### Requirement: 状态源抽象与底层持久化机制解耦

状态源契约 (`StateSource` / `HistoricalStateSource` 归属 `framework/ledger`) SHALL 向领域层提供与数据库驱动和具体账本解耦的抽象接口, 不暴露 `pgx.Tx` 或强制非 Fabric 状态源构造虚假 `ProbeLease`. `StateSnapshot` 清晰区分 Fabric 与中心化检查点且不含采购字段. 会话咨询锁异常时销毁底层连接. 通用发送意图锁存储 (`client_actions`) 禁止在 `FOR UPDATE` 锁内发起远程调用, 移除框架层采购报价专属存储接口.

#### Scenario: 中心化与 Fabric 状态源共用无驱动泄漏契约

- **WHEN** 框架领域层通过通用状态源接口装配快照, 在业务锁后校验检查点并核验新鲜度
- **THEN** 领域层无需直接引入 `pgx.Tx`, Fabric 状态源校验区块与原探针期限, 中心化状态源校验主库版本且不构造虚假探针结构

#### Scenario: 会话咨询锁异常时销毁连接不泄漏锁

- **WHEN** PostgreSQL 会话级咨询锁在获取后上下文取消或 `pg_advisory_unlock` 失败
- **THEN** 事务辅助层接管并关闭该底层连接, 不将其归还 `pgxpool`, 后续并发请求可正常获取同一锁键

#### Scenario: 意图锁发送前不跨网络持有数据库行锁且双后端行为等价

- **WHEN** 框架钱包意图存储 (`wallet.IntentStore`) 配合 `ExecutionScope.InvokeAction` 与 `ReconcileAction` 执行通用动作派发与停发核账
- **THEN** 派发前通过短事务校验 `sendRevision` 后释放数据库连接再发起网络请求, 不在 `FOR UPDATE` 事务内等待远程响应
- **AND** PostgreSQL 与内存两种存储实现行为完全一致, 且内存实现不返回 `pgx.ErrNoRows` 等数据库驱动哨兵错误
