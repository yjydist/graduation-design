## ADDED Requirements

### Requirement: 分域进程生命周期守卫

实例管理 SHALL 在分域前台进程运行时拒绝停止, 销毁和升级该实例.

#### Scenario: 分域进程尚未退出

- **WHEN** 操作者在分域进程仍运行时调用 `grad down` 或 `grad destroy`
- **THEN** 命令失败并提示先停止分域进程, 账本与实例文件继续保留.

### Requirement: 引导到期可恢复

未完成的实例引导 SHALL 能续期身份材料并创建有效演示路径.

#### Scenario: 引导中断后演示路径过期

- **WHEN** 已登记的演示路径过期且 T 未持久化就绪
- **THEN** 重试以仍有效或新登记的演示路径完成引导.
