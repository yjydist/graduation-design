## MODIFIED Requirements

### Requirement: 本地 HTTP 标准 MCP 服务与隔离钱包
通用框架 SHALL 以可配置的单一域节点 `Node` 取代跨库上帝对象: 每个域节点独享本域存储, 本域钱包与本域账本客户端, 禁止任何跨库直接读写或共享他域私钥; 域节点间仅通过 HTTP 协议与 `Ledger` 交互. 域钱包 SHALL 持久化本域账号承诺盐值并支持域内打开核验, 私钥, 盐值与签名材料严格封闭在节点边界内. 域钱包 SHALL 在提交换钥前保存待启用私钥, 依据链上应用密钥确认切换, 并支持在本域恢复未完成的切换. 在采购场景中, A/B 节点通过官方 MCP SDK 暴露自闭环工具集: A 提供 `inspect_wallet`, `list_tasks`, `list_grants`, `delegate_grant`, `replace_grant`, `revoke_grant`; B 提供 `inspect_wallet`, `list_tasks`, `list_catalog`, `request_quote`, `create_order`, `query_decisions` (经 HTTP 查询 C 只读审计接口).

#### Scenario: 外部 MCP 客户端凭 Bearer Token 执行受限采购工具
- **WHEN** 外部 MCP 客户端分别凭 A1 与 B1 的 Bearer Token 连接 A/B 节点 `/mcp`, 调用 `list_tasks`, `list_grants`, `list_catalog`, `request_quote`, `create_order` 与 `query_decisions`
- **THEN** A1 与 B1 可各自自闭环发现任务, 委托与商品并完成委托或询价下单, 隔离钱包自动完成凭证出示与挑战签名且不泄露私钥或盐值

#### Scenario: 令牌角色越权调用其他角色工具被拒绝
- **WHEN** 仅绑定 B1 角色的 MCP Token 尝试调用 A1 专属工具 `delegate_grant`
- **THEN** MCP 服务端在工具裁剪与调用鉴权阶段均予以拒绝并返回 `UNAUTHORIZED`

#### Scenario: 域节点严格隔离且账号承诺盐值可打开验证
- **WHEN** A 签发或改派委托给 B, B 查询决策审计, 且域内对主体账号承诺发起打开核验
- **THEN** A 经 HTTP 交付委托到 B, B 经 HTTP 查询 C 审计接口 (全程零跨库读写), 且域钱包使用持久化盐值复算通过且不泄露盐值

#### Scenario: 换钥提交中断后恢复本域钱包
- **WHEN** 换钥提交未生效时持有者重试, 或链上已确认但本地切换前节点重启
- **THEN** 未生效时钱包继续使用已有密钥并在重试时复用候选密钥. 已确认时钱包恢复与账本公钥和文档摘要匹配的候选私钥, 发布对应的 DID 文档.

### Requirement: 单一 go.mod 深模块单向依赖边界
单一 `go.mod` 仓库 SHALL 遵循"核心框架与业务及底层底座双解耦"与"本科毕设精简"准则: `internal/protocol` 仅依赖 Go 标准库与 `go-jose`; `internal/framework` 仅依赖 Go 标准库与 `internal/protocol`, 通过 `Ledger`, `Store`, `PolicyEvaluator`, `BusinessHandler` 窄接口反转依赖, 严禁导入 Fabric, SQLite, OPA, MCP 或采购业务包, 严禁硬编码固定域拓扑; `internal/chaincode` 仅依赖 `internal/protocol` 与链码 SDK; `internal/fabric` 与 `internal/store` 作为底座适配器, `internal/procurement`, `internal/policy`, `internal/mcp`, `internal/web` 作为业务与演示层依赖框架公开接口, 由 Go AST 架构单测静态守卫.

#### Scenario: Go 架构单测守卫单向包依赖
- **WHEN** 执行 `go test ./...` 中的依赖守卫测试
- **THEN** 验证 `internal/protocol` 与 `internal/framework` 零底座驱动与零采购业务导入, 且全部内部包严格满足单向依赖规则
