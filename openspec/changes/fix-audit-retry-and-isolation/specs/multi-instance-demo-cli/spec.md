## ADDED Requirements

### Requirement: 服务存活期间恢复底座

grad up SHALL 修复未就绪实例的 Fabric 服务, 并复用属于当前分配的存活服务进程.

#### Scenario: 链码停止后重复启动

- **WHEN** 托管服务仍在运行但链码停止, 操作者重新执行 up
- **THEN** 恢复就绪并保留原 PID, 后续可正常销毁该实例.
