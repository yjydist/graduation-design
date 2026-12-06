# Proposal

## Why

当前项目总代码量约 8.8 万行 (含 6 个 `go.work` 子模块, 自研双 SDK Agent 运行时, 1.1 万行 React 前端与 Caddy, PostgreSQL 区块镜像与 1 秒探针循环, 手写 Fabric 原始提案日志及金融级双阶段核账状态机), 工程和概念复杂度远超本科毕业设计需求, 同时分散在 Shell/Python/多二进制中的运维命令容易产生容器与端口残留, 影响日常验证与答辩演示.

本变更在 100% 满足 [毕设要求.md](../../../毕设要求.md) R1-R5 的前提下, 对架构进行大刀阔斧的简化重构: 回归单一 `go.mod`, 全面采用 Hyperledger Fabric 原生能力 (`fabric-gateway`, 智能合约单次原子快照核验与原生 `ChaincodeEvents` 事件缓存), 移除自研 Agent 与 Web 前端, 改以标准本地 HTTP MCP + Bearer Token 接入现成大模型客户端, 并由统一 Go CLI (`grad`) 提供幂等, 多实例隔离与高可读日志的演示及实验体验.

## What Changes

- **BREAKING** 移除 `go.work` 与 6 个子模块 (`protocol`, `chaincode`, `framework`, `apps/procurement`, `agent`, `experiments`), 回归仓库根目录单一 `go.mod`, 统一输出 `build/grad` 主程序与 `build/authregistry` CCaaS 链码二进制; 遵循单向内向依赖与深模块原则, 不再拆分平行的"通用框架"与"第二业务(受控文档读取)"抽象层.
- **BREAKING** 移除 C 端 PostgreSQL 固定高度区块镜像 (`fabric_head`/`fabric_block`/`fabric_version`/`fabric_current`), 1 秒刷屏探针交易循环, 手写原始 Protobuf 提案日志 (`journal`) 及异步操作租约状态机; 全面改用官方 `fabric-gateway` SDK 的 `SubmitTransaction`, 链码单次只读 `EvaluateTransaction("VerifyChainState")` 原子快照协同核验, `network.ChaincodeEvents` 事件驱动内存缓存失效, 以及原生 `GetHistoryForKey` 历史查询.
- **BREAKING** 移除 PostgreSQL 容器与 `testcontainers-go`, 移除金融级双阶段核账 (`reconcile.go`) 与 6 张 Outbox 表; 改用纯 Go 嵌入式 SQLite (`modernc.org/sqlite`), 仅保留核心业务表 (钱包材料, MCP Token, 一次性挑战, 报价, 订单+唯一幂等键, 风险状态与决策审计).
- **BREAKING** 移除自研 `agent/` 模块 (OpenAI/Anthropic SDK, worker 轮询与派单租约队列), 移除 `web/` (1.1 万行 React/TypeScript 前端), Caddy 反代及 `infra/demo/` Python 编排脚本; A/B 域在本地明文 HTTP (`http://127.0.0.1:<port>/mcp`) 暴露标准 Streamable HTTP MCP + Bearer Token, 直接接入 Claude Code / Cursor 等现成 Agent, 并由确定性钱包隔离私钥与签名.
- **BREAKING** 精简身份与协议边缘复杂度: 保留 T 共同信任根, 域认证, IA/IB/IC 凭证, `did:web` 摘要锚定, 带盐账号承诺, 密钥轮换, 双域关联, W3C VC/SD-JWT 按需披露, 一次性挑战 `KB-JWT` 与双模式逐跳单调收缩委托; 移除无旧私钥管理账户双证明恢复, 编译期源码哈希注入, 手写严苛 I-JSON 解析器及 60+ 细分错误码 (收敛至约 15 个清晰领域错误码).
- 保留并精简 [infra/fabric/](../../../infra/fabric/) 的 Fabric 3.1.5 三域 Peer + 四节点 SmartBFT 通道配置 (移除 Postgres 与 rogue 节点, 统一单 CCaaS 链码容器), 新增基于 `grad` CLI 的多实例隔离生命周期管理 (`.local/instances/<name>/`, 自动端口分配, Docker Label 精准追踪, `--ephemeral` 临时验证实例与一键彻底清理) 及高可读结构化实时演示日志.
- 更新四组论文实验 (`Exp-1` 至 `Exp-4`): `Exp-3` 实测原生 `ChaincodeEvents` 驱动的端到端撤销生效延迟; `Exp-4` 对比 `C0` (集中式 SQLite), `B0` (朴素逐键查链), `B1` (单次合约聚合核验) 与 `B2` (合约聚合 + 原生事件缓存) 以及 1/2/4/8 跳委托开销.

## Capabilities

### New Capabilities
- `multi-instance-demo-cli`: 统一 Go CLI (`grad`) 与多实例隔离生命周期管理 (幂等 `up`/`down`/`destroy`/`ps`/`clean`, 自动空闲端口分配, `--ephemeral` 临时实例与 Docker Label 清理, ASCII 信任链/委托树检视, 脚本化场景演练与高可读结构化实时演示日志).

### Modified Capabilities
- `verifiable-protocol`: 精简为单模块纯协议包 (`internal/protocol`), 保留 `did:web`, 账号承诺, W3C VC/SD-JWT, `KB-JWT` 与委托单调收缩, 去除严苛手写 I-JSON, 管理账户双证明恢复编码与冗余错误码.
- `authorization-registry`: 链码改为原生协同核验与事件发布架构, 新增单次原子快照核验查询 `VerifyChainState`, `SetEvent("RegistryChanged")` 变更事件与 `GetHistoryForKey` 历史查询, 移除探针交易, 异步操作日志与编译期源码哈希校验.
- `permissioned-ledger`: 保留 Fabric 3.1.5 三域 Peer + 四节点 SmartBFT 通道, 移除 Postgres 服务, rogue 节点与探针活跃度约束, 收敛为单 CCaaS 链码容器并由 Docker Label 托管生命周期.
- `direct-access-gateway`: C 网关改用 `fabric-gateway` 单次 `VerifyChainState` + `ChaincodeEvents` 内存缓存失效 + OPA/Rego + SQLite 事务 (唯一幂等键与决策审计), 移除固定高度镜像复核, mTLS 与双阶段核账 Outbox.
- `agent-tool-runtime`: 精简为 A/B 域本地明文 HTTP Streamable MCP Server + Bearer Token 与确定性隔离钱包, 移除自研 `agent/` 运行时, LLM SDK, 派单租约队列, Web 助手提议流与六模块依赖脚本.
- `reproducible-procurement-experiments`: 重构为单二进制 `grad exp` 四组轻量实验套件 (`Exp-1` 双模式 800/1200 + MCP 轨迹, `Exp-2` SG1-SG6 边界, `Exp-3` 动态调整与原生事件撤销延迟, `Exp-4` `C0`/`B0`/`B1`/`B2` 与 1/2/4/8 跳开销), 自动在隔离临时实例运行与清理.
- `project-task-interface`: 精简 `mise.toml` 为仅依赖 Go 的 5 个顶层任务 (`build`/`test`/`demo`/`clean`/`exp`), 移除 Node.js, Python 与多模块测试任务.
- `fixed-height-state`: 移除全部固定高度区块镜像与单调时钟探针需求 (由原生 Fabric `VerifyChainState` 与 `ChaincodeEvents` 替代).
- `domain-web-workbench`: 移除全部 React/Caddy 浏览器工作台需求 (由 `multi-instance-demo-cli` 与外部 MCP 客户端替代).
- `extensible-agent-framework`: 移除六模块通用扩展框架与第二业务需求 (聚焦单 `go.mod` 三域采购原型与业务无关纯协议核).

## Impact

- **仓库与模块**: 删除 `go.work`, `go.work.sum`, `agent/`, `web/`, `infra/demo/`, `infra/check_go_dependencies.py` 以及旧的 `protocol/`, `chaincode/`, `framework/`, `apps/procurement/`, `experiments/` 多模块布局; 重组为单 `go.mod` 下的 `cmd/` 与 `internal/` 清晰包结构.
- **依赖与运行环境**: 移除 `pgx/v5`, `testcontainers-go`, `openai-go`, `anthropic-sdk-go`, Node.js, Caddy 与 Python 编排依赖; 新增 `modernc.org/sqlite`, 保留核心依赖 (`fabric-gateway`, `fabric-chaincode-go/v2`, `go-jose/v4`, `opa`, `modelcontextprotocol/go-sdk`, `cobra`). 离线构建与测试零 Docker, 零外部数据库.
- **文档与规范**: 同步精简 `README.md`, `AGENTS.md`, `docs/DESIGN.md`, `docs/IMPLEMENTATION.md`, `docs/AGENT.md`, `experiments/README.md`, `experiments/实验计划.md` 与 `TODO.md`, 保持与新架构一致, 为 `paper/thesis.md` 正文写作奠定清晰基线.
