## MODIFIED Requirements

### Requirement: 不可变报价, 额度核验与唯一幂等下单
采购业务插件 (`internal/procurement`) SHALL 作为外挂 `BusinessHandler` 实现本地商品目录 (P1=80000 分, P2=120000 分) 询价与下单. 为 `quote.read` 生成绑定 `actor`, `taskId` 与商品的不可变报价. 处理 `order.create` 时, 网关 SHALL 在同一事务内先按 `(actor, taskId, action, idempotencyKey)` 检查既有幂等订单 (同键同摘要直接返回原回执, 不受后续报价过期或风控变化阻断. 同键异摘要返回 `IDEMPOTENCY_CONFLICT`). 对首次提交, 采购插件 SHALL 核验原报价归属, 有效期和唯一消费 (`quote` 唯一约束), 并提供可信总额. 网关 SHALL 强制执行签名额度约束与策略后调用业务写入. 采购节点 SHALL 仅向会话内受控调用者提供原始决策与订单读取. 页面按任务查询经核对的证据.

#### Scenario: 800 元成单与 1200 元超额拒单
- **WHEN** `G2` 单笔上限为 1000 元, B1 分别凭有效报价提交 800 元 (P1) 与 1200 元 (P2) 下单请求
- **THEN** 800 元订单成功落库并记录 `ALLOW` 决策. 1200 元订单返回 `POLICY_DENIED` (业务原因 `AMOUNT_LIMIT_EXCEEDED`) 且无订单写入

#### Scenario: 相同业务键重试保持幂等
- **WHEN** B1 订单已成交, 即使随后超过报价 30 秒有效期或任务风控升级, B1 使用相同 `idempotencyKey` 与相同请求摘要持新挑战重试 `order.create`
- **THEN** 网关直接返回已提交的原 `orderId` 回执且不生成重复订单

#### Scenario: 同一张报价无法更换幂等键重复下单
- **WHEN** B1 凭已成功下单的 800 元报价 `quoteId`, 更换新的 `idempotencyKey` 与新挑战再次发起 `order.create`
- **THEN** 采购业务插件拒绝重复消费该报价, 不创建第二笔订单
