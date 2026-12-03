# 通用认证与委托框架

`grad/framework` 只向内依赖 `grad/protocol`. 保持业务无关, 禁止导入 MCP 或 LLM SDK.

- `ledger/` 定义状态源, 历史快照与登记写入端口.
- `identity/`, `delegation/`, `policy/`, `gateway/`, `wallet/` 分别维护身份, 委托, 策略, 网关准入与隔离钱包. 领域包拥有自己的数据类型和端口, 禁止导入传输及数据库或 Fabric 驱动.
- `storage/` 实现领域仓储, Fabric 状态与中心化对照源. PostgreSQL 初始化表结构集中在 `storage/postgres/schema.sql`.
- `transport/` 实现 mTLS, HTTP 解码与错误映射, 以及脱敏. 含密钥, 披露材料与原始令牌的数据留在适配边界内.
- `cmd/fwctl/` 负责运维入口与适配器装配. `testkit/` 维护框架复用与安全边界夹具.

修改状态源或网关时, 核对固定高度, 原探针期限, 锁后策略复核与原子提交. 钱包发送动作前持久化意图, 网络请求在数据库锁外进行.
