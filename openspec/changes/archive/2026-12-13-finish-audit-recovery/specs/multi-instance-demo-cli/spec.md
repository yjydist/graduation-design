## ADDED Requirements

### Requirement: 容错演练与实例管理互斥

容错演练 SHALL 在同一实例锁内完成停机, 探测和恢复. 所有 Compose 调用 SHALL 绑定同一实例分配. 演练开始时两个测试排序节点 SHALL 均在运行.

#### Scenario: 演练期间停止实例
- **WHEN** 操作者在容错演练运行期间执行停止命令
- **THEN** 停止命令在演练恢复后执行, 演练不会再次启动排序节点
