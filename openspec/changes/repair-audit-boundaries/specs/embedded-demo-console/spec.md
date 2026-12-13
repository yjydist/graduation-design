## ADDED Requirements

### Requirement: 实例操作者凭据保护控制台写操作

控制台 SHALL 在同源检查之外验证该实例的操作者凭据. 操作端 CLI SHALL 提供会话入口.

#### Scenario: 本机进程缺少操作者凭据

- **WHEN** 本机进程发起控制台写请求且未提供有效凭据
- **THEN** 服务端返回 `UNAUTHORIZED`, 不执行写操作.

### Requirement: 任务标识与详情查询

采购场景和控制台创建任务 SHALL 拒绝 `.` 和 `..`, 并通过查询参数支持读取已有此类标识的详情.

#### Scenario: 点路径任务标识

- **WHEN** 操作者创建点路径标识的任务
- **THEN** 返回 `INVALID_SCHEMA`, 不提交账本.
