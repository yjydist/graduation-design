## ADDED Requirements

### Requirement: 登记与历史响应的编码预算
链码 SHALL 在任务登记时预留状态变更和分页空间, 在登记或替换委托时核对完整快照的编码大小. GetHistoryForKey SHALL 返回最多 256 KiB 的 entries 页, 首次读取最近一页, 按 before 交易 ID 向前续读, 各页内按提交先后排列.

#### Scenario: 历史跨越多页且存在同秒交易
- **WHEN** 用前一页返回的 before 继续读取同一键
- **THEN** 新读取的较早记录可依次前置, 不重不漏, 末页省略 before. 无效游标明确报错.

#### Scenario: 任务或委托单条合规但后续读写会超限
- **WHEN** 计入 JSON 转义后, 任务取消写回或新叶的整链快照超出对应预算
- **THEN** 登记或替换返回 INVALID_SCHEMA, 不写入候选对象, 不撤销原委托.

#### Scenario: 增加无关权威范围
- **WHEN** 同一域新增与当前任务无关的权威映射
- **THEN** 快照只保留本任务用到的权威映射, 单键读取仍返回完整域记录.
