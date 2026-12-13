## Why

全仓审计发现实例恢复可能丢失数据, 任务重试可能继续使用旧额度, 持久实例会因材料到期失去可用性, 实验结果也可能误判或混用.

## What Changes

- 按实例创建归属执行失败清理, 严格核对采购任务重试参数.
- 恢复到期身份材料与 MCP 令牌, 对外区分账本不可用与授权拒绝.
- 对控制台任务与委托树分页, 隔离实验输出并验证共识暂停证据.
- 复用共享 HTTP 响应与网关核验类型.

## Capabilities

### Modified Capabilities

- `multi-instance-demo-cli`: 安全清理, 材料更新与共识故障检测.
- `embedded-demo-console`: 任务创建与分页查询.
- `agent-tool-runtime`: 调用令牌续用与轮换.
- `direct-access-gateway`: 账本读取异常的分类.
- `reproducible-procurement-experiments`: 产物隔离与委托拓扑记录.

## Impact

Go CLI, Fabric 适配器, SQLite 钱包, HTTP 控制台, 实验 CSV 与实现契约. 已有账本记录和审计保持可读.
