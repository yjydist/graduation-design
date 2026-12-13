## ADDED Requirements

### Requirement: 定向销毁与可重复构建
单实例销毁 SHALL 显式提供非空名称. 链码构建 SHALL 排除 Git 版本戳, 保留部署字节核对.

#### Scenario: 缺少目标
- **WHEN** 执行 grad destroy 且未给出实例名
- **THEN** 命令在访问实例资源前失败, 不选择 demo
