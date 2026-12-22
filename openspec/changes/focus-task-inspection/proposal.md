# 按任务检视采购

## Why

批量盘点要求各域在登记后额外复制任务, 形成无关的跨域故障点. 风险也有重复读取入口.

## What Changes

- **BREAKING** 改用 grad inspect --task <ID> 检视单笔, 无参数保留身份和最近决策. 场景输出任务 ID. 删除任务枚举, 钱包任务副本和独立 GET 风险.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` 定向检视与演练输出.
- `agent-tool-runtime` 按登记读取任务并保留创建绑定和委托分页.
- `direct-access-gateway` 风险变更和任务观测.

## Impact

CLI, 钱包接口, SQLite, 采购域与使用文档. 旧数据保留.
