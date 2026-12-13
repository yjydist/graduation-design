## ADDED Requirements

### Requirement: 统一改派与重试
控制台 SHALL 独立展示委托树当前任务的到期时间和过期提示. 两个改派入口 SHALL 为当前任务同步新买家和叶委托, 旧报价保留原买家. 未知提交和待交付复用操作 ID. 确认未登记且签名密钥过旧的操作返回 STATE_CONFLICT 并结束重试.

#### Scenario: 委托树改派
- **WHEN** 在委托树中将演练任务从 B1 改派给 B2
- **THEN** 新询价由 B2 发起, 旧报价仍由 B1 提交

#### Scenario: 换钥后终止未登记的旧签名
- **WHEN** 改派提交前中断, 目标主体换钥, 重试的旧签名被拒且账本确认没有该委托
- **THEN** 返回操作 ID 和 STATE_CONFLICT, 下次新操作使用新 ID
