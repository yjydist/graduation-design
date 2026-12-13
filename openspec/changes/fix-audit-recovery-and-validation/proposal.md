# 修复实例恢复, 委托重试与实验判定

## Why

启动中断可能误删已有钱包, 改派和任务重试可能混用历史意图. 实验只核对通用拒绝码会使论文样本失真.

## What Changes

- 保护已有目录和密钥, 保留换钥后显式重签入口.
- **BREAKING** 新改派按操作 ID 派生委托 ID, 区分终态冲突与暂时交付失败. 固定建任务参数, 刷新任务状态并分页读取委托.
- 修正链码登记和历史顺序, 减少重复读取与计算.
- 统一采购验收条件, 修复模型工具回传.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` 保护实例目录和密钥, 允许管理恢复.
- `agent-tool-runtime` 固定重试意图, 读取最新任务和完整委托, 预检购买路径.
- `authorization-registry` 限制非法写入与自暂停, 保留读取错误和交易顺序.
- `reproducible-procurement-experiments` 核对成交证据, 拒绝原因和模型工具类型.

## Impact

涉及 CLI, 域间 HTTP, 链码, MCP 和实验驱动. 不新增依赖, 不迁移已登记记录.
