## Why

答辩和实验都可以在一次前台进程中完成. 跨次接续, 后台托管和实例盘点使验证成本超过教学需要.

## What Changes

- **BREAKING** 单工作区串行运行一次性会话. 退出清理, 不再接管旧实例, 删除后台管理命令及保留实验实例选项.
- 保留一条命令构建, 组网, 打开控制台, 并提供双模式无界面验证.
- 保留真实账本, 域钱包隔离, 事件及实验输出.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` 收敛到前台运行和受控回收.
- `project-task-interface` 明确简单启动和残留清理.
- `permissioned-ledger` 绑定一次性分配.
- `embedded-demo-console` 页面随演示进程退出.
- `reproducible-procurement-experiments` 移除保留现场, 串行运行.

## Impact

涉及 cmd, lifecycle, workspace, exp, Fabric 部署, mise 和运行文档. 保留历史目录与命名实例.
