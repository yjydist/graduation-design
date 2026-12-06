# Spec Delta

## REMOVED Requirements

### Requirement: 六模块单向依赖与框架零业务零传输耦合
**Reason**: 移除 `go.work` 六模块工作区与平行的通用框架/业务应用双套分层, 回归单一 `go.mod` 与深模块单向依赖结构.
**Migration**: 参见 `agent-tool-runtime` 的单 `go.mod` 依赖边界要求与 `design.md`.

### Requirement: 声明式可扩展根授权模式与通用域权威
**Reason**: 不再构建独立的多业务插件注册框架; 保留并聚焦毕设所需的 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 双模式根授权与域权威机制.
**Migration**: 参见 `authorization-registry` 的 `固定信任根, 域资格管理与 T 离线可用性` 与 `任务委托路径约束, 动态控制与并发版本保护` 需求.

### Requirement: 通用单调收缩约束算子引擎
**Reason**: 不再维护独立的动态算子注册插件框架; 通用 `max`/`min`/`in`/`eq` 单调收缩规则直接内聚在 `internal/protocol` 纯协议核中.
**Migration**: 参见 `verifiable-protocol` 的 `证据包逐跳单调收缩与持有者绑定核验` 需求.

### Requirement: 插件化通用资源网关与多业务零修改验证
**Reason**: 移除为证明框架通用性而额外维护的第二业务 ("受控文档读取") 及插件化网关适配层, 聚焦导师认可的三域采购示范场景.
**Migration**: 参见 `direct-access-gateway` 的采购资源网关需求.

### Requirement: 框架内核面向不可信多跳智能体的五大原生安全边界
**Reason**: 该需求与 `verifiable-protocol`, `authorization-registry`, `direct-access-gateway` 和 `agent-tool-runtime` 重复, 收敛至对应核心规格中避免多处重复维护.
**Migration**: 参见上述四个核心规格及 `reproducible-procurement-experiments` 的 `Exp-2` (SG1-SG6) 回归验证需求.
