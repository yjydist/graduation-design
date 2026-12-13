# Proposal

## Why

当前系统虽然已经跑通基于 Hyperledger Fabric 的跨域认证与委托授权主链路, 但代码审计暴露出两类结构性问题: 一方面, 核心协议包, 链码与服务层仍深度硬编码了采购业务字段 (`Product`, `Quantity`, `QuoteID`) 以及固定 `A/B/C` 拓扑, `service.Cluster` 作为单进程上帝对象跨库直读写四域 SQLite 并让全部组织共享 `peer-c`, 导致"通用框架"与"业务/底座"边界混杂; 另一方面, 底层存在若干真实的逻辑与安全缺口 (SD-JWT 可选披露属性验完即丢弃, 链码缺少 DID 域前缀与活跃态权限校验, 账号承诺盐值未持久化, 同一张报价可换幂等键重复下单, 已成交订单幂等重试被报价过期阻断, 每次验签重复发多次无缓存 DID HTTP 请求, A/B 域 MCP 工具无法自闭环). 本变更在不增加工程复杂度, 保持本科毕设精简体量 (单 `go.mod`, 约 8500-9500 行 Go 代码) 的前提下, 将核心授权框架同时与上层采购业务和底层 Fabric 底座彻底解耦, 并一次性修复上述底层漏洞与隔离缺陷, 为后续轻量玻璃箱 Demo 与实验加固打牢真正稳定的基座.

## What Changes

- **核心工程准则固化**: 在 `AGENTS.md` 顶部明确写入本毕设两条最高准则: (1) **核心框架与业务及底层底座双解耦**, 框架代码不感知具体业务模型, 固定域拓扑或特定区块链驱动; (2) **本科毕设极简原则**, 单 `go.mod`, 深模块, 零过度抽象, 保持代码与概念清晰易读.
- **BREAKING 协议核去业务化与安全补强 (`internal/protocol`)**:
  - 移除 `AccessRequest` 与 `ErrorCode` 中硬编码的采购动作, 商品/报价字段与固定 `TMsp`/`AMsp`/`BMsp`/`CMsp` 常量, 改为通用 `Resource`/`Action`/`Attributes` 与协议级错误码 (业务拒绝通过 `POLICY_DENIED` 与业务 `Reason` 表达).
  - `VerifiedAccess` 透出已验签的 SD-JWT `Disclosed` 声明集合, 供通用委托约束与策略评估真正核验可选披露属性.
  - 增加按 `(did, documentDigest)` 索引的有界内容寻址 DID 文档缓存 (由外部失效通知清理), 消除每次认证 6-7 次重复本地 HTTP 解析开销.
  - 禁止自委托 (`Issuer == Subject`), 将取消任务返回语义与委托过期区分开.
- **BREAKING 链码去固定拓扑与权限漏洞修复 (`internal/chaincode`)**:
  - 移除 `registerDomain` 中写死的 `A/B/C` 三域映射, 链码作为通用登记合约接受任意合法域 ID 与 MSP 配置.
  - 信任根使用 `RegisterDomain` 在同一交易中登记域与初始注册机构身份. 身份的管理证书必须与域记录中的注册机构一致. 后续身份登记要求域与注册机构主体均活跃.
  - 修复 `RegisterIdentity` 缺失 `identity.DID` 归属 `domain.DID` 命名空间与不冲突根 DID 的校验.
  - 修复 `grantStatus`, `canRevoke`, `rotateKey`, `domainAuthority` 缺失主体/域 `ACTIVE` 状态检查 (防止已撤销签发者调用 `ResumeGrant`), 并使 `canRevoke` 认可当前 `Domain.Authorities` 变更后的新资源所有者.
  - 修复 `IdentityLink` 缺失两域 `Certification` 有效性检查的问题, 新增 `RevokeIdentityLink`, 并规范化失效状态表示.
- **BREAKING 拆解 `Cluster` 上帝对象为通用域节点 `Node` 与三窄端口 (`internal/framework`, `internal/procurement`, `internal/fabric`, `internal/store`)**:
  - 用单一通用框架节点 `Node` (按配置组合信任根, 签发委托, 隔离钱包, 准入网关能力) 替代写死四域的上帝对象 `service.Cluster`. 框架内核不导入 Fabric, SQLite 或采购业务包, 仅通过三个极简 Go 接口 (`Ledger`, `Store`, `BusinessHandler`) 反转依赖.
  - 落地真域隔离: 每个 `Node` 独享本域 SQLite, 本域钱包 (持久化账号承诺盐值并支持打开核验) 与本域 Fabric Peer 连接 (如采购场景中 A 连 `peer-a`, B 连 `peer-b`, C 连 `peer-c`), 彻底消灭跨库直读写; 域间委托交付与审计查询严格走 HTTP + `Ledger`.
  - 默认 `grad up` 仍可在单进程内装配 T/A/B/C 四个隔离 `Node` 监听 4 端口保持极简运维, 同时 `grad serve` 新增 `--domain` 参数支持按需拆成独立域进程验证物理隔离.
  - 将采购业务 (商品目录, 报价表, 订单表, 采购 Rego 策略) 抽离为薄业务插件 `internal/procurement`, 修复同报价换幂等键重复下单 (`quotes` 消费标记 / `orders.quote` 唯一约束), 修复幂等重试顺序 (优先返回已成交原订单再检查报价过期与风控), 统一 `PUT /risk/{task}` 任务存在性校验并增加过期挑战清理与轻量限流.
- **MCP 工具自闭环与静态架构守卫 (`internal/mcp`, `internal/protocol/architecture_test.go`)**:
  - 补全 A/B 域 MCP 工具缺口: A 域补 `list_grants`, B 域补 `list_tasks` 与 `list_catalog`, B 域 `query_decisions` 改走 C 域受控只读 HTTP 审计端点而非跨库直查 C SQLite.
  - 升级 `architecture_test.go` 静态守卫, 强约束 `protocol` 与 `framework` 零业务导入, 零 Fabric/SQLite 导入; 同步补齐 `protocol`, `chaincode`, `fabric`, `store` 与 `framework` 核心回归单测.

## Capabilities

### New Capabilities

### Modified Capabilities
- `verifiable-protocol`: 协议核剥离采购业务字段与固定 MSP 常量, 透出 SD-JWT 可选披露属性供约束核验, 增加按摘要内容寻址的 DID 文档缓存, 禁止自委托并区分任务取消拒绝码.
- `authorization-registry`: 链码去固定 `A/B/C` 拓扑硬编码, 补强 DID 域命名空间归属校验, 写操作主体/域活跃态检查, 当前域权威撤销权限, 双域关联的域认证有效性与显式撤销能力.
- `direct-access-gateway`: 拆分为通用框架准入网关与外挂采购业务插件, 通用约束支持 SD-JWT 披露属性核验, 修复同报价重复下单与已成交订单幂等重试顺序缺陷, 补齐风控写入校验与挑战清理.
- `agent-tool-runtime`: 拆除上帝对象 `service.Cluster`, 改为单一通用框架 `Node` 配合 `Ledger`/`Store`/`BusinessHandler` 窄接口实现真域隔离与账号承诺盐值闭环, 补齐 A/B 域 MCP 自闭环工具并更新单向架构依赖守卫.
- `multi-instance-demo-cli`: 采购场景装配将 T/A/B/C 各自装配为独立 `Node` 并连接各自组织 Peer, `grad serve` 增加 `--domain` 可选参数支持单进程四端口或分域独立进程运行.

## Impact

- **仓库与包结构**: 新增通用框架包 `internal/framework` 与薄采购业务插件 `internal/procurement`, 逐步收拢并替代原混合上帝包 `internal/service`; 更新 `internal/protocol`, `internal/chaincode`, `internal/fabric`, `internal/store`, `internal/policy`, `internal/mcp`, `internal/lifecycle`, `internal/web` (保持现有控制台适配新四节点接口, 玻璃箱新版 UI 留待下一变更), `internal/exp` (保持编译与基本运行兼容, 方法学加固留待后续变更) 与 `cmd/grad`.
- **文档与规范**: 更新 `AGENTS.md` (写入双解耦与本科毕设精简两条最高准则), `docs/DESIGN.md`, `docs/IMPLEMENTATION.md`, `docs/AGENT.md`.
- **体量与依赖**: 保持根目录单一 `go.mod`, 不引入任何新第三方依赖, 总非测试代码量维持在约 8500-9500 行精简水平.
