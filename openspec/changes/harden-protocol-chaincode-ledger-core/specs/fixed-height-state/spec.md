# Spec Delta

## ADDED Requirements

### Requirement: 状态源抽象与底层持久化机制解耦

状态源契约 (`StateSource` / `HistoricalStateSource`) SHALL 面向领域层提供与数据库驱动和具体账本机制解耦的抽象接口, 不暴露 `pgx.Tx` 或强制非 Fabric 状态源构造虚假 `ProbeLease`. `StateSnapshot` SHALL 清晰区分 Fabric 与中心化检查点且不含无消费者死字段. 数据库会话咨询锁加锁或解锁失败时 SHALL 销毁底层连接不归还连接池; 意图锁存储 SHALL 禁止在 `FOR UPDATE` 行锁内发起远程网络调用, 且内存与 PostgreSQL 实现行为一致.

#### Scenario: 中心化与 Fabric 状态源共用无驱动泄漏契约

- **WHEN** 领域层通过通用状态源接口装配快照, 在业务锁后校验检查点并核验新鲜度
- **THEN** 领域层无需直接引入 `pgx.Tx`, Fabric 状态源校验区块与原探针期限, 中心化状态源校验主库版本且不构造虚假探针结构

#### Scenario: 会话咨询锁异常时销毁连接不泄漏锁

- **WHEN** PostgreSQL 会话级咨询锁在获取后上下文取消或 `pg_advisory_unlock` 失败
- **THEN** 事务辅助层接管并关闭该底层连接, 不将其归还 `pgxpool`, 后续并发请求可正常获取同一锁键

#### Scenario: 意图锁发送前不跨网络持有数据库行锁且双后端行为等价

- **WHEN** 钱包意图存储执行动作派发 (`DispatchClientAction`) 与报价绑定 (`SaveBoundQuote`/`GetBoundQuote`)
- **THEN** 派发前通过短事务校验 `sendRevision` 后释放数据库连接再发起网络请求, 不在 `FOR UPDATE` 事务内等待远程响应
- **AND** PostgreSQL 与内存两种存储实现均完整支持绑定报价读写与冲突判定, 且内存实现不返回 `pgx.ErrNoRows` 等数据库驱动哨兵错误

## MODIFIED Requirements

### Requirement: 所有依赖固定同一高度

系统 SHALL 从可信 Peer 按块序应用 `VALID` 交易写入并使区块变更原子可见, 在单个 `REPEATABLE READ` 只读事务内装配全部协议依赖 (`Root`, `Domain`, `Certification`, `Identity`, `Credential`, `Task`, `Link` 与委托链). 在线视图, 原始快照与中心化状态源 SHALL 共用同一依赖闭包与校验规则, 严禁硬编码域清单或主体 DID, 严禁账本层跨层读业务表, 事务内任一依赖查询失败 SHALL fail-closed 中止; 业务锁后发现检查点推进时 SHALL 回滚整次重验.

#### Scenario: 查询之间确认撤销

- **WHEN** 读取从已应用块 `h` 开始, 在查 `G0` 和 `G1` 之间应用含 `G1` 有效撤销的区块 `r`, 且 `r > h`
- **THEN** 当前读取的域, 身份, 凭证锚, 任务及委托依赖均为 `h` 的值, 采用 `r` 或更高视图的下一次读取看到 `G1` 为 `REVOKED`
- **AND** 定案前若发现检查点已推进, 重新装配全部依赖并核验新视图, 状态读取结果只陈述登记事实及新鲜度

#### Scenario: 同块包含有效和无效写入

- **WHEN** 同一区块包含有效撤销和 MVCC 无效的替换, 或应用该块时在写历史与更新检查点之间中断
- **THEN** 读取者只能看到应用前或完整应用后的视图, 无效交易不改变状态
- **AND** 恢复后同块有效写入及历史记录只应用一次

#### Scenario: 锁后共享锁定检查点变化触发整次重验

- **WHEN** 在线请求在检查点 `h_1` 完成初验并随后进入数据库锁阶段, 期间后台视图应用器将状态检查点推进至 `h_2`
- **THEN** 网关在共享锁定检查点检测到 `h_2 != h_1` 后回滚当前事务并基于 `h_2` 重新装配快照执行完整初验与锁后复核
- **AND** 若连续重验仍遇高度竞争, 返回 `409 STATE_CHANGED` 且不写入业务结果

#### Scenario: 事务内依赖查询异常严格失败且 Fabric 与中心化闭包一致

- **WHEN** 事务内读取 `link/%` 或关联实体记录遇到数据库错误或 JSON 损坏, 或以相同夹具分别通过 Fabric 视图与中心化状态源装配依赖闭包
- **THEN** 事务内读取错误立即中止快照装配并返回明确错误, 绝不静默跳过关联记录
- **AND** 两种状态源应用完全一致的委托深度上限, 父摘要核对与采购授权绑定加载规则, 且不跨层读取 `certification_outbox`/`certification_receipts`
