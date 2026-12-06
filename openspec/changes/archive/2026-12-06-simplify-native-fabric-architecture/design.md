# Design

## Context

动机与范围见 [proposal.md](proposal.md). 本次重构面向 [毕设要求.md](../../../毕设要求.md) 的 R1-R5, 在保留全部核心学术机制 (共同身份信任根 T, `did:web` + 链上摘要锚定, 带盐账号承诺, 双域关联, W3C VC/SD-JWT 按需披露, 一次性挑战 `KB-JWT`, 双模式逐跳单调收缩委托, 动态调整与 OPA 准入, Fabric 3.1.5 SmartBFT 真链运行, 标准 MCP 接入真实大模型与四组可复现实验) 的前提下, 将当前约 8.8 万行六模块系统重构为约 8,000-10,000 行的单一 `go.mod` 原型系统.

重构严格遵循 [AGENTS.md](../../../AGENTS.md) 的软件设计与工程准则, 并刻意避免本科毕设场景下的过度工程化:
- **深模块, 抵制类膨胀 (Deep Modules)**: 用 9 个高内聚 Go 包替代原来的 6 个 Go 模块与数十个薄转发适配器, 杜绝单文件微包, 镜像 DTO 与透传方法.
- **单向内向依赖与机制解耦 (Dependency Rule & DIP)**: 协议纯核 `internal/protocol` 零外部机制依赖 (不导入 Fabric, SQLite, HTTP, OPA, MCP); 领域服务只依赖极简窄接口, 在 `cmd/grad` 入口集中装配.
- **下推复杂度 (Pull Complexity Downward)**: 将 Docker 编排, 端口分配, Fabric 通道/链码部署, 三域引导与清理收敛在 `internal/lifecycle` 内部, 向上仅暴露幂等命令 (`grad up/down/destroy/ps/clean`).
- **重新定义语义消灭异常**: `grad up` / `grad destroy` 幂等; 原生事件断流时自动降级直查链码; 用单一约 15 个规范领域错误码替代 60+ 碎片错误码.

## Goals / Non-Goals

**Goals:**
- 单一 `go.mod` 工程, 仅依赖 Go 工具链 (`mise.toml` 仅保留 Go 与 5 个清晰任务), 离线构建与单测零 Docker, 零外部数据库.
- 全面采用 Hyperledger Fabric 原生能力: 官方 `fabric-gateway` 同步 `SubmitTransaction`, 链码单次 `EvaluateTransaction("VerifyChainState")` 原子快照核验, `network.ChaincodeEvents` 实时事件驱动本地缓存失效, `GetHistoryForKey` 原生历史审计.
- 嵌入式纯 Go SQLite (`modernc.org/sqlite`) 承载全部本地状态与幂等审计, 零数据库容器.
- A/B 域在本地明文 HTTP 暴露标准 Streamable HTTP `/mcp` + Bearer Token, 零证书配置直连 Claude Code / Cursor 等现成 Agent; 私钥与密码学签名严格隔离在本地确定性钱包中.
- 一等公民多实例隔离 (`.local/instances/<name>/` + Docker Label `io.grad.managed=true` / `io.grad.instance=<name>`), 支持用户多 Demo 并行运行与 Agent `--ephemeral` 验证用完即毁, 配合高可读结构化实时演示日志.
- 覆盖 R1-R5 的四组轻量可复现论文实验 (`Exp-1` 至 `Exp-4`), 直接输出论文第 5 章所需的 CSV 汇总数据.

**Non-Goals (明确不做, 防止过度工程化):**
- 不保留 `go.work`, 六模块拆包, 跨模块架构检查 Python 脚本及"第二业务 (受控文档读取)".
- 不自建 C 端 PostgreSQL 区块重放镜像, 不发 1 秒探针交易, 不做单调时钟探针删失窗口分析.
- 不手写原始 Fabric Protobuf 提案持久化日志 (`journal`), 202 异步操作轮询与租约抢占.
- 不实现金融清算级双阶段核账 (`reconcile.go` / `sendRevision` / Outbox 回执投递).
- 不实现无旧私钥双证明管理账户恢复, 编译期源码哈希防篡改注入, 严苛手写 I-JSON 解析器及 60+ 细粒度错误码.
- 不内置 LLM SDK (`openai-go` / `anthropic-sdk-go`), 不维护自研 Agent 轮询守护进程, 派单租约队列, React 前端工作台, Caddy 反代或 Python 编排脚本.
- 不引入本地自签 CA 与域间 mTLS (Fabric 通道内部继续保留完整原生 TLS + MSP).

## Decisions

### Decision 1: 单一 `go.mod` 与深模块单向依赖布局

将仓库重组为唯一根 `go.mod`, 通过 `cmd/` 与 `internal/` 划分清晰边界:

```text
graduation-design/
  go.mod
  mise.toml
  cmd/
    chaincode/           # Fabric CCaaS 链码静态二进制入口 (build/authregistry)
    grad/                # 唯一主程序入口 (build/grad): up/down/destroy/ps/clean/serve/inspect/scenario/grant/risk/exp
  internal/
    protocol/            # 纯协议核: did:web解析接口与摘要, 账号承诺, W3C VC/SD-JWT, KB-JWT, Grant单调收缩, 错误码
    chaincode/           # Fabric 链码逻辑: 根/域认证/身份/换钥/关联/任务/双模式委托 + VerifyChainState + SetEvent + GetHistory
    fabric/              # fabric-gateway 客户端封装: Submit / VerifyChainState / GetKey / ChaincodeEvents 内存缓存
    policy/              # 内嵌 OPA/Rego 引擎与采购策略模块
    store/               # SQLite 轻量存储 (WAL + BEGIN IMMEDIATE, 约 7 张核心表)
    service/             # T/A/B/C 核心领域服务: 身份, 委托, 确定性钱包, 采购网关, 清晰结构化日志
    mcp/                 # 标准 Streamable HTTP MCP Server + Bearer Token 鉴权与工具路由
    lifecycle/           # Fabric 网络/链码/多实例隔离引导, 端口分配, Docker Label 追踪与清理 (调用 infra/fabric/)
    exp/                 # Exp-1 ~ Exp-4 实验驱动与 CSV 统计
  infra/fabric/          # 精简后的 Fabric 3.1.5 3 Peer + 4 SmartBFT + 1 CCaaS 配置模板与工具下载脚本
```

单向依赖规则 (用简洁的 Go 单测守卫即可, 无需 Python 脚本):
- `internal/protocol` 零内部依赖, 仅依赖标准库与 `go-jose/v4`.
- `internal/chaincode` 仅依赖 `internal/protocol` 与 `fabric-chaincode-go/v2`.
- `internal/service` 仅依赖 `internal/protocol` 以及极简 `Ledger` / `Store` / `Policy` 接口, 不直接导入 `fabric-gateway`, `sqlite` 或 `opa` 驱动; `internal/policy` 向内依赖 `internal/service` 实现 `Policy` 接口.
- `internal/mcp` 仅调用 `internal/service` 公开的确定性钱包与域方法.
- `internal/lifecycle` 统一完成具体驱动与服务实例装配 (供 `cmd/grad` 与 `internal/exp` 共享), `cmd/grad` 作为唯一 CLI 入口.

**备选方案**: 保留 `chaincode/go.mod` 独立模块. 放弃理由: CCaaS 模式在宿主机直接执行 `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o build/authregistry ./cmd/chaincode` 打包进容器, Fabric Peer 并不编译链码源码, 单 `go.mod` 可零摩擦共享 `internal/protocol` 类型且消除 `go.work`.

### Decision 2: 原生 Fabric 协同核验 (`VerifyChainState`) + `ChaincodeEvents` 事件缓存

替代原 C 端 PostgreSQL 区块镜像与 1 秒探针方案:
1. **单次原子快照核验**: 链码暴露只读方法 `VerifyChainState(leafGrantID, nowUnix)`. C 网关通过 `fabric-gateway` 调用一次 `contract.EvaluateTransaction("VerifyChainState", ...)`. Fabric Peer 在单个 `TxSimulator` 事务快照中依次读取 `leafGrant -> parent... -> rootGrant -> task -> involved identities/credentials/domains/certifications -> root`, 原子校验全部对象状态 (`ACTIVE`), `[nbf, exp)` 有效期, `keyVersion` 一致性, `parentDigest` 链关系以及双模式根规则 (`RESOURCE_PREAUTH` / `DOMAIN_AUTHORITY`), 返回包含公钥与摘要的 `VerifiedChainSnapshot` (或直接返回精确错误码如 `ANCESTOR_INACTIVE`, `KEY_VERSION_STALE`, `DOMAIN_INACTIVE`).
2. **原生事件驱动缓存失效**: 链码在所有状态变更写入 (`RevokeGrant`, `SuspendGrant`, `ResumeGrant`, `ReplaceGrant`, `SetIdentityStatus`, `RotateKey`, `SetDomainStatus`, `RevokeCertification`, `CancelTask`) 成功写入世界状态时调用 `stub.SetEvent("RegistryChanged", eventJSON)`. C 网关后台协程订阅 `network.ChaincodeEvents(ctx, "authregistry")`, 收到已提交的 VALID 事件后立即按受影响对象 (`grantId`/`subjectId`/`domainId`/`taskId`) 或全量粒度清除内存缓存 (同时缓存 `VerifiedChainSnapshot` 与静态 JWS 验签结果, 容量有界 LRU/map 上限).
3. **故障降级 (Fail-Safe)**: 一旦 `ChaincodeEvents` 流断开, 缓存自动标记为不可用并清空, 所有请求无缝降级为直调 `EvaluateTransaction("VerifyChainState")`, 直到事件流重连成功并刷新基线, 彻底避免断流期读取过期状态.
4. **同步提交与原生历史**: 所有链上写入直接调用 `fabric-gateway` 的 `contract.SubmitTransaction(...)` 完成背书, 排序与提交确认, 移除手写原始 Protobuf 日志与 202 轮询; 历史审计直接调用链码包装的 `stub.GetHistoryForKey(key)`.

**备选方案**: 仅用 `EvaluateTransaction` 返回原始记录包, 全部状态检查放在链下 Go 执行. 选择合约协同核验的理由: 既把链上状态闭包校验收口在智能合约内 (强贴合 R3 "结合智能合约, 降低交互与计算开销"), 又显著减少跨 gRPC 传输字节数与重复逻辑.

### Decision 3: 纯 Go 嵌入式 SQLite (`modernc.org/sqlite`) 替代 PostgreSQL

每个域在 `<instance>/data/<domain>.db` 持有独立 SQLite 文件 (启用 `PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;`), 单测直接使用 `:memory:`. 全部表精简为 7 张:
- A/B 域: `wallet_materials` (私钥/凭证/委托材料), `mcp_tokens` (令牌哈希, 主体 DID, 角色 Scope, 有效期与撤销状态), `tasks_local` (本地采购任务视图).
- C 域: `challenges` (一次性随机 nonce, 绑定 `actor/task_id/request_hash/expires_at/consumed_at`), `quotes` (锁定单价与总额的不可变报价), `orders` (含唯一索引 `(actor, task_id, action, idempotency_key)` 与 `request_hash` 实现幂等与冲突检测), `risk_contexts` (任务级 `NORMAL`/`ELEVATED`/`BLOCKED` 实时风控), `decisions` (完整审计记录: `decision_id`, `actor`, `action`, `allow`, `code`, `failed_object`, `block_number`, `cache_hit`, `latencies_ms`, `created_at`).

**备选方案**: 保留单一 PostgreSQL 容器. 放弃理由: 去掉区块镜像和 Outbox 后数据库仅承担简单事务与查询, 嵌入式 SQLite 省去 Docker 容器与 `testcontainers-go`, 让离线单测毫秒级运行, 部署和清理极度清爽.

### Decision 4: 标准本地 HTTP MCP + 现成 Agent 接入, 移除自研 Agent 与 Web 前端

- A/B 域在本地明文 HTTP (`http://127.0.0.1:<port>/mcp`) 使用官方 `modelcontextprotocol/go-sdk` 暴露标准 Streamable HTTP MCP Server, 以 `Authorization: Bearer <token>` 鉴权并按令牌绑定的主体 DID 与角色裁剪可见工具:
  - A1 工具: `inspect_wallet`, `list_tasks`, `delegate_grant`, `replace_grant`, `revoke_grant`.
  - B1/B2 工具: `inspect_wallet`, `request_quote`, `create_order`, `query_decisions`.
- 全部密钥保管, 凭证组装, SD-JWT 披露选择, 挑战请求, `KB-JWT` 签名及幂等键生成严格在 MCP 工具内部由确定性钱包执行, 外部 LLM 客户端只能传递业务参数 (如 `taskId`, `productId`, `quantity`, `quoteId`, `maxAmount`), 无法接触任何私钥或绕过协议约束.
- 各域同时暴露简洁的本地 HTTP 端点用于 `did:web` 文档读取 (`/.well-known/did.json` 及 `/subjects/{id}/did.json`, 验证端仍按链上 `didDocumentDigest` 核对完整性), 委托材料交付以及 C 域网关 (`/auth/challenges`, `/access/execute`, `/risk/{taskId}`, `/decisions`).
- 演示反馈通过高可读结构化日志 (带时间戳, 域标签 `[A-MCP]`/`[B-MCP]`/`[C-GATEWAY]`/`[FABRIC-EV]`, 动作, 金额, 耗时拆分, 放行/拒绝码) 与 `grad inspect` (ASCII 信任链, 委托树与决策表) 呈现.

### Decision 5: 一等公民多实例隔离与幂等引导 (`grad up/down/destroy/ps/clean`)

解决"命令晦涩"和"Agent 验证残留污染用户 Demo"问题:
- 所有实例统一存放在 `.local/instances/<name>/`, 内含 `instance.json` (实例名, 是否临时 `ephemeral`, 自动分配端口表, 通道名, 创建时间), `crypto/`, `data/`, `mcp.json` (可直接供 Claude Code / Cursor 使用) 与 `tokens.env`.
- `grad up` 默认操作 `--name demo` (固定首选端口段 Fabric `17000..17007`, HTTP `18100..18103`), 幂等执行 4 步: 准备工具与加密材料 -> 启动 3 Peer + 4 SmartBFT Orderer + 1 CCaaS 链码容器 -> 部署并初始化链码及三域演示数据 -> 启动本地 T/A/B/C HTTP/MCP 服务并输出状态面板与 `mcp.json` 路径.
- 启动额外实例 (`grad up --name demo2`) 或临时验证实例 (`grad up --ephemeral`) 时自动探测连续空闲端口段, 设置独立 `COMPOSE_PROJECT_NAME=grad-<name>` 与 Docker Label (`io.grad.managed=true`, `io.grad.instance=<name>`, `io.grad.ephemeral=true|false`).
- `grad ps` 聚合本地目录与 Docker Label 状态, 一眼标出运行中, 已停止与孤立残留实例; `grad destroy --name <name>` 与 `grad clean [--ephemeral|--all]` 按 Label 彻底销毁容器, 网络, 卷与本地目录, 保证零残留.
- `grad exp` 默认自动创建独立 `--ephemeral` 实例跑实验并在结束后通过 `defer` 清理 (可传 `--keep-instance` 排障).

### Decision 6: 四组轻量论文实验设计与对照维度

- **Exp-1 (功能闭环与 MCP 接入)**: 验证 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 双模式完整采购流程 (800 元成单, 1200 元超额拒单) 及 MCP 工具调用轨迹; 默认支持确定性 MCP 协议客户端离线/真链一键复现, 同时支持传入外部 OpenAI 兼容端点 (极简 ~80 行原生 `net/http` 调用, 不引入重型 LLM SDK) 采样真实 LLM 轨迹.
- **Exp-2 (安全边界 SG1-SG6)**: 约 18 个清晰回归用例覆盖伪造身份, 域资格越界/撤域, 挑战重放, 持有者不符, 权限扩张, 链拼接, 祖先暂停/撤销, 密钥轮换失效, 报价篡改/过期, 风控升级拦截与幂等冲突, 核对精确错误码与零副作用.
- **Exp-3 (动态授权调整与原生事件实时撤销)**: 执行暂停/恢复/撤销/改派 (B1->B2)/风控升级全流程, 实测多轮撤销交易提交 -> Fabric SmartBFT 提交确认 -> `ChaincodeEvents` 到达 C 失效缓存 -> 下一次访问被拒的端到端撤销生效延迟与零漏放.
- **Exp-4 (轻量化性能对比与可扩展性)**: 同输入配对评测 4 组配置:
  - `C0`: 集中式 SQLite 登记与验证 (延迟参考下界);
  - `B0`: 朴素区块链方案 (逐键 `EvaluateTransaction` N 次查询 + 每次全量验签, 无缓存);
  - `B1`: 本文智能合约单次聚合核验 (`VerifyChainState` 1 次查询 + 全量验签);
  - `B2`: 本文完整轻量化方案 (`VerifyChainState` + `ChaincodeEvents` 事件驱动内存缓存 + 静态验签缓存);
  以及委托深度 `1/2/4/8` 跳验证延迟与证据包字节开销统计.

## Risks / Trade-offs

- **[Risk] 本地明文 HTTP 仅适用于单机原型演示, 论文中可能被追问传输层安全** -> Mitigation: 在 [DESIGN.md](../../../docs/DESIGN.md) 与论文中明确区分 Fabric 通道内部 (已全程开启原生 TLS + MSP) 与应用层安全 (业务请求端到端受 ES256/SD-JWT/KB-JWT 签名与链上 `didDocumentDigest` 保护, 传输层可按需由反向代理或 TLS 开关加固, 不影响协议核心安全属性 SG1-SG6).
- **[Risk] 内存缓存失效依赖 `ChaincodeEvents` 推送, 在区块提交到事件到达 C 网关的极短时间窗 (通常毫秒级) 内可能出现极短缓存滞后** -> Mitigation: 在事件断流时立即清空并降级直查链码 (fail-closed); 在论文 Exp-3 中如实测量并报告 SmartBFT 提交延迟与事件到达延迟, 将其作为轻量缓存与实时性权衡的量化依据.
- **[Risk] 单 CCaaS 链码容器供 A/B/C 三个 Peer 共用时, 需确保三个组织安装完全一致的链码包 ID 与 TLS/明文配置** -> Mitigation: CCaaS 打包模板固定 `code.tar.gz` 指向 `chaincode:9999`, 三组织安装同一包产出完全相同的 `packageID`, 并在 `lifecycle` 部署步骤中显式校验三组织已安装并提交同一 `packageID` 后再启动健康检查.
- **[Risk] 删除大量旧模块与旧规范属于一次性破坏性重构, 需确保不遗漏任何 [毕设要求.md](../../../毕设要求.md) R1-R5 追踪点** -> Mitigation: 在 `tasks.md` 末尾设置专门的 R1-R5 对照核验与全量离线/真链验收任务, 并在更新 `docs/DESIGN.md` 时保留完整的 R1-R5 需求追踪总表.

## Migration Plan

1. 本仓库处于 `v1.0.0` 之前, 允许直接破坏性重构, 无需保留历史兼容层或迁移旧数据库数据.
2. 在实施阶段分步推进: 先建立单 `go.mod` 与精简核心包 (`protocol`, `chaincode`, `fabric`, `policy`, `store`, `service`, `mcp`, `lifecycle`, `exp`) 并完成离线单测与真链验证 -> 移除旧六模块目录 (`protocol/`, `chaincode/`, `framework/`, `apps/`, `agent/`, `experiments/`), `go.work`, `web/` 与 `infra/demo/` -> 同步精简 `mise.toml`, `AGENTS.md`, `README.md`, `docs/` 与 `TODO.md` -> 在干净临时实例跑通全部单元测试, 演示场景与 Exp-1~Exp-4 验证.
3. 如重构过程中需要参考历史协议细节或实验脚本, 可随时通过 Git 历史回溯, 不在工作树中保留冗余旧代码.
