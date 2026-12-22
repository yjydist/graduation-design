# 精简演示和实验的运行管理

## Why

毕设需要可重复启动的演示和独立的论文实验. 自定义临时分配, 手动分域启动, 旧目录回收和任意输出路径让每次改动都要同时考虑多种启动与销毁条件, 还让命令行和实验各自承担启动失败后的回收.

## What Changes

- **BREAKING** 重置只处理当前工作区的默认演示, 保留旧版目录及历史材料. 遇到影响归属判断的冲突时停止并报告.
- **BREAKING** 实验固定写入工作区的 `.local/experiments/run-*`, 删除 `--out`, 保留路径和挂载保护.
- **BREAKING** 临时实例只允许新建并自动命名, 移除指定名称启动和恢复. 创建失败由创建方回收, 实验结束默认归还, `--keep-instance` 可保留已启动的现场.
- **BREAKING** 取消手动前台分域启动, 保留供托管子进程使用的隐藏 `serve` 和独立域钱包, 端口及 HTTP 交互.
- **BREAKING** 取消 `scenario fault` 及其专用探针, 继续使用四个 SmartBFT 排序节点.
- **BREAKING** 取消 `grant` 与 `risk` 命令, 保留授权和风控机制, 双模式演练和检视.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` 收窄公开命令, 分开演示和临时实例的生命周期, 限定清理范围.
- `project-task-interface` 保持五个任务和独立重置, 调整实验入口与产物位置.
- `permissioned-ledger` 保留许可通道拓扑, 移除故障注入验收.
- `reproducible-procurement-experiments` 固定每批输出目录, 明确临时实例交接和失败语义.

## Impact

涉及 `cmd/grad`, `cmd/grad-clean`, `internal/lifecycle`, `internal/workspace`, `internal/exp`, `internal/fabric` 及对应测试, 操作指南和接口契约. 不增加依赖, 不迁移历史报告, 不改变认证, 委托, 准入或论文采样判据.
