## ADDED Requirements

### Requirement: 钱包恢复和关联终态
已登记主体恢复时 SHALL 核对本地盐值与链上账号承诺. 身份关联仅对有效记录幂等成功, 待审批记录继续审批, 有效期内已撤销返回 STATE_CONFLICT, 超出窗口返回 GRANT_EXPIRED, 不得自动重建关联.

#### Scenario: 损坏的恢复材料
- **WHEN** 已登记主体的本地账号盐值缺失, 不足 16 字节或与链上账号承诺不匹配
- **THEN** 停止该钱包的恢复, 返回 STATE_CONFLICT 和主体名, 不生成新盐值

#### Scenario: 复用撤销后的关联
- **WHEN** 双方密钥版本不变, 已撤销的身份关联在期限内被再次请求
- **THEN** 返回 STATE_CONFLICT, 不产生新的审批或恢复操作
