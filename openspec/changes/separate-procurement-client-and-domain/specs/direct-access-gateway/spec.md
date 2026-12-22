## MODIFIED Requirements

### Requirement: 内嵌 OPA 动态准入与 SQLite 原子提交

通用框架准入网关 SHALL 通过 `VerificationState`, `Store`, `PolicyEvaluator` 与 `BusinessHandler` 完成请求准入, 不耦合具体业务表或商品语义. 存储端口仅要求写入挑战, 读取挑战, 原子提交准入和记录拒绝. 无需提供风控管理, 审计查询, 事件读取或日志服务. 挑战和准入 HTTP 入口 SHALL 支持独立装配业务网关. 存储适配器 SHALL 将业务处理器绑定到当前事务, 框架端口仅接收业务事实和待授权的写入操作. 网关在本地 `BEGIN IMMEDIATE` 原子事务内结合可信时钟源 (到期当秒拒绝), 挑战消费, 任务风控等级 (`NORMAL`/`ELEVATED`/`BLOCKED`), 通用委托约束核验 (按签名键前缀 `request.`, `disclosed.`, `business.` 分别读取请求属性, 已验签披露和可信业务事实, 禁止跨来源回退) 及 OPA 策略求值完成最终裁决, 通过后执行业务写入并同事务提交审计记录.

#### Scenario: SD-JWT 可选披露属性参与委托约束与策略核验
- **WHEN** 委托 `Rights.Constraints` 包含可选属性约束 (如 `disclosed.department == "procurement"`), 持有者在 SD-JWT 中披露匹配值与隐藏/不匹配值分别发起请求
- **THEN** 披露匹配值时约束核验通过并进入业务执行. 未披露或值不匹配时网关在最终事务内拒绝并返回 `POLICY_DENIED`

#### Scenario: 风险升级为 ELEVATED 后拒单但允许询价
- **WHEN** 采购业务插件挂载到 C 节点网关且任务风控等级更新为 `ELEVATED`, B1 持有效委托先后发起 `quote.read` 与 `order.create`
- **THEN** 询价通过, 下单被 OPA 策略拒绝并返回 `POLICY_DENIED`

#### Scenario: 到期当秒在最终事务内拒绝执行
- **WHEN** 请求进入最终事务时网关统一时钟已到达或超过委托或报价的有效期
- **THEN** 网关返回 `GRANT_EXPIRED` 或业务拒绝原因 `QUOTE_EXPIRED`, 不产生业务写入

#### Scenario: 独立业务只提供准入所需的存储能力
- **WHEN** 替代存储仅实现四项准入操作并绑定非采购业务
- **THEN** 网关可正常签发挑战, 核验请求并记录允许或拒绝. 无需模拟管理接口, 事件服务或日志.
