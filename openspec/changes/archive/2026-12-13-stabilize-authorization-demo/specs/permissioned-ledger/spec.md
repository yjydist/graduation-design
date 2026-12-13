## MODIFIED Requirements

### Requirement: SmartBFT 单排序节点容错与常规交易恢复
4 个 SmartBFT 排序节点停止 1 个且至少 2 个业务 Peer 在线时, 通道 SHALL 通过常规 `SubmitTransaction` 继续共识出块; 停止 2 个排序节点时共识暂停, 恢复后自动恢复出块.

#### Scenario: 停止一个排序节点后继续确认交易
- **WHEN** 停止 `orderer-d` 后提交新的任务登记交易 (`RegisterTask`)
- **THEN** 其余 3 个 SmartBFT 排序节点继续达成共识并成功确认交易
