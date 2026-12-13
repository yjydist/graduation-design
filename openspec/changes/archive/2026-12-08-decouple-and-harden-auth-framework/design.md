# Design

## Context

动机与审计发现见 [proposal.md](proposal.md). 当前仓库非测试 Go 代码约 8544 行, 单 `go.mod` 与 Hyperledger Fabric 3.1.5 底座主干方向正确, 但存在两类核心技术债:
1. 框架核心 (`internal/protocol`, `internal/chaincode`, `internal/service`) 混入了采购业务字段与固定 `T/A/B/C` 上帝对象, 且所有域共享内存与 `peer-c` 连接.
2. 协议核, 链码与网关存储存在若干真实安全与语义缺陷 (SD-JWT `Disclosed` 丢弃, 链码 DID 归属与活跃态检查缺失, 同报价重复下单, 幂等重试顺序错误, 账号承诺盐值未持久化, 每次验签重复拉取未缓存 DID 文档).

本设计聚焦"框架与业务及底座双解耦 + 底层漏洞清雷 + 四域真隔离", 并坚守本科毕设精简原则 (不引入新第三方依赖, 不建复杂插件注册表或分布式消息队列, 控制非测试代码总量在约 8500-9500 行).

## Goals / Non-Goals

**Goals:**
- 建立"左侧可替换底座 -> 中间纯通用授权框架 (`protocol` + 单一通用 `Node`) <- 右侧薄业务插件 (`procurement`)"的三段式单向内向依赖架构, 由 Go AST 守卫测试强制锁死.
- 一次性修复审计确认的全部 P0/P1 协议, 链码, 网关, 存储与 MCP 缺陷.
- 实现 T/A/B/C 节点代码与运行态的真域隔离 (零共享内存, 零跨库读写, 各连本组织 Peer), 默认单进程 4 端口一键运行, 同时支持 `grad serve --domain <id>` 独立进程验证.
- 保持现有控制台与 `grad exp` 套件编译及运行兼容 (玻璃箱新 UI 与实验方法学加固留作后续独立小变更).

**Non-Goals:**
- 本变更不重构玻璃箱采购 Web 界面 (留待第 2 个独立变更).
- 本变更不重写 `Exp-1` 至 `Exp-4` 的统计方法学与大样本压测框架 (留待第 3 个独立变更, 本变更仅确保 `internal/exp` 适配新接口并保持通过).
- 不引入多模块 `go.work`, 外部数据库, 分布式异步重试队列或内置 LLM 进程编排.

## Architecture Overview

```mermaid
flowchart TB
    App["场景装配层: cmd/grad, internal/lifecycle"]
    App --> Fabric["左侧底座适配: internal/fabric, internal/store, internal/chaincode"]
    App --> Core["中心纯框架: internal/protocol + internal/framework (通用 Node)"]
    App --> Biz["右侧业务与交互: internal/procurement, internal/policy, internal/mcp, internal/web"]
    Fabric -. "实现 Ledger / Store 窄接口" .-> Core
    Biz -. "实现 BusinessHandler / PolicyEvaluator" .-> Core
```

## Decisions

### 1. 通用协议请求与业务错误分离 (`internal/protocol`)
- **决策**: 将 `AccessRequest` 精简为通用字段: `Resource`, `Action`, `TaskID`, `Audience`, `IdempotencyKey`, `Attributes map[string]any`. 移除 `QuoteRead`, `OrderCreate`, `Product`, `Quantity`, `QuoteID`, `QuoteExpired`, `AmountLimitExceeded` 以及固定 `TMsp`/`AMsp`/`BMsp`/`CMsp` 常量. 新增通用协议错误码 `TASK_CANCELLED` (替代此前复用 `GRANT_EXPIRED` 的失真语义). `VerifiedAccess` 新增 `Disclosed map[string]any` 透出叶子 SD-JWT 披露属性.
- **理由**: 协议核无需知道上层是采购, 医疗还是文档审批; 签名的约束键使用 `request.<name>`, `disclosed.<name>` 或 `business.<name>` 指定唯一取值来源. 网关分别从请求, 已验签披露与插件生成的可信业务事实取值, 缺失或类型不匹配即拒绝. 按此规则执行 `Rights.Constraints` 后, 任何自定义披露属性约束 (如 `department == "procurement"`) 自动生效. 业务特有拒因 (如 `AMOUNT_LIMIT_EXCEEDED`, `QUOTE_EXPIRED`) 由业务层返回 `POLICY_DENIED` + `Reason` (或在决策记录中显式保留 `Reason`), 既保协议纯洁又不丢业务可观测性.
- **替代方案**: 在协议核内保留 `ProcurementPayload` 联合体 -> 放弃, 违背框架与业务解耦的最高准则.

### 2. 内容寻址 DID 文档缓存与防自委托 (`internal/protocol`)
- **决策**: 在 `EvidenceVerifier` 内部增加容量有界, 并发安全的 `DIDCache`, 键为 `(did, documentDigest)`, 值为已核对摘要的 `*DIDDocument` 与已核验的 P-256 公钥. 命中时仍检查登记公钥及请求用途, 在收到链码 `RegistryChanged` 失效时调用 `Clear()` 一并刷新. 同时修正 `ResolveKey`, 不将底层 `UNAUTHORIZED` 吞没为 `STATE_UNAVAILABLE`. 在 `GrantClaims.Validate` 与 `ReadChainSnapshot` 中显式禁止 `Issuer == Subject` 自委托.
- **理由**: `DocumentDigest` 已由账本单次快照锚定, 相同摘要的 DID 文档在密码学上是不可变的, 按摘要缓存完全安全且直接消除每次认证 6-7 次本地 HTTP 往返.

### 3. 链码通用化与权限状态机补强 (`internal/chaincode`)
- **决策**:
  - 信任根使用 `RegisterDomain` 在同一交易中登记域与初始注册机构身份. 身份的管理证书必须与域记录中的注册机构一致. 后续身份登记要求域与注册机构主体均活跃. 管理证书与主体 DID 唯一绑定, 供链码查验调用者状态.
  - `registerDomain` 不再硬编码 `A/B/C` 三域映射, 改为由信任根提交 `DomainRecord` 时指定 `ID` 与 `MSP` (校验非空且不与根 MSP 冲突, 同一 MSP 不可重复绑定不同域).
  - `registerIdentity` 强制校验 `identity.DID == domain.DID || strings.HasPrefix(identity.DID, domain.DID+":")` 且 `identity.DID != root.DID`, 防止跨命名空间抢注.
  - `domainAuthority`, `rotateKey`, `registerIdentity`, `grantStatus`, `canRevoke` 统一校验操作者主体及所属域状态均为 `ACTIVE`; `canRevoke` 额外比对资源域当前 `Domain.Authorities["resource_owner"]`, 使更换资源所有者后新权威可撤销旧委托.
  - `linkParticipants` 补充校验两域当前 `Certification` 为 `ACTIVE` 且未过期; 新增 `RevokeIdentityLink` (允许任一端域注册机构或管理员撤销); 读取失效/撤销的 `IdentityLink` 时返回明确失效态 (`REVOKED` 或校验拒绝), 不再误标 `SUSPENDED`.
- **理由**: 全部为最小必要的不变量检查, 逻辑简单直接, 补齐 R2/R4 安全闭环且不增加链码复杂度.

### 4. 单一通用 `Node` 与三个极简窄接口 (`internal/framework`)
- **决策**: 移除跨库上帝对象 `internal/service.Cluster`, 在 `internal/framework` 中只定义一个通用域节点 `Node`, 由三组极简接口与按需开启的组件装配:
  - `Ledger` 接口 (提交登记, 读取记录, 历史查询, `VerifySnapshot`, 失效事件订阅) -> 由 `internal/fabric` 或离线内存 Mock 实现.
  - `Store` 接口 (钱包材料与账号承诺盐值, 本地委托路径, 一次性挑战与过期清理, 任务风控, 通用决策审计) -> 由 `internal/store` 的 SQLite 实现.
  - `BusinessHandler` 与 `PolicyEvaluator` 接口 -> 由 `internal/procurement` 与 `internal/policy` 实现, 挂载到开启网关能力的 `Node` 上.
- **节点能力组合**: 每个 `Node` 通过配置选择开启哪些通用子模块 (TrustRoot / IssuerDelegator / WalletClient / AccessGateway), 各自持有独立 `Store`, 独立 `Ledger` 客户端与独立 HTTP Handler:
  - 采购场景在 `internal/lifecycle` 装配 4 个独立节点. T 开启 TrustRoot. A/B/C 均开启 IssuerDelegator, 使用本域身份签发凭证或委托, 接收委托时核对账本锚点. A/B 另开启 WalletClient 并提供各自的 MCP 工具. C 另开启 AccessGateway, 装配采购处理器与 Rego 策略.
  - 通用挑战与准入路由由 `internal/accesshttp` 装配, 网关的业务回执由各场景编码. 节点间通讯全部走明确 HTTP 端点 (`/.well-known/did.json`, `PUT /materials/grants/{id}`, `POST /auth/challenges`, `POST /access/execute`, `GET /decisions`, `GET /orders`, `PUT /risk/{task}`, `GET /events`), 彻底消除跨库直读写.
  - `ReplaceGrant` 改派时严格按原签发者权限通过 HTTP 交付新路径到目标域节点, 保持清晰拓扑语义不再静默绕库篡改 `b.db`.
  - 默认 `grad up` 在同一 `grad serve` 进程内监听 4 个独立端口运行这 4 个零共享内存的 `Node`; 新增 `grad serve --domain <id>` 支持按需拆分进程运行.
  - 引导采用受实例令牌控制的回环 HTTP. 各域先监听, T 获取公开注册机构描述后登记域, 各域在本地签发凭证. 域认证和最小披露出示在链上提交后交付, 接收方校验锚点. 各域核对本地引导材料, T 收齐 A/B/C 的完成确认后记录就绪, 此前健康检查返回 503.
- **理由**: 用 1 个通用 `Node` 替代 4 套硬编码域类型, 既满足"框架不知业务/不知 Fabric"的最高准则, 又比拆 4 个平行包更精简.

### 5. 采购插件漏洞修复与账号承诺闭环 (`internal/procurement`, `internal/store`)
- **决策**:
  - 采购业务表 (`quotes`, `orders`) 独立建表但可与通用安全表共享节点 C 的同一个 SQLite 连接以保证单一 `BEGIN IMMEDIATE` 写锁原子性 (由 `Store.CommitAccess` 管理准入事务, SQLite 适配器将本次业务操作绑定到同一事务, 框架端口不暴露 SQL 类型).
  - `orders` 表对 `quote` 建立 `UNIQUE` 约束 (并核对报价未消费), 彻底封堵"同一张报价换幂等键重复下单"漏洞.
  - 幂等查询顺序调整: 在写锁内先校验 `(actor, task_id, action, idempotency_key)` 既有记录, 同键同摘要直接返回原订单回执 (即使报价已过 30s 或风控已升), 同键异摘要返回 `IDEMPOTENCY_CONFLICT`; 仅对新订单继续检查报价存在性, 归属, 未过期, 未消费与 OPA 策略. 框架在同一事务保存与复用通用回执, 先执行策略和签名约束检查, 再调用插件写入. 金额由采购插件作为审计事实提供.
  - `PUT /risk/{task}` 统一校验 `ValidRecordID` 并向 `Ledger` 核实 `task/<id>` 存在后再落库.
  - `POST /auth/challenges` 增加按时间的过期挑战惰性清理与轻量窗口限流; 验签通过前对明显非法请求快速失败.
  - 域钱包在一条本地记录内保留当前密钥和待启用密钥, 在提交换钥前持久化候选材料. 提交结果未知或节点重启时, 使用账本登记的完整应用密钥记录决定继续使用当前密钥或启用候选密钥. 并发切换通过本地条件更新防止旧写入覆盖新版本.
  - 域钱包表新增 `account_salts` 字段/记录保存本域主体的 `(localAccountID, salt)`, 提供域内 `VerifyAccountCommitment` 打开校验能力, 且盐值禁止进入任何跨接口响应或日志.

### 6. A/B 域 MCP 自闭环与 Peer 独立接入 (`internal/mcp`, `internal/lifecycle`)
- **决策**:
  - A 节点 MCP 补齐 `list_grants(taskId?)`; B 节点 MCP 补齐 `list_tasks` 与 `list_catalog`; B 节点 `query_decisions` 改用 HTTP 携带受控只读令牌调用 C 节点 `GET /decisions` (不再偷读 `c.db`).
  - `internal/lifecycle` 中 A/B/C 节点的 Fabric 客户端分别连接各自组织 Peer (`peer-a`, `peer-b`, `peer-c`), 仅 T (无独立 Peer 组织) 通过配置的只读/提交入口接入, 不再全员硬编码连 `peer-c`.
  - `internal/web` 现有控制台保持可用, 改由各节点公开 HTTP 观测/管控接口聚合, 不再直接持有 `*service.Cluster` 跨库对象 (新版玻璃箱 UI 留待第 2 个变更).

## Risks / Trade-offs

- **[Risk] 单一 `BEGIN IMMEDIATE` 事务内既要提交框架挑战/审计又要提交业务订单** -> **Mitigation**: `Store.CommitAccess` 统一处理挑战, 回执和审计. C 的采购插件在框架授权后使用同一 SQLite 事务写入报价或订单. 业务拒绝回滚该次业务写入, 并保留挑战消费和拒绝审计.
- **[Risk] 拆掉 `service.Cluster` 后现有控制台 (`internal/web`) 与实验 (`internal/exp`) 需同步适配** -> **Mitigation**: 保持 `cmd/grad` CLI 子命令与 HTTP 端点路径兼容; `internal/web` 改为调用节点 HTTP 客户端聚合只读状态与转发受控操作; `internal/exp` 适配新 `Node` / `procurement` 装配确保编译和既有测试全绿 (方法学重构留在第 3 个变更).
- **[Risk] 协议错误码收敛后部分已有测试断言旧枚举 (`QUOTE_EXPIRED`, `AMOUNT_LIMIT_EXCEEDED`)** -> **Mitigation**: 网关决策与 HTTP 错误响应保留结构化 `code` (协议级, 如 `POLICY_DENIED`) 与 `reason` (业务级, 如 `AMOUNT_LIMIT_EXCEEDED`, `QUOTE_EXPIRED`), 同步更新文档, 测试与 CLI 展示.
- **[Trade-off] 单机开发环境下仍沿用单共享 CCaaS 容器** -> 在 `docs/DESIGN.md` 与论文威胁模型中保持诚实界定, 不为单机原型额外引入 3 份重复链码容器的运维负担.
