## Why

会话只有一次引导. 恢复草稿, 续期指针及进程内重复的管理 HTTP 编解码让研究机制难以辨认.

## What Changes

- **BREAKING** 使用场景内协作执行一次引导, 确认登记后交付, 去除自动续期, 重签恢复, 任务接续和管理 HTTP.
- 保留域内签名, 真实 DID 解析与挑战准入, 显式换钥补发, 双模式和原子改派.
- 任务标识冲突直接拒绝, 异常中止本轮操作. 下单幂等保持.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `agent-tool-runtime` 收束身份和授权生命周期与装配权限.
- `embedded-demo-console` 移除恢复操作和任务重试.
- `direct-access-gateway` 由会话内读取审计和事件.

- `reproducible-procurement-experiments` 通过进程内事件源读取撤权时刻.

## Impact

影响 procurement, lifecycle, web, exp, framework 钱包端口, 存储适配器及契约. 不引入新的协议依赖.
