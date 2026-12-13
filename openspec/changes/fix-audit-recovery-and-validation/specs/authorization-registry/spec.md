## ADDED Requirements

### Requirement: 登记键与管理操作完整性

链码 SHALL 仅允许根记录省略 ID, 拒绝唯一注册机构暂停自身, 保留账本读取失败的 STATE_UNAVAILABLE 语义. 历史记录 SHALL 按交易由旧到新排列.

#### Scenario: 无效写入
- **WHEN** 登记空 ID 的非根记录或唯一注册机构尝试暂停自身
- **THEN** 拒绝写入且原状态保持不变.

#### Scenario: 撤销期间读取失败
- **WHEN** 查询撤销资格所需的账本记录失败
- **THEN** 返回 STATE_UNAVAILABLE, 保留原委托.

#### Scenario: 同秒多次变更
- **WHEN** 创建, 暂停和恢复发生在同一秒内
- **THEN** 查询按提交先后返回这三条历史.
