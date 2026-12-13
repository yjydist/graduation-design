# 收敛授权框架与演示验收

## Why

复用演示实例时存在误清理, 已失效身份关联被视为成功和改派后买家不同步的问题. 根授权规则也分散在任务签发与链码中.

## What Changes

- **BREAKING** 销毁实例要求显式命名. 区分单次验收与批量清理.
- 统一根授权规则, 校验恢复钱包, 明确关联与改派的终态.
- 合并重复的控制台操作与测试装配. 明确实验批次和真实模型证据边界.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` - 定向销毁和链码构建.
- `authorization-registry` - 根规则选择与链上许可范围.
- `agent-tool-runtime` - 钱包恢复, 身份关联和改派重试.
- `embedded-demo-console` - 两个改派入口的行为一致.
- `permissioned-ledger` - 对齐容错探针实际提交的交易.
- `reproducible-procurement-experiments` - 模型参数与验证记录.

## Impact

保留单 Go 模块, 固定 Fabric 和两个授权模式. 不增加运行依赖, 新授权模式, 新实验套件或运维平台.
