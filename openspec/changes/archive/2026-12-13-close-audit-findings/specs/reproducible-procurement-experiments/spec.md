## ADDED Requirements

### Requirement: 区分凭证摘要与签名拒绝证据

Exp-2 SHALL 将与登记凭证摘要不一致的用例标明为摘要核对. 离线协议测试须单独验证签发者签名拒绝.

#### Scenario: 凭证摘要不匹配

- **WHEN** 改动出示中的签发者令牌导致其摘要与登记不同
- **THEN** Exp-2 记录摘要不符用例的拒绝结果.
