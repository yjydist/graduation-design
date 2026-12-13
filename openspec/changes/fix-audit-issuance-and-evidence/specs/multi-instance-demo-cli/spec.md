## ADDED Requirements

### Requirement: 操作与重签的归属

操作命令 SHALL 校验工作区, 清理 SHALL 按分配标识隔离同名资源. 域重签完成前健康检查 SHALL 保留 reissueRequired.

#### Scenario: 同名实例残留
- **WHEN** 清理与命名实例重名的临时资源
- **THEN** 仅清理属于本工作区的临时分配.

#### Scenario: 中断恢复
- **WHEN** 新签发者认证已提交, 但持有者凭证注册或交付中断
- **THEN** 健康检查继续指明签发者, 显式重试并全部交付后清除提示.
