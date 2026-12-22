## MODIFIED Requirements

### Requirement: 一次性挑战签发与防重放消费
通用资源准入网关 SHALL 通过 `POST /auth/challenges` 签发包含 32 字节无填充 base64url 随机 `nonce` 与 30 秒有效期的一次性挑战, 绑定 `actor`, `taskId`, `requestHash` 与受众 `aud`, 并实施过期挑战自动清理与轻量请求频率保护. 持有者 `KB-JWT` 验证通过后, 挑战 SHALL 在本地事务内原子标记为已消费, 重复使用返回 `CHALLENGE_REPLAY`.

#### Scenario: 已消费挑战重放被拦截
- **WHEN** 客户端携带已被消费的 `challengeId` 再次提交 `POST /access/execute`
- **THEN** 网关拒绝执行并返回 `CHALLENGE_REPLAY`, 不产生业务副作用

#### Scenario: 过期挑战清理与风控写入任务存在性校验
- **WHEN** 历史挑战超过有效期后网关受理新请求, 或管理端对不存在的任务 ID 调用 `PUT /risk/{task}`
- **THEN** 过期挑战记录被安全清理, 不存在的任务风控写入被网关拒绝并返回明确错误

#### Scenario: 任务详情读取风险
- **WHEN** 管理端对已登记任务更新风险并刷新任务详情
- **THEN** 详情反映新风险, 准入在事务中读取最新值. 系统 SHALL 停止提供独立 GET /risk/{task}.
