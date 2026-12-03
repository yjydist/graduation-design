# Tasks

## 1. 工作区基线与六模块架构守卫

- [x] 1.1 在 `go.work` 中建立 `protocol/`, `chaincode/`, `framework/`, `apps/procurement/`, `agent/`, `experiments/` 六模块工作区骨架并初始化新模块 `go.mod`, 运行 `go work sync` 与 `go list -m all` 验证六模块可被解析且无循环依赖.
- [x] 1.2 更新 `infra/check_go_dependencies.py` 与各模块 `arch_test.go` 静态规则 (强制 `protocol/`/`chaincode/`/`framework/` 零采购词, 零 MCP SDK 与零 LLM SDK 导入, `framework/` 领域包零驱动导入且无 `*model` 镜像包, `apps/procurement/` 零 LLM SDK 导入, `agent/` 零本仓模块导入), 编写正反例单元测试并运行 `mise run test:arch` 确认守卫按预期拦住违规导入.
- [x] 1.3 同步更新根 `AGENTS.md` 与各顶层模块 `AGENTS.md` 中的六模块拓扑与依赖约束说明, 核对全文使用简体中文与 ASCII 标点且无残留旧五层或 `platform/` 引用.

## 2. 协议核纯化与通用链码重构 (`protocol/` + `chaincode/`)

- [x] 2.1 在 `protocol/registry/` 中移除 `grad-auth-v1`, `schemaVersion`, `-v1` purpose 后缀, 通道名 `"procurement"`, `PurchasingAuthority`, `RP`/`BM` 硬编码及采购专属错误码; 新增通用多作用域 `Domain.Authorities`, 声明式 `AuthModeRule` 与无版本 `DeploymentFields`, 运行 `go test grad/protocol/registry/...` 并校验 `grad/protocol/registry` 零第三方依赖.
- [x] 2.2 新增 `protocol/constraints.go` 实现通用单调收缩约束引擎 (内置 `max`, `min`, `in`, `eq` 算子与可扩展 `OperatorRegistry`), 重构 `protocol/grant.go`, `protocol/request.go`, `protocol/evidence.go` 与 `protocol/wire.go` 使用通用 `Constraints` 与通用 `payload` JSON 并移除 `QuotePayload`/`OrderPayload` 及 `schemaVersion`, 更新静态测试向量并通过 `go test -race grad/protocol/...`.
- [x] 2.3 重构 `chaincode/registry/` 移除 `"C"` 域, `PurchasingAuthority` 与 `if RP else BM` 硬编码, 实现受控初始化注册 `AuthModeRule` (`RESOURCE_PREAUTH`, `DOMAIN_AUTHORITY` 等), `SetDomainAuthority`, 按 `mode/{modeId}` 动态校验根签发者资格以及 `Read` 键前缀更新, 补充扩展第三种模式 (如 `SELF_DELEGATION`) 与越权单测并通过 `go test -race grad/chaincode/...` 及 `mise run chaincode:build`.
- [x] 2.4 同步更新 `docs/DESIGN.md` 与 `docs/IMPLEMENTATION.md` 中协议编码, 通用约束算子, 链码注册规则与测试向量章节, 核对发布向量与 `protocol` 单测输出逐字一致.

## 3. 通用运行时框架抽取与多业务通用性验证 (`framework/`)

- [x] 3.1 构建 `framework/ledger/` 状态源纯抽象端口 (`StateSource`, `HistoricalStateSource`, `RegistryWriter`) 与共享依赖闭包装配器, 迁移并提纯 `framework/storage/fabric/` (Deliver 块流校验, 固定高度视图, 单调探针租约, 原交易日志, 链码部署) 与 `framework/storage/central/` (集中式对照源), 通过 `go test -race grad/framework/ledger/...` 与 `go test -tags=db grad/framework/storage/...`.
- [x] 3.2 按深模块与依赖反转原则重构 `framework/identity/`, `framework/delegation/` (含可扩展 `AuthModeRegistry`), `framework/policy/` (框架基线 OPA 引擎与业务 Rego 插件槽), 彻底消除旧 `internal/*model` 镜像 DTO 包与单文件微适配器包, 编写离线与数据库集成测试并通过 `go test -tags=db -race grad/framework/{identity,delegation,policy}/...`.
- [x] 3.3 重构 `framework/gateway/` 为业务无关通用 `AuthGateway` 中间件, `ActionHandler` 插件注册表与通用未知动作核账内核 (去 `/v1` 路由前缀: `/auth/challenges`, `/access/execute`, `/contexts/{taskId}`, `/decisions/{id}`, `/internal/reconciliation-cases`, `/audit/reconciliations`), 并重构 `framework/wallet/` 为零 MCP 依赖的 `AgentWallet` + `ExecutionScope` 沙箱与通用 `InvokeAction`/`ReconcileAction` (含发送前意图锁), 通过 `go test -tags=db -race grad/framework/{gateway,wallet}/...`.
- [x] 3.4 合并原 17 个历史增量 SQL 为单一干净初始文件 `framework/storage/postgres/schema.sql`, 实现 `framework/storage/postgres/` 全部领域仓储适配器与 `framework/transport/{mtls,httpx,redact}`, 实现框架运维 CLI `framework/cmd/fwctl/` (`deploy`, `check`, `inspect`, `invoke`, `operation`, 不含 `mcp`), 通过 `go build -o build/fwctl grad/framework/cmd/fwctl` 与 `go test -tags=db grad/framework/...`.
- [x] 3.5 在 `framework/testkit/` 中实现极简第二业务 (受控文档读取 `doc.read`, 约束文档集合与最大行数) 及面向失常智能体的原生安全边界测试 (零私钥/盐值暴露, 跨任务阻断, 越界拦截, 意图锁防改参重放), 跑通离线单测, DB 测试与 Fabric 实机验收, 并确认 `framework/` 的 `arch_test.go` 验证零采购词, 零 MCP SDK, 零 LLM SDK 导入.

## 4. 极简三域采购示范应用与业务自建 MCP (`apps/procurement/`)

- [x] 4.1 在 `apps/procurement/domain/` 中基于 `framework/` 公开 API 实现极薄采购业务层 (P1/P2 目录, `quote.read`/`order.create` `ActionHandler`, 采购扩展 `policy.rego`, 表单确认/运行状态机, B 域派单队列与五类证据投影), 并在 `apps/procurement/storage/postgres/schema.sql` 定义单一干净采购表结构, 通过 `go test -tags=db -race grad/procurement/domain/... grad/procurement/storage/...`.
- [x] 4.2 在 `apps/procurement/auth/` 实现浏览器会话鉴权与业务侧 Scoped MCP Bearer Token (`USER`/`ACTOR`, SHA-256 哈希存储, 权限裁剪与吊销), 在 `apps/procurement/mcp/` 使用官方 MCP SDK 自行包装 Streamable HTTP `/mcp` 服务 (暴露采购工具与委托/任务收件箱工具, 仅按 Token 确定身份, 禁止工具参数伪造 `actor`, 自动脱敏落库 `ToolTrace`), 通过 `go test -tags=db -race grad/procurement/{auth,mcp}/...`.
- [x] 4.3 在 `apps/procurement/api/`, `apps/procurement/seed/` 与 `apps/procurement/cmd/procurement-node/` 实现无 `/v1` 前缀的 `/api/*` REST API (含 B 域派单查询, MCP 令牌 CRUD, 签发短命 `USER` Token 的 `/api/assistant/chat` 薄代理及 OpenAPI `openapi.json`), 域间 mTLS API 与零 LLM 依赖的单域后端二进制, 通过 `go build -o build/procurement-node grad/procurement/cmd/procurement-node` 与 `go test -tags=db grad/procurement/...`.
- [x] 4.4 核对 `apps/procurement/` 与 `framework/` 已完整覆盖原 `platform/` 全部核心能力与安全回归后, 彻底删除旧 `platform/` 目录并从 `go.work` 移除 `grad/platform`, 运行 `mise run test:arch` 与 `go test -race grad/protocol/... grad/chaincode/... grad/framework/... grad/procurement/...` 全绿通过.

## 5. 独立参考 Agent 模块与零 LLM 演示编排 (`agent/` + `infra/demo/`)

- [x] 5.1 在 `agent/` (`grad/agent`) 中实现零本仓模块依赖的独立智能体模块: `agent/config/` (统一 `agent.example.yaml` + `.local/agent.yaml` + 环境变量与密钥文件优先级, 支持 `llm.default` 与按角色覆盖), `agent/llm/` (OpenAI/Anthropic 双协议循环, BaseURL `/v1` 规范化, 超时与脱敏), `agent/mcpclient/` (Streamable HTTP/Stdio 客户端与 SSE 通知), 并通过 `go test -race grad/agent/...`.
- [x] 5.2 实现 `agent/runtime/` (`worker` 无人值守中间流程认领与执行, `assistant` 承接工作台短命 Token 回调 `/mcp`), `agent/doctor/` (一键校验配置, LLM 连通性与 Tool Calling, MCP Token 鉴权与 `tools/list`) 以及独立入口 `agent/cmd/grad-agent/`, 通过 `go build -o build/grad-agent grad/agent/cmd/grad-agent` 与模拟 MCP/LLM 服务端全链路回归测试.
- [x] 5.3 改造 `infra/demo/` (原 `infra/workbench/`) 与 `infra/fabric/` 编排脚本: 更新通道默认名, 彻底从 `material_digest` 中移除所有 LLM 配置文件, 使 `mise run demo:up` 在无 `.local/agent.yaml` 时正常启动三域工作台; 检测到 `.local/agent.yaml` 时自动签发 `A1`/`B1` `ACTOR` Token 并拉起独立 `grad-agent` sidecar; 更换模型仅需重启 Agent 容器不重建链与库, 通过 `python -m unittest discover -s infra/demo -p 'test_*.py'`.
- [x] 5.4 编写 `docs/AGENT.md` (涵盖 30 秒配置内置 `grad-agent`, OpenAI/Anthropic/本机代理示例, `grad-agent doctor` 诊断及 Claude Code/Cursor 等外部 MCP 客户端接入指南), 更新 `mise.toml` 注册全部新任务并移除 `ledger:mcp`, 运行 `mise tasks` 与 `mise run agent:doctor -- --help` 核对入口.

## 6. 工作台前端升级 (`web/`)

- [x] 6.1 将前端契约生成脚本与 API 客户端对齐 `apps/procurement/api/openapi.json` 的无版本号 `/api/*` 路由 (更新 Caddy 代理转发 `/api/*` 与 `/mcp`, 移除全部 `/api/v1` 残留), 运行 `mise run web:typecheck` 与 `mise run web:test` 验证契约单源一致.
- [x] 6.2 改造采购发起起点为直接结构化表单创建并确认 (无 LLM 即可全流程发起采购与控制 `G1`), 补齐 B 域管理员的协作派单队列与执行轨迹视图, 运行前端领域与交互单元测试验证状态反馈与表单校验.
- [x] 6.3 为全部登录角色实现统一的 "Agent 助手入口" (挂载外部助手时可用, 未挂载时优雅降级提示外部 MCP 接入) 与 "MCP 接入与令牌中心" (展示本域 `/mcp` 端点, 可见工具清单, Token 创建/吊销及标准 `mcp.json` 一键复制), 通过 `mise run web:check` 与 `mise run web:test:browser`.

## 7. 精简四组本科毕设实验落地 (`experiments/`)

- [x] 7.1 清理旧 `E1-E8` 冗余驱动, 移除仓库内硬编码 `experiments/llm.env` 与历史 `v2` 分析器版本号; 将 `experiments/baseline/` (C0/B0/B1) 与 `experiments/cmd/exp/` 迁移至新六模块公开 API, 运行 `go test -p 1 grad/experiments/...` 与 `mise run test:arch` 验证编译期边界隔离.
- [x] 7.2 落地 `Exp-1` (`exp1_functional/`: 采购双模式 + 独立 `grad-agent` 经 Streamable HTTP `/mcp` 闭环 + `doc.read` 第二业务零框架修改验证) 与 `Exp-2` (`exp2_security/`: ~20 条覆盖 SG1-SG6 的代表性攻防回归与零副作用核对表), 验证离线复算与单测全绿.
- [x] 7.3 落地 `Exp-3` (`exp3_dynamic/`: 暂停/恢复/撤销/改派/风险升级轨迹 + `deltaState` 为 `1s`/`5s`/`15s` 撤销窗口多轮采样与 `0` 违规放行复算) 与 `Exp-4` (`exp4_performance/`: C0/B0/B1 分阶段延迟拆解, 委托深度 `1/2/4/8` 跳扩展与链上/链下开销对比), 通过 `mise run experiment:build` 与 `mise run experiment:test`.
- [x] 7.4 更新 `experiments/README.md`, `experiments/TODO.md`, 根 `README.md` 与 `TODO.md` 同步反映四组实验方法, 运行入口与毕业进度, 核对所有相对链接有效且无历史 `E1-E8`/`v1`/`v2` 残留.

## 8. 跨模块全栈验收与封板

- [x] 8.1 在无 Docker 与无模型密钥环境下运行 `mise run build`, `mise run test`, `mise run test:arch` 与 `mise run test:vet`, 确认六模块全部构建产物生成且零依赖违规或静态告警.
- [x] 8.2 在具备 Docker 的主机运行 `mise run test:db` 与 Fabric 实机集成验收, 并验证零 LLM `mise run demo:up` -> 表单发起 -> 挂载独立 `grad-agent` (及修改 `.local/agent.yaml` 秒级热重启) -> 外部标准 MCP 客户端接入 -> 三域双模式 800/1200 元与暂停恢复全流程演示通过.
- [x] 8.3 在独立隔离实例上完整执行 `Exp-1` ~ `Exp-4` 与离线复算, 核对全部原始证据与论文第 5 章所需图表数据可追溯且脱敏无凭据泄露.

## Workflow follow-up

- 完成全部实施任务与独立核验后, 归档 `rebuild-agent-auth-framework` 变更并将新规范同步至 `openspec/specs/`.
- 依据封板后的框架实现与 `Exp-1` ~ `Exp-4` 实测图表, 按第 1-6 章推进 `paper/thesis.md` 正文写作与查重复核.

## 9. 运行恢复与实验溯源回归

- [x] 9.1 处理失效和暂停派单, 验证租约隔离, 原报价恢复, 未知订单及运行到期.
- [x] 9.2 验证授权控制原键重放, 采购定案保留, 任务归属查询和助手恢复.
- [x] 9.3 实现 Exp-1 三域运行构建核对, 用 HTTPS 测试验证构建不匹配, 并验证实验失败诊断和原始数据离线读取.
- [x] 9.4 核对审查发现的恢复与取证差异. 覆盖钱包暂停重试, Fabric 终态失败, 采购运行分页, 双域工具轨迹, 固定 S 编号缺测, 根授权后的跳数及离线失败诊断.
- [x] 9.5 修复评审发现的四处回归. 验证四套件从干净检出经 mise 在默认目录生成计划和带 Git 来源的清单, 检查首次挑战过期可重试且不确定结果继续核账, 核对首条决定前的签发或收件额度及 C 域 RP 根授权摘要.
- [x] 9.6 清理根 mise 任务目录. 补齐采购节点和前端契约生成入口, 覆盖基线 PostgreSQL 测试, 修复 macOS 竞态任务的 SDK 选择, 移除重复的编译入口, 并在实机验收实例缺失时返回失败.

## 10. 评审修复

- [x] 10.1 为演示改派启动使用 B2 ACTOR Token 的独立 worker, 核对投影和编排.
- [x] 10.2 保留 MCP 令牌签发入口并跳过单个不合格 Actor, 核对状态读取错误仍返回.
- [x] 10.3 按原始运行终态复算, 核对缺失 summary.json 时报告错误.
- [x] 10.4 移除 S91 文档读取替代证据, 核对缺测状态与离线复算一致.
- [x] 10.5 为 Exp-1 两种模式的 F07 指定绑定运行 ID 的超额下单场景, 核对普通工作指令和网关拒绝证据.
- [x] 10.6 接通助手最近对话的浏览器请求, API 契约和回调, 核对追问携带正确的上下文.

## 11. 独立核验修复

- [x] 11.1 挂载通用登记管理 mTLS 接口, 验证受理, 原键重试, 版本冲突和原交易状态查询.
- [x] 11.2 接通无锁策略初验与锁后 OPA 定案, 验证两次求值分别读取当时的可信风险.
- [x] 11.3 回归双网关使用不同挑战提交同一订单键, 核对等锁到期, 同键异参与唯一订单.
- [x] 11.4 接通 A1/B1/B2 演示 worker 的 MCP 就绪检查和本域 CA 指引, 核对鉴权失败, 缺少认领权限与令牌弹窗. 对齐共同查询及锁后写入回调的规范, 保留权限与零副作用回归.

## 12. 归档前回归

- [x] 12.1 用实机回归初始化背书拒绝后显式换键, 以及原交易有效提交后恢复部署清单.
- [x] 12.2 用实机核对 2/3 业务背书, 3/3 链码治理, 授权模式规则绑定及重启与重建的部署标识.
- [x] 12.3 用 PostgreSQL 回归并发争抢回执, 过期令牌拒绝及原回执序号续送.
- [x] 12.4 记录 Exp-1 实际 Agent 配置路径, 补齐离线复算, 网关和任务结局的边界断言, 清理旧夹具与临时产物.
