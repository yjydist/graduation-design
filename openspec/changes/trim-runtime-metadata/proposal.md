# 收缩运行环境元数据

## Why

两个 CLI 只从当前目录定位工作区. 进程归属已有实时核验, 维护另一份 PID 增加启动和退出故障点.

## What Changes

- **BREAKING** 删除任意起始路径参数和 serve.pid 的写入与清理. 保留工作区实体路径识别, 分配核验与停机重试.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` 工作区定位和进程归属以真实目录和进程为准.

## Impact

两个命令入口, workspace, lifecycle 及运行文档.
