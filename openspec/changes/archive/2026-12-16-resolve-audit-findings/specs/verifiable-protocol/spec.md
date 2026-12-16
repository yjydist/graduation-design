## MODIFIED Requirements

### Requirement: 证据包逐跳单调收缩与持有者绑定核验
协议核 SHALL 验证包含通用访问请求 (`resource`, `action`, `taskId`, 受众字段 `aud`, `idempotencyKey` 与通用业务属性集合), 任务规格, `challengeId`, 叶子 SD-JWT (`KB-JWT`), 祖先凭证, 委托链与域认证的访问证据包, 校验 `KB-JWT` 对 `nonce`, `aud`, `requestHash` 与 `chainHash` 的持有者绑定, 并验证委托逐跳单调收缩 (`resources`/`actions`/`audiences` 子集, 按 `request.`, `disclosed.`, `business.` 区分取值来源的 `constraints` 的 `max`/`min`/`in`/`eq` 单调收紧, 时间窗口收缩与剩余深度递减). 验证结果 SHALL 透出已核验的 `Disclosed` 声明集合, 禁止自委托 (`issuer == subject`), 并将任务取消与委托过期区分返回明确拒绝码.

#### Scenario: 委托逐跳收缩通过与权限扩张拒绝
- **WHEN** `G2` 满足相对 `G1` 的全部单调收缩条件且 `KB-JWT` 有效
- **THEN** 协议核判定通过并在核验结果中透出叶子 SD-JWT 的 `Disclosed` 声明; 若 `G2` 扩大约束上限, 动作集合或有效时间窗口, 返回 `DELEGATION_EXPANSION`

#### Scenario: 自委托与已取消任务被精确拒绝
- **WHEN** 委托的签发者与受托者为同一主体, 或访问引用了状态为 `CANCELLED` 的任务
- **THEN** 协议核分别拒绝自委托并针对已取消任务返回 `TASK_CANCELLED` 而非 `GRANT_EXPIRED`

## ADDED Requirements

### Requirement: 紧凑材料的最终大小与时间错误
签名, 披露出示与绑定 SHALL 在各自最终编码超过 256 KiB 时返回 INVALID_SCHEMA. 完整可读取且各跳状态正常的路径 SHALL 优先报告任务取消.

#### Scenario: 已取消任务同时到期
- **WHEN** 任务已取消, 活跃委托跨过到期秒
- **THEN** 到期前后均返回 TASK_CANCELLED. 仍保留失效祖先和读取失败的独立诊断.
