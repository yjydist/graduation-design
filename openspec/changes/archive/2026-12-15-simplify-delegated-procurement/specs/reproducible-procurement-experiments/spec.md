# 实验规范增量

## REMOVED Requirements

### Requirement: 四组核心论文实验套件与自动临时实例隔离

**Reason**: 旧套件要求使用已撤下的 MCP 接口进行采购和跨角色验证.
**Migration**: 使用隔离实例运行下述四组实验. Exp-1 通过 B1 钱包采购, Exp-2 在 A 域的委托签发入口核验角色.

## ADDED Requirements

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

## MODIFIED Requirements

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
