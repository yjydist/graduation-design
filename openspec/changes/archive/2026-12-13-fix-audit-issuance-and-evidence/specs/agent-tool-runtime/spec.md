## ADDED Requirements

### Requirement: 签发与出示的边界

认证 SHALL 核对域, 签发者版本及声明集合. 委托与任务 SHALL 在签发前固定首次入参, 不因跳数改变而跨钱包重绑. 钱包启动 SHALL 核对已登记密钥与文档. 改派绑定的凭证永久撤销时返回原委托 ID 与 STATE_CONFLICT. 出示按路径选认证. list_tasks 支持 after 和 next 游标并限制每页读取量与字节数.

#### Scenario: 中断重试
- **WHEN** 委托在远端凭证查询中断后用原操作 ID 提高限额
- **THEN** 拒绝异参, 原参数可继续.

#### Scenario: 直达路径
- **WHEN** A 的新认证尚未交付, C0 直达 B1 的任务仍有效
- **THEN** 仅使用 B 和 C 的认证完成出示.

#### Scenario: 查询大任务
- **WHEN** 一个钱包页超过 20 条或编码预算 256 KiB
- **THEN** 客户端用响应的 next 作为下一页 after, 从首条未返回任务继续.

#### Scenario: 恢复旧密钥
- **WHEN** 本地已引导的钱包版本早于登记版本且没有匹配的候选密钥
- **THEN** 拒绝启用该钱包.

#### Scenario: 重试认证
- **WHEN** 同一认证 ID 改变了允许披露的声明集合
- **THEN** 返回 STATE_CONFLICT, 保留原认证范围.
