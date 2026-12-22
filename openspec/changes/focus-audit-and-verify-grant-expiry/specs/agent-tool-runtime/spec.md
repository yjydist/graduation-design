## ADDED Requirements

### Requirement: 改派收缩有效期

采购签发者 SHALL 在风险升高时将替代委托期限限制在短期窗口内, 且不得越过父级期限或扩大其他权限.

#### Scenario: 风险恢复

- **WHEN** 短期授权签发后风险恢复正常
- **THEN** 不延长已经签署的截止时间, 到期即失效.
