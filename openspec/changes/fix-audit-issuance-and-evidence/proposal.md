# 修复签发重试, 实例隔离与实验判定

## Why

中断后同一操作可接受不同的授权参数. 凭证半交付, 观察响应过大和错误的实验判定会掩盖失败.

## What Changes

绑定首次请求, 检查钱包恢复与归属, 区分永久拒绝, 精简证明和控制台响应, 增加任务分页, 完善离线事务与实验断言.

## Capabilities

### Modified Capabilities

- `agent-tool-runtime` 固定签发意图, 恢复钱包, 按路径出示和分页查询.
- `multi-instance-demo-cli` 校验工作区归属, 区分同名分配.
- `embedded-demo-console` 绑定报价商品, 精简总览, 报告事件读取错误.
- `reproducible-procurement-experiments` 校验风险原因和逐跳报价.

## Impact

涉及钱包本地材料, MCP 工具, 控制台, CLI, 实验与测试替身. 无新增依赖.
