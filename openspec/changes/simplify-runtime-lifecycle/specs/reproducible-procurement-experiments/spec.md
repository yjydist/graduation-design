## MODIFIED Requirements

### Requirement: 四组论文实验与临时实例隔离

`grad exp` SHALL 在独立临时 Fabric 实例中执行所选套件, 默认结束后仅销毁本次创建的实例, 导出脱敏 `summary.json` 和各套件 CSV. Exp-1 对照两种根授权下的采购结果, Exp-2 验证 SG1-SG6, Exp-3 验证动态调整与多轮原生事件撤销延迟, Exp-4 对照四种配置和 1/2/4/8 跳开销. 实验复用采购场景与域间协议, 无需外部智能体, 工具服务或控制台.

#### Scenario: 实验在隔离临时实例运行并自动清理

- **WHEN** 用户执行 `grad exp --suite Exp-1`
- **THEN** 确定性客户端在独立临时实例中执行 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 两种模式, 各取得一笔 800 元订单及一次 1200 元超额拒绝, 写出 `summary.json` 与四行数据的 `functional.csv`, 自动销毁该实例

#### Scenario: 已启动的实验失败或被取消

- **WHEN** 临时实例已就绪, 创建实验客户端或执行任意套件失败, 或收到取消
- **THEN** 默认只回收本次分配, 保留已写出的批次文件. 实验失败与回收失败均须报告, 不把失败标为整批成功

#### Scenario: 显式保留已启动的实例

- **WHEN** 实验指定 `--keep-instance` 并成功启动临时实例
- **THEN** 无论后续实验成功或失败, 均报告临时实例名并保留该分配用于检视和定向销毁. 该选项不保留启动失败的分配

#### Scenario: Exp-2 覆盖双模式根授权, 自定义披露属性及拒绝审计

- **WHEN** 用户执行 `grad exp --suite Exp-2`
- **THEN** 套件校验 `RESOURCE_PREAUTH` 的资源域权威撤下以及 `DOMAIN_AUTHORITY` 的发起域权威更换, 验证两种模式下既有路径均失效且旧权威签发新根委托均被拒, 并验证 `RESOURCE_PREAUTH` 路径在资源权威恢复后重新放行
- **AND** 套件校验 SD-JWT 自定义披露属性约束的放行与拒绝, 精确业务拒因 (`QUOTE_EXPIRED` 和 `AMOUNT_LIMIT_EXCEEDED`), 核对放行与代表性拒绝的审计记录, 在 `security.csv` 记录各例预期码, 实测码与意外订单数

#### Scenario: Exp-2 在实际签发入口验证角色

- **WHEN** 在有效任务内以买家 B1 为签发者请求向 B2 委托未超限的额度, 再由有权签发的 A1 向 B2 委托相同额度
- **THEN** A 域拒绝 B1 的请求, 返回 `UNAUTHORIZED`, 不新增委托或订单. A1 的委托成功且登记的签发者为 A1. SG2 将拒绝用例记为 `delegate-cross-role`, 缺失路由或传输失败不能计为通过

#### Scenario: 按实验所需配置第二个买家

- **WHEN** 运行单项实验或 `--suite all`
- **THEN** 仅当包含 Exp-2 或 Exp-3 时创建拥有独立身份与钱包的 B2, 供 Exp-2 验证委托角色, 持有者和报价归属, 供 Exp-3 验证从 B1 到 B2 的原子改派及后续风控. B2 不调用模型
- **AND** Exp-4 的 `C0`, `B0`, `B1`, `B2` 始终表示四种性能配置, 采购主体均为 B1, 计时不含模型推理
- **AND** 四种配置均核对单件报价, P1 成交回执和 P2 超额拒因及无订单. 仅对 C 网关执行计时, 不引入 Exp-1 的钱包提交, C 决策和订单回执三处请求摘要比对

#### Scenario: Exp-4 在网关计时外核对超额拒绝

- **WHEN** 任一配置完成预热和正式采样, P2 下单均返回超额拒绝
- **THEN** 在计时外检查该配置独立存储的全部订单页. 任一预热或采样的 P2 任务和报价 ID 同时匹配某笔订单, 或订单查询失败, 则该组实验失败. 其他任务或报价的订单不影响判定.

### Requirement: 四配置同输入性能对照与委托深度扩展
`Exp-4` SHALL 在同一采购夹具, OPA 策略与磁盘 WAL SQLite 存储下对比 `C0` (实验包内的集中式 SQLite 对照库), `B0` (逐键查链无缓存), `B1` (合约聚合核验无缓存) 和 `B2` (合约聚合核验, 原生事件快照缓存, 静态验签与 DID 摘要缓存). 四组 SHALL 校验放行与拒绝结果一致. `comparison.csv` SHALL 按配置与业务结果分别统计均值/P50/P95, 其中 `committed_transaction` SHALL 覆盖审计写入及 SQLite `COMMIT` 返回. `depth.csv` SHALL 使 1/2/4/8 跳全部执行同一 `ALLOW` 询价路径. `C0` 的集中式快照表 SHALL 仅存在于实验对照实现中, 不混入生产域数据库结构.

#### Scenario: 四配置输出一致准入语义与分阶段延迟 CSV
- **WHEN** 执行 `grad exp --suite Exp-4`
- **THEN** 四组配置均在磁盘 WAL SQLite 上对相同输入产生一致允许/拒绝结果, `comparison.csv` 将 `P1 (ALLOW)` 与 `P2 (POLICY_DENIED)` 分开汇总至少 20 样本的 P50/P95/均值, `depth.csv` 中 1/2/4/8 跳全部返回 `ALLOW` 并输出对应延迟与证据字节开销, `summary.json` 中的 Exp-4 条目和所有 Exp-4 CSV 数据行均标为 `paper`

### Requirement: 论文采样与冒烟采样标识
`Exp-4` 论文采样 SHALL 每配置每结果及每跳数至少各采集 20 个预热后有效样本并标为 `paper`. `--samples` 小于 20 SHALL 仅用于冒烟验证并标为 `smoke`. 两种标识 SHALL 写入 `summary.json` 的 Exp-4 条目和每张 Exp-4 CSV 的 `sampling_mode` 列.

#### Scenario: 标明低于论文下限的冒烟数据
- **WHEN** 执行 `grad exp --suite Exp-4 --samples 1`
- **THEN** 每配置每结果及每跳数均采集 1 个预热后有效样本, `summary.json` 中的 Exp-4 条目和所有 Exp-4 CSV 数据行均标为 `smoke`

## ADDED Requirements

### Requirement: 固定批次目录与实际位置保护

实验 SHALL 在当前工作区的 `.local/experiments/` 下创建唯一的 `run-*` 批次目录并输出路径, 不接受 `--out`. 创建批次和临时实例前检查固定输出路径, 拒绝通过符号链接或挂载别名写入受保护目录.

#### Scenario: 用户指定输出根目录

- **WHEN** 执行 `grad exp --out <目录>`
- **THEN** 返回非零, 不创建批次或启动临时实例

#### Scenario: 输出路径被重定向

- **WHEN** `.local` 或 `.local/experiments` 是符号链接或普通文件, 或实际输出位置与演示, 实例或管理锁目录重叠, 或无法完成必要的挂载检查
- **THEN** 创建批次和实例前失败并报告原因, 不修改已有数据

#### Scenario: 单独挂载演示子目录

- **WHEN** Linux 将演示目录下的子目录绑定挂载为固定输出目录, 包括从演示目录内另挂的卷中绑定子目录
- **THEN** 在创建批次或实例前拒绝输出, 允许独立的相邻报告目录

#### Scenario: 正常论文报告跨重置保留

- **WHEN** 使用独立输出目录完成实验并成功重置演示
- **THEN** 原批次的 CSV 和 `summary.json` 内容不变, 后续运行仍写入新批次

## REMOVED Requirements

### Requirement: 实验输出避开演示重置范围

**Reason**: 删除任意输出目录及其别名解析, 路径隔离适用于固定的批次根目录.

**Migration**: 移除调用参数 `--out`, 使用命令打印的新批次路径. 历史报告按原位置保留.
