# 统一管理审计和实验查账

## Why

最近 200 行和历史分页两条路径可能给出不同实验结论. 买家查询令牌已无产品用途.

## What Changes

- **BREAKING** 订单和决策统一按游标取页, 删除独立历史路径和买家审计授权. 所有实验读取完整必要证据, 控制台继续按任务观察.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` 每个分配只保存一份共享管理凭据.
- `agent-tool-runtime` 隔离钱包不再提供本人审计客户端.
- `direct-access-gateway` 管理端独占有界分页查询.
- `reproducible-procurement-experiments` 跨页查账和失败判据.

## Impact

C 管理 API, 实例凭据, 实验和终端. 不变更协议证据或交易结果.
