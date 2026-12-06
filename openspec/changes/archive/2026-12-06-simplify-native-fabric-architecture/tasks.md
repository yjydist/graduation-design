# Tasks

## 1. 单一 `go.mod` 初始化与目录重整

- [x] 1.1 在仓库根目录初始化单一 `go.mod` (保留 `fabric-gateway`, `fabric-chaincode-go/v2`, `go-jose/v4`, `opa`, `modelcontextprotocol/go-sdk`, `cobra`, 新增 `modernc.org/sqlite`), 移除旧 `go.work`, `go.work.sum` 及旧多模块与废弃目录 (`protocol/`, `chaincode/`, `framework/`, `apps/`, `agent/`, `experiments/`, `web/`, `infra/demo/`, `infra/check_go_dependencies.py`), 并验证 `go list ./...` 无错误.
- [x] 1.2 更新 `mise.toml` 仅保留 Go 工具与 5 个顶层任务 (`build`, `test`, `demo`, `clean`, `exp`), 并更新 `AGENTS.md` 反映单 `go.mod` 深模块结构与临时实例使用规范; 验证 `mise tasks` 输出与设计一致.

## 2. 纯协议核 (`internal/protocol`)

- [x] 2.1 实现精简规范错误码 (~15 个领域码), 确定性规范 JSON 摘要, 带盐账号承诺, P-256 密钥编码与 32 字节无填充 base64url 挑战 `nonce` 校验, 并编写单测验证正负例全部通过 (`go test ./internal/protocol/...`).
- [x] 2.2 实现 `did:web` 解析接口 (`DIDResolver`) 与摘要/密钥用途核验, W3C VC v2 固定 `@context`, `DomainAuthorityCredential` (`vc+jwt`), `EnterpriseIdentityCredential` (`vc+sd-jwt` 按需披露), `Grant` (`grad-delegation+jwt` 含 `max`/`min`/`in`/`eq` 逐跳单调收缩), `KB-JWT` 持有者绑定与有界静态验签缓存, 并编写单元测试覆盖权限扩张, 域资格收缩披露隔离, 签名/摘要篡改与缓存隔离 (`go test ./internal/protocol/...`).
- [x] 2.3 添加 Go 包依赖架构守卫单测, 验证 `internal/protocol` 零外部机制依赖 (不导入 Fabric, SQLite, HTTP, OPA 或 MCP 包), 运行 `go test ./internal/protocol/...` 确认通过.

## 3. 原生 Fabric 登记链码 (`internal/chaincode` 与 `cmd/chaincode`)

- [x] 3.1 实现链码核心写入与公开 `Read` 入口: `Initialize` (固定 T 根与 `RESOURCE_PREAUTH`/`DOMAIN_AUTHORITY` 模式规则), 域与 `DomainAuthorityCredential` 管理, `SetDomainAuthority`, 普通身份注册/状态管理/应用密钥轮换 (`RotateKey`), 双域身份关联提案与批准 (`IdentityLink`), 任务登记/取消及委托登记/暂停/恢复/撤销/原子改派 (`ReplaceGrant`), 校验 MSP/X.509 调用者权限与 `expectedRevision`, 并用 mock stub 单测验证全部权限与状态边界 (`go test ./internal/chaincode/...`).
- [x] 3.2 实现单次原子快照协同核验查询 `VerifyChainState(leafGrantId, nowUnix)`, 全部状态变更写入的 `stub.SetEvent("RegistryChanged", ...)` 事件发布以及基于 `stub.GetHistoryForKey` 的键历史审计查询, 编写单测验证祖先撤销/暂停, 密钥轮换, 域停用与历史轨迹查询 (`go test ./internal/chaincode/...`).
- [x] 3.3 实现 `cmd/chaincode/main.go` CCaaS 链码服务入口, 验证 `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o build/authregistry ./cmd/chaincode` 与宿主机构建均一次通过.

## 4. Fabric 客户端缓存, SQLite 存储与 OPA 策略 (`internal/fabric`, `internal/store`, `internal/policy`)

- [x] 4.1 实现 `internal/fabric`: 基于官方 `fabric-gateway` SDK 封装同步 `SubmitTransaction`, 单次 `VerifyChainState`, 逐键 `Read` (供 `Exp-4` `B0` 对照), `GetHistoryForKey`, 以及后台 `network.ChaincodeEvents` 监听器驱动的有界内存缓存与断流自动清空降级逻辑, 编写离线单测验证缓存命中, 事件失效与断流降级 (`go test ./internal/fabric/...`).
- [x] 4.2 实现 `internal/store`: 基于 `modernc.org/sqlite` (WAL + `BEGIN IMMEDIATE`) 建立约 7 张核心表 (`wallet_materials`, `mcp_tokens`, `tasks_local`, `challenges`, `quotes`, `orders`, `risk_contexts`, `decisions`), 提供原子挑战消费, 报价锁定, 唯一幂等键下单与决策审计查询, 并提供 `C0` 集中式对照登记表, 使用内存 SQLite 单测验证幂等, 冲突与到期当秒拒绝 (`go test ./internal/store/...`).
- [x] 4.3 实现 `internal/policy`: 内嵌 OPA/Rego 策略引擎与采购准入规则 (校验责任域, 角色, 委托上限, 报价总额与 `NORMAL`/`ELEVATED`/`BLOCKED` 风险等级), 编写单测覆盖 800 元通过, 1200 元拒绝与三档风控行为 (`go test ./internal/policy/...`).

## 5. 三域核心服务, 隔离钱包与标准 MCP (`internal/service`, `internal/mcp`)

- [x] 5.1 实现 `internal/service` 领域服务与隔离钱包: 封装 T 域认证签发, A/B/C 身份/凭证/委托管理, 确定性钱包 (私钥隔离, 最小披露出示, `KB-JWT` 签名), C 网关 (`/auth/challenges`, `/access/execute`, `/risk/{taskId}`, `/decisions`, `/orders`), 本地明文 HTTP `did:web` 端点与高可读结构化实时演示日志, 编写端到端离线集成单测 (使用内存账本与内存 SQLite) 验证双模式 800/1200 元闭环与 SG1-SG6 拒绝边界 (`go test ./internal/service/...`).
- [x] 5.2 实现 `internal/mcp`: 基于官方 `modelcontextprotocol/go-sdk` 在 A/B 域暴露明文 HTTP Streamable `/mcp` 端点与 Bearer Token 鉴权, 按角色裁剪 A1 (`inspect_wallet`, `list_tasks`, `delegate_grant`, `replace_grant`, `revoke_grant`) 与 B1/B2 (`inspect_wallet`, `request_quote`, `create_order`, `query_decisions`) 工具列表, 编写单测验证工具调用, 越权拒绝与日志脱敏 (`go test ./internal/mcp/...`).

## 6. 统一多实例生命周期与演示 CLI (`internal/lifecycle`, `infra/fabric`, `cmd/grad`)

- [x] 6.1 精简 `infra/fabric/` (保留 3 Peer + 4 SmartBFT Orderer, 移除 Postgres 与 rogue 节点, 统一单 CCaaS 链码容器并统一打 `io.grad.managed=true` / `io.grad.instance` / `io.grad.ephemeral` 标签), 实现 `internal/lifecycle` 命名实例隔离管理 (`.local/instances/<name>/`, 自动探测空闲端口, 幂等引导部署链码与初始化三域数据, 自动生成开箱即用 `mcp.json` 与 `tokens.env`, 按 Label 盘点与彻底清理), 并编写离线单测验证端口分配, 幂等元数据与配置渲染 (`go test ./internal/lifecycle/...`).
- [x] 6.2 实现 `cmd/grad` 主命令 (`up`, `down`, `destroy`, `ps`, `clean`, `serve`, `inspect`, `scenario`, `grant`, `risk`, `exp`), 验证 `mise run build && mise run test` 全部通过.

## 7. 四组轻量论文实验与项目文档同步 (`internal/exp`, `docs/`)

- [x] 7.1 实现 `internal/exp`: 覆盖 `Exp-1` (双模式 MCP 800/1200 闭环, 支持默认确定性 MCP 客户端及可选外部 OpenAI 兼容端点), `Exp-2` (SG1-SG6 约 18 项安全边界回归), `Exp-3` (动态调整轨迹 + 原生 `ChaincodeEvents` 端到端撤销延迟实测) 与 `Exp-4` (`C0`/`B0`/`B1`/`B2` 分阶段耗时与 1/2/4/8 跳延迟/字节开销), 默认使用 `--ephemeral` 实例运行并自动清理, 导出脱敏 `summary.json` 与 CSV, 编写离线单测验证输出格式与脱敏检查 (`go test ./internal/exp/...`).
- [x] 7.2 同步重写与精简 `README.md`, `docs/DESIGN.md` (保持完整 R1-R5 需求追踪总表), `docs/IMPLEMENTATION.md`, `docs/AGENT.md`, `experiments/README.md`, `experiments/实验计划.md` 与 `TODO.md`, 移除旧架构与废弃模块的死链接.

## 8. 真链多实例端到端与实验验收

- [x] 8.1 启动两个并发临时实例 (`grad up --ephemeral` 与 `grad up --name verify-demo`), 验证幂等重入, `grad ps` 状态准确, `grad scenario run` 双模式 800/1200 与动态撤销实时日志清晰, `grad inspect` ASCII 信任链/委托树完整, 以及使用标准 MCP 客户端直连 `mcp.json` 完成询价与下单, 随后用 `grad clean --ephemeral` 与 `grad destroy --name verify-demo` 验证零容器/卷/目录残留.
- [x] 8.2 在干净隔离临时实例运行 `mise run exp -- --suite all --out .local/exp-verify`, 核对 `Exp-1` 至 `Exp-4` 的全部 CSV 与 `summary.json` 数据完整且脱敏通过, 并对照 `毕设要求.md` R1-R5 逐项确认全部满足且无临时容器残留.

## Workflow follow-up

- 完成全部任务后运行 `openspec verify` 并按项目规范归档变更 `simplify-native-fabric-architecture`.
