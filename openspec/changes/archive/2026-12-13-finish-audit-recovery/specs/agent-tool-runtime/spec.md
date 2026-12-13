## ADDED Requirements

### Requirement: 未登记草稿恢复与交付冲突

钱包 SHALL 仅在确认账本未登记时替换过期的签名草稿. 域认证延迟提交成功时 SHALL 按账本摘要交付原签名. 改派已提交且接收钱包路径被其他操作替换时 SHALL 返回 `STATE_CONFLICT`, 携带已提交的委托 ID 和原因 `WALLET_PATH_CHANGED`. MCP 撤销说明 SHALL 匹配链码权限.

#### Scenario: 账本恢复后重试签发
- **WHEN** 账本恢复时未登记的签名草稿已过期
- **THEN** 重试签发生成有效签名并完成登记

#### Scenario: 改派等待期间路径变更
- **WHEN** 改派已提交且目标钱包安装了其他操作的新路径
- **THEN** 重试报告终态冲突并保留已安装路径

## MODIFIED Requirements

### Requirement: 委托操作身份与交付恢复

MCP 委托 SHALL 接收 `operationId`. 同一任务内重复使用同一操作 ID 时复用原签发, 不同操作 ID 可在原授权撤销后按相同条款签发新委托. 已提交的改派在钱包暂时交付失败时 SHALL 返回 `DELIVERY_PENDING` 和新委托 ID.

#### Scenario: 相同条款重新签发

- **WHEN** 原委托已撤销, A 使用新操作 ID 再次提交同一组参数
- **THEN** 登记新委托并保留原委托的撤销状态.

#### Scenario: 改派先提交后交付失败

- **WHEN** 改派提交成功, 新钱包暂时无法接收
- **THEN** 返回待交付状态和已登记 ID, 相同请求可恢复交付.
