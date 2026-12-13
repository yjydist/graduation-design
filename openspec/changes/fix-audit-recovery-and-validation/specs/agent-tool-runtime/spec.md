## ADDED Requirements

### Requirement: 任务与改派重试隔离

采购任务 SHALL 在首次登记前绑定完整创建参数. 改派 SHALL 按任务和操作 ID 隔离签名及目标路径预期. 已提交且永久失效的改派 SHALL 返回带委托 ID 的 STATE_CONFLICT.

#### Scenario: 登记后交付中断
- **WHEN** 用同一任务 ID 修改目标或跳数后重试
- **THEN** 返回 STATE_CONFLICT, 原请求可以继续.

#### Scenario: 放弃未提交的改派
- **WHEN** 目标取得新路径后以新操作 ID 发起同条款改派
- **THEN** 使用新操作开始时的目标路径, 不复用旧草稿.

#### Scenario: 反向改派后重放
- **WHEN** 已交付的改派被反向改派撤销后重试
- **THEN** 明确返回终态冲突与原改派的委托 ID.

### Requirement: 任务发现与钱包预检

MCP SHALL 读取任务的当前登记状态. 域间委托查询 SHALL 按页返回完整记录. 询价缺少钱包路径时 SHALL 在申请挑战前失败.

#### Scenario: 取消与大量委托
- **WHEN** 任务已取消或单任务历史超过单次响应限制
- **THEN** 任务列表显示已取消状态, 终端与控制台可读取完整委托历史.

#### Scenario: 路径缺失
- **WHEN** 同一主体连续对无路径任务询价
- **THEN** 不消耗该主体的挑战配额.
