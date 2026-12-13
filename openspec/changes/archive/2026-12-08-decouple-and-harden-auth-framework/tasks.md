# Tasks

## 1. 最高工程准则与架构守卫

- [x] 1.1 更新 `AGENTS.md`, 在顶部显式写入"核心框架与上层业务及底层底座双解耦"与"本科毕设精简原则"两条最高准则, 同步更新仓库包结构说明表并核对全文使用 ASCII 标点.
- [x] 1.2 升级 `internal/protocol/architecture_test.go`, 为 `internal/protocol`, `internal/framework`, `internal/chaincode`, `internal/fabric`, `internal/store`, `internal/procurement`, `internal/policy`, `internal/mcp`, `internal/web` 建立单向内向依赖 AST 守卫, 验证 `go test ./internal/protocol -run TestArchitecture` 准确拦截越界导入.

## 2. 协议核去业务化与安全补强 (`internal/protocol`)

- [x] 2.1 重构 `internal/protocol/evidence.go`, `codec.go`, `records.go` 与 `rights.go`: 移除 `QuoteRead`/`OrderCreate`/`Product`/`Quantity`/`QuoteID`/`QuoteExpired`/`AmountLimitExceeded` 及固定 `TMsp`/`AMsp`/`BMsp`/`CMsp` 常量, 将 `AccessRequest` 通用化为 `Resource`/`Action`/`TaskID`/`Audience`/`IdempotencyKey`/`Attributes`, 在 `VerifiedAccess` 中透出 `Disclosed` 声明, 新增 `TASK_CANCELLED` 并在 `Validate`/`ReadChainSnapshot` 中禁止 `Issuer == Subject` 自委托, 验证 `go test ./internal/protocol/...` 通过.
- [x] 2.2 在 `internal/protocol/did.go` 与 `evidence.go` 中实现按 `(did, documentDigest)` 索引的并发安全有界内容寻址 `DIDCache` 及显式 `Clear` 失效接口, 修正 `ResolveKey` 不再吞没 `UNAUTHORIZED` 错误, 并补充 `ReadChainSnapshot`, `EvidenceVerifier.Verify`, `DIDCache`, `Constraint.within` 全组合与 `DIDWebURL` 恶意路径单测, 验证 `go test -race ./internal/protocol/...` 全绿.

## 3. 链码去固定拓扑与权限漏洞修复 (`internal/chaincode`, `internal/fabric`)

- [x] 3.1 重构 `internal/chaincode/identity.go`, `grant.go` 与 `registry.go`: 移除 `A/B/C` 三域硬编码映射改为按配置登记任意合法域 ID 与 MSP, 由信任根原子登记域与初始注册机构身份; 强制校验 `identity.DID` 归属 `domain.DID` 命名空间且不冲突根 DID; 在 `domainAuthority`, `rotateKey`, `registerIdentity`, `grantStatus`, `canRevoke` 中校验操作主体与所属域处于 `ACTIVE` 状态, 且 `canRevoke` 认可资源域当前 `Domain.Authorities`; 为 `IdentityLink` 补充两域 `Certification` 有效性检查, 新增 `RevokeIdentityLink` 并规范化失效态语义.
- [x] 3.2 拆解并补全 `internal/chaincode/registry_test.go` 回归单测 (覆盖跨命名空间抢注 DID 拒绝, 已撤销签发者 `ResumeGrant` 拒绝, 停用域换钥/改权威拒绝, 更换资源所有者后新权威撤销旧委托, 自委托拒绝, 双域关联认证失效与 `RevokeIdentityLink`, `MaxDepth` 边界), 验证 `go test -race ./internal/chaincode/...` 全绿.
- [x] 3.3 调整 `internal/fabric/client.go` 与 `cache.go` 适配框架 `Ledger` 端口与 `DIDCache` 联动失效, 修复事件流持续失败时的 `live` 抖动问题并复用协议错误码映射, 补充 `client_test.go` 错误映射与 `cache_test.go` 重连恢复及 LRU 淘汰单测, 验证 `go test -race ./internal/fabric/...` 全绿.

## 4. 通用域节点框架与本地存储 (`internal/framework`, `internal/store`)

- [x] 4.1 拆分 `internal/store`: 保留通用安全与钱包存储 (新增本域账号承诺盐值持久化与域内打开校验支持, 挑战过期惰性清理, 任务风控与决策审计) 并提供单连接 `BEGIN IMMEDIATE` 事务回调接口 `WithTx`, 将采购专属表 (`quotes`, `orders`) 与逻辑移出通用存储层, 验证 `go test -race ./internal/store/...` 全绿.
- [x] 4.2 实现 `internal/framework`: 定义极简窄接口 (`Ledger`, `Store`, `PolicyEvaluator`, `BusinessHandler`) 与单一通用域节点 `Node` (按配置组合 TrustRoot / IssuerDelegator / WalletClient / AccessGateway 能力), 实现零跨库读写的域间 HTTP 协议 (DID 解析, `PUT /materials/grants/{id}` 委托交付, `POST /auth/challenges` 含轻量限流与清理, `POST /access/execute` 按签名约束键分别核验请求属性, 已验签披露和可信业务事实, `PUT /risk/{task}` 校验任务存在性, 受控只读 `GET /decisions` 与 `GET /events`), 并补齐多节点 HTTP 隔离单测, 验证 `go test -race ./internal/framework/...` 全绿.

## 5. 薄采购业务插件, MCP 自闭环与场景装配 (`internal/procurement`, `internal/policy`, `internal/mcp`, `internal/lifecycle`, `cmd/grad`)

- [x] 5.1 实现 `internal/procurement` 薄业务插件与更新 `internal/policy/procurement.rego`: 实现 `BusinessHandler` 承接商品目录 (`P1`/`P2`), 不可变报价与幂等下单; 给 `orders.quote` 加 `UNIQUE` 约束封堵同报价换幂等键重复下单漏洞; 修正幂等顺序优先返回同键同摘要原订单回执再检报价过期与风控; 补充漏洞回归单测 (同报价重下单拒绝, 报价过期/升风控后原幂等键重试成功, SD-JWT 自定义披露属性约束放行与拒绝), 验证 `go test -race ./internal/procurement/... ./internal/policy/...` 全绿.
- [x] 5.2 更新 `internal/mcp`: 适配通用 `Node` 钱包与采购插件, 为 A 节点补齐 `list_grants`, 为 B 节点补齐 `list_tasks` 与 `list_catalog`, 将 B 节点 `query_decisions` 改为经 HTTP 调用 C 节点只读审计接口 (彻底消除跨库读 C SQLite), 验证 `go test -race ./internal/mcp/...` 全绿.
- [x] 5.3 重构 `internal/lifecycle`, `internal/web`, `internal/exp` 与 `cmd/grad` 移除旧 `internal/service` 上帝包: 采购场景装配 4 个独立 `Node` (`T`/`A`/`B`/`C`) 并让 A/B/C 各自连接 `peer-a`/`peer-b`/`peer-c`; `grad serve` 默认单进程 4 端口并新增 `--domain <id>` 支持分域独立进程运行; 现有 `internal/web` 控制台改为通过各节点只读/受控 HTTP 接口聚合; `internal/exp` 适配新装配接口, 验证 `mise run build && mise run test` 全绿且非测试 Go 总行数保持精简.

## 6. 文档同步与端到端实链验收

- [x] 6.1 同步更新 `docs/DESIGN.md`, `docs/IMPLEMENTATION.md`, `docs/AGENT.md` 与 `README.md`, 准确反映框架与底座/业务双解耦架构, 通用 `Node` 与三窄端口契约, 协议错误码与业务 `Reason` 分离, MCP 新工具清单及 `--domain` 启动模式.
- [x] 6.2 在隔离临时实例 (`./build/grad up --ephemeral`) 与 `--domain` 分进程模式下执行端到端真链验证 (覆盖双模式 800/1200 下单, 委托交付, 动态撤销事件失效, 同报价防重下单与架构守卫), 完成后执行 `./build/grad clean --ephemeral` 清理临时资源.

## 7. 核验修复

- [x] 7.1 由通用网关在同一事务内强制完成挑战消费, 回执复用, 约束和策略校验及审计. 金额作为采购事实.
- [x] 7.2 按域加载令牌, 实验经远程接口调用运行中节点, 性能测量使用独立存储和身份.
- [x] 7.3 校验待批准关联和各节点本地引导材料, 补齐挑战清理与控制台关闭回归.
- [x] 7.4 复核离线测试, 并发测试和隔离实例真链验收, 更新核验报告.

## 8. 核验反馈

- [x] 8.1 保留 DID HTTP 权限错误, 缓存已验证公钥和用途, 将自定义域双模式登记与验证纳入常驻回归.
- [x] 8.2 将具体事务封装在存储与业务适配器中, 抽出可独立装配的通用准入 HTTP 入口, 保留采购响应和原子准入行为.
- [x] 8.3 同步规范与契约, 复核回归测试和隔离实例, 更新核验报告.

## 9. 核验警告修复

- [x] 9.1 持久化待启用密钥, 按链上公钥恢复换钥, 验证中断, 重试和重启.
- [x] 9.2 使用真实签名委托经过完整网关验证披露匹配, 隐藏和不匹配的审计与业务写入.
- [x] 9.3 同步 A/B/C 能力表与换钥契约, 更新核验结果.

## Workflow follow-up

- 本变更归档并稳定后, 再启动第 2 个独立变更实现轻量玻璃箱采购透视台 Demo, 以及第 3 个独立变更完成 `Exp-1` 至 `Exp-4` 实验方法学加固.
