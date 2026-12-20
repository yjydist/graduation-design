# reproducible-procurement-experiments Specification

## Purpose

为跨域采购协议提供可配对执行的中心化与 Fabric 实验配置, 使每次对照使用相同的授权和业务判据, 并使干净环境下的实验结果能够追溯到夹具, 请求, 状态版本及业务主库事实.

## Requirements

### Requirement: 四组论文实验与临时实例隔离

`grad exp` SHALL 在独立临时 Fabric 实例中执行所选套件, 默认结束后仅销毁本次创建的实例, 导出脱敏 `summary.json` 和各套件 CSV. Exp-1 对照两种根授权下的采购结果, Exp-2 验证 SG1-SG6, Exp-3 验证动态调整与多轮原生事件撤销延迟, Exp-4 对照四种配置和 1/2/4/8 跳开销. 实验复用采购场景与域间协议, 无需外部智能体, 工具服务或控制台.

#### Scenario: 实验在隔离临时实例运行并自动清理

- **WHEN** 用户执行 `grad exp --suite Exp-1 --out .local/exp1`
- **THEN** 确定性客户端在独立临时实例中执行 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 两种模式, 各取得一笔 800 元订单及一次 1200 元超额拒绝, 写出 `summary.json` 与四行数据的 `functional.csv`, 自动销毁该实例

#### Scenario: Exp-2 覆盖双模式根授权, 自定义披露属性及拒绝审计

- **WHEN** 用户执行 `grad exp --suite Exp-2 --out .local/exp2`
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

Exp-1 的确定性客户端和受控模型客户端 SHALL 使用相同的 B1 钱包与 C 网关, 在两种根授权下分别对 P1 和 P2 各询价一件并凭本次报价下单. 单笔上限为 100000 分. 两种客户端均须核对任务, 买家, 商品, 数量, 报价金额, 成交回执与超额拒因. 成交时 SHALL 核对钱包提交, C 决策和订单回执的请求摘要有效且一致. `functional.csv` 保留模式, 商品, 金额, 询价和下单工具名, 预期码, 实测码和客户端类型.

#### Scenario: 同一额度下的两种商品

- **WHEN** B1 分别取得 P1 的 80000 分报价和 P2 的 120000 分报价并提交订单
- **THEN** P1 返回 `ALLOW` 及与任务, 买家, 报价和金额匹配的回执, P2 返回 `POLICY_DENIED` 和 `AMOUNT_LIMIT_EXCEEDED` 且无订单

#### Scenario: Exp-1 独立核对 P2 无订单

- **WHEN** 任一根授权下, 确定性客户端或受控模型客户端收到 P2 超额拒绝且无成交回执
- **THEN** 通过 C 的订单历史按本次任务和报价 ID 核对全部订单页. 发现匹配订单或查询失败时, 本例失败, 不生成成功的四例结果.

#### Scenario: 工具返回空回执或其他拒绝原因

- **WHEN** P1 缺少成交回执, 回执与报价不符或 P2 返回其他拒绝原因
- **THEN** Exp-1 报告失败

#### Scenario: P1 成交回执绑定本次订单请求

- **WHEN** 确定性客户端或受控模型客户端核对 P1 成交回执
- **THEN** 钱包提交的订单请求摘要, C 决策的 `requestHash` 与订单回执的 `requestHash` 均须为有效且相同的 SHA-256 摘要. 任一缺失, 格式错误或不一致时, 本例失败, 不生成成功的四例结果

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

`--openai-endpoint` 与 `--model` SHALL 配对提供且仅用于包含 Exp-1 的运行. 实验固定任务, 买家, 授权, 商品和数量, 受控模型只可调用 `request_quote(productId)` 与 `create_order(quoteId)`. 论文正式批次须可追溯到输入参数与产物摘要, 分开标注确定性和真实模型调用.

#### Scenario: 只提供模型名

- **WHEN** 命令仅指定模型名
- **THEN** 启动 Fabric 前拒绝, 不生成确定性结果

#### Scenario: 显式选择受控模型

- **WHEN** 用户为 Exp-1 配齐模型参数
- **THEN** 仅向模型提供本例询价和下单所需的业务信息及工具结果, 按实际调用与 C 的裁决核对四例, `client` 标为 `openai-compatible`. 未选择模型时不调用模型, `client` 标为 `deterministic`

#### Scenario: 模型改变实验输入或未完成采购

- **WHEN** 模型传入 `taskId`, 身份或数量等额外参数, 改选商品, 使用非本例报价, 调用未提供的工具, 或未完成规定调用
- **THEN** 实验停止该例并报告失败, 不执行越界调用, 不以确定性结果补齐, 不把本地拒绝记为 C 的裁决

#### Scenario: 区分新旧采样

- **WHEN** 实验报告或论文引用不同调用路径的批次
- **THEN** 保留历史批次和原始标识, 单独注明旧 MCP 采购与三角色验证的适用范围. 新路径的采购和签发角色结论只引用对应的实测记录, 受控模型调用不计入性能样本

### Requirement: 撤权查账与回执确认
实验 SHALL 在成功计数前验证报价和成交回执. Exp-3 明细用 order_check 标出查账结果, 汇总用 unconfirmed 单列未确认样本.

#### Scenario: 撤权后无法核实成交
- **WHEN** 未观测到明确放行且查询订单失败
- **THEN** order_check 为 ERROR, allowed_after_event 留空并报告实验失败, 不计作已核实拒绝.

#### Scenario: 观察到的回执与本次请求不符
- **WHEN** 钱包提交摘要与决策不符, 或撤权后响应为空, 任务或动作错配
- **THEN** 报告实验失败, 不把空响应计作明确放行.

### Requirement: 论文实验独立准备采购任务

`grad exp` SHALL 能在四域已就绪且没有预置采购任务的临时实例中运行单项和全部套件. 每个套件自行准备所需任务和委托, 保持现有买家配置, 交易判据, 计时边界与输出格式. 默认演示的状态和重置不得干扰实验.

#### Scenario: 单独运行 Exp-1

- **WHEN** 单独选择 Exp-1 的确定性客户端或受控模型客户端, 启动时钱包中没有任务
- **THEN** 实验分别为资源方预授权和采购方权威授权准备 B1 的三跳委托, 两种客户端沿用单笔 1000 元的相同输入和判据, 每批核对 800 元成交及 1200 元超额拒绝共 4 例

#### Scenario: 单项或全部套件使用独立环境

- **WHEN** 默认演示已有订单或其元数据损坏, 选择 Exp-2, Exp-3, Exp-4 或 `all`
- **THEN** 各套件无需读取演示任务或借用演示钱包, 不依赖先运行 Exp-1. 当且仅当批次包含 Exp-2 或 Exp-3 时注册 B2 买家. Exp-4 计时排除任务准备
- **AND** 即使 `.local/demo` 损坏为普通文件, 仍可在 `.local/experiments` 创建批次. 输出路径本身经过普通文件时仍报错

#### Scenario: 演示父目录无法遍历

- **WHEN** `.local/demo` 缺少搜索权限或符号链接形成循环
- **THEN** 可在独立的 `.local/experiments` 创建批次. 输出路径本身经过该阻塞位置时须报错, 不改动演示目录

#### Scenario: 重置期间保留实验现场

- **WHEN** 实验正在运行或通过 `--keep-instance` 保留现场时, 操作者重置默认演示
- **THEN** 实验的进程, 容器, 卷, 钱包和独立报告目录不受影响. 实验默认仍只自动清理本次创建的临时分配

### Requirement: 实验输出避开演示重置范围

实验 SHALL 在启动临时实例和创建批次目录之前按目录身份检查输出的实际位置, 拒绝落入默认演示可清理范围或占用演示管理锁及共享启动锁路径的 `--out`, 并指出可用的独立输出位置.

#### Scenario: 输出路径指向演示数据

- **WHEN** 绝对路径, 相对路径或通过已有父目录符号链接解析后的输出位置指向演示重置范围, 包括同一工作区的大小写别名和同一目录的不同挂载路径
- **THEN** 命令返回非零, 不创建实验批次或实例, 不修改已有数据
- **AND** 即使重置在路径检查期间移除了演示目录, 实验也不得在原位置重建目录并写入报告

#### Scenario: 输出路径在符号链接后回到上级目录

- **WHEN** 绝对或相对 `--out` 含有 `link/../reports`, 且 `link` 指向已有目录
- **THEN** 从链接目标处理 `..`. 解析后进入新旧演示, 旧演示回收暂存区或保留锁时, 在创建目录和实例前拒绝. 指向独立目录时, 只在实际指定的位置创建批次

#### Scenario: 单独挂载演示子目录

- **WHEN** Linux 将新旧演示目录内部的子目录单独绑定挂载到工作区外, 包括从演示目录内另挂的卷中绑定子目录, 输出位置直接或通过符号链接指向该挂载点或其下尚未创建的子路径
- **THEN** 在创建批次或实例前拒绝输出, 允许独立挂载的相邻报告目录

#### Scenario: 尚未创建的锁存在等价名称

- **WHEN** 文件系统将输出路径中的名称视为保留锁名的大小写别名, 包括长 s (U+017F) 与普通 s 的等价形式
- **THEN** 在创建目录前拒绝该锁及其子路径, 原锁名仍可用于启动与重置

#### Scenario: 输出路径占用演示管理锁

- **WHEN** 输出位置直接或经已有符号链接指向 `.local/locks/` 下的 `instance-demo`, `foreground-demo`, `tokens-demo` 或其子路径, 即使锁文件尚未创建
- **THEN** 命令在创建目录或分配实例前拒绝该位置, 提示独立输出目录, 不影响后续演示启动和重置

#### Scenario: 输出路径占用分配锁或 Fabric 工具锁

- **WHEN** 共享锁尚未创建, 输出位置直接或经父目录链接指向 `.local/locks/allocation`, `.local/locks/fabric-tools` 或其子路径
- **THEN** 实验在创建批次和分配实例前拒绝该位置, 提示独立输出目录, 两把锁仍能正常取得. 同前缀的相邻目录不受影响

#### Scenario: 正常论文报告跨重置保留

- **WHEN** 使用独立输出目录完成实验并成功重置演示
- **THEN** 原批次的 CSV 和 `summary.json` 内容不变, 后续运行仍写入新批次
