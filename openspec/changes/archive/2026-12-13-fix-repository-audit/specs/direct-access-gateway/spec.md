## ADDED Requirements

### Requirement: 区分账本读取故障与授权状态

网关 SHALL 将状态读取故障记录为 STATE_UNAVAILABLE, 保留实际缺失或无效授权记录的既有拒绝码.

#### Scenario: 读取委托路径期间底层状态暂不可用

- **WHEN** 某一域记录或凭证读取失败
- **THEN** 返回并记录 STATE_UNAVAILABLE.
