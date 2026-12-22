# 集中核验订单证据

## Why

采购域已核对原始报价与订单. 页面还要分别对模型和预设重新拼接决定与回执, 容易遗漏矛盾.

## What Changes

- **BREAKING** 按任务提供由 C 核实的成交证据. 浏览器关联本轮意图, 共享即时回执处理, 未确认结果禁止重下.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `embedded-demo-console` 本轮成交依据和刷新恢复.

## Impact

采购任务观测和内嵌控制台. 保留 B 钱包与实验的独立核对.
