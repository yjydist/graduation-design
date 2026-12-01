# Proposal

## Why

当前系统在原型迭代过程中将采购业务概念 (`procurement`, `ProductID`, `SupplierID`, `Quote`, `Order`, `PurchasingAuthority`, `RP`/`BM` 硬编码), 历史版本号与兼容字段 (`grad-auth-v1`, `schemaVersion`, `/v1/`, `e6-analyzer/v2`, 17 个增量补丁 SQL), 以及 LLM/MCP 智能体运行时全部耦合进了底层核心包 (`protocol/`, `chaincode/`, `platform/`), 导致三类结构性问题:
1. 毕设的核心研究对象是"面向智能体的通用区块链跨域认证与委托授权方法", 而非采购系统本身; 现有核心层无法在不修改底层协议与链码的前提下支撑其他业务或扩展新的授权模式.
2. Agent 仅在编译期做了包隔离, 运行期仍焊死在工作台单体后端进程中并通过同进程内存管道调用 MCP; 工作台后端强依赖 LLM 配置且把模型配置与密钥算入部署材料摘要 (`material_digest`), 换一次模型配置必须清理重建整条链和数据库, 且外部 MCP 客户端无法平权接入.
3. 仓库内存在 5 个浅层 `*model` 镜像 DTO 包, 碎片化单文件 adapter 包以及超出本科毕设体量的 `E1-E8` 庞大实验计划.

项目尚未达到 `v1.0.0`, 依据 `AGENTS.md` 零历史兼容负担与整洁架构原则, 应一次性将核心层提纯为"业务无关, 授权可扩展, 面向不可信多跳智能体"的通用框架, 将采购收口为框架之上的极简示范应用, 将 Agent 彻底解耦为零系统依赖的独立模块, 并将实验精简为直击 R1-R5 的 4 组本科毕设核心实验.

## What Changes

- **BREAKING** 重构仓库为 6 个严格单向依赖的独立 Go 模块 (`protocol/`, `chaincode/`, `framework/`, `apps/procurement/`, `agent/`, `experiments/`) 并移除旧 `platform/` 单体目录:
  - `protocol/` (`grad/protocol`): 彻底剥离采购业务字段与 `schemaVersion` / `-v1` 版本前缀, 新增通用单调收缩约束引擎 (`Constraints`: 内置 `max`/`min`/`in`/`eq` + 可扩展算子注册表), 通用任务摘要与通用请求信封 (`payload`).
  - `chaincode/` (`grad/chaincode`): 通用化 Fabric 登记链码 `authregistry`, 移除硬编码通道名, `"C"` 域, `PurchasingAuthority` 与 `if RP else BM` 分支, 引入声明式可扩展根授权模式规则 (`AuthModeRule`) 与通用域授权权威 (`DomainAuthority`).
  - `framework/` (`grad/framework`): 打造零业务硬编码, 零 MCP 依赖, 零 LLM 依赖的通用跨域认证与智能体安全委托框架, 聚焦五大"智能体原生"安全机制 (人机主体区分 `USER`/`AGENT`/`SERVICE`, 决策-执行硬隔离的 `AgentWallet` 与 `ExecutionScope`, 任务绑定与单调收缩多跳委托/原子改派, 发送前意图锁与通用未知动作核账, 资源网关固定高度一致视图与锁后 OPA 复核); 按 DIP 消灭 5 个 `*model` 镜像包与 4 个微碎片 adapter, 将 17 个历史 SQL 折叠为单一干净初始 `schema.sql`, 提供 `fwctl` 运维 CLI (移除 `ledgerctl mcp`).
- **BREAKING** 新建极简三域采购示范应用 `apps/procurement/` (`grad/procurement`):
  - 纯粹调用 `framework/` 公开 API 注册采购 `quote.read` / `order.create` `ActionHandler` 与采购扩展 OPA 策略, 业务表独立维护于单一 `schema.sql`.
  - 业务层自行按采购与工作台接口包装 Streamable HTTP MCP Server (`/mcp`) 与基于 `USER`/`ACTOR` Scoped Token 的鉴权和自动 `ToolTrace` 审计 (框架核心不提供也不依赖 `mcpkit`).
  - 所有自研 REST/网关/管理/审计路径去除 `/v1` 前缀 (`/api/*`, `/auth/challenges`, `/access/execute`, `/registry/management/*`, `/internal/*`, `/audit/*`).
- **BREAKING** 新建完全独立的参考 AI Agent 模块 `agent/` (`grad/agent`):
  - 零依赖 `protocol/`, `framework/` 与 `apps/procurement/`, 仅依赖官方 MCP SDK 与 OpenAI/Anthropic SDK.
  - 统一极简配置 (`agent.example.yaml` + `.local/agent.yaml` + 环境变量/密钥文件优先级), 提供 `grad-agent worker` (无人值守中间流程), `grad-agent serve` (承接工作台便捷助手入口) 与 `grad-agent doctor` (LLM 与 MCP 一键自检).
- **BREAKING** 升级前端工作台 (`web/`) 与演示编排 (`infra/demo/`):
  - 采购起点改为直接结构化表单创建并确认 (不再强绑 LLM 聊天); B 域管理员新增派单队列与执行状态视图; 所有登录角色共享统一的"Agent 助手入口"(无 Agent 时优雅降级) 与 "MCP 接入与令牌中心" (签发/吊销 Scoped Token 并生成标准 `mcp.json`).
  - `mise run demo:up` 零 LLM 配置即可完整启动三域工作台; 从 `material_digest` 中彻底移除所有 LLM 配置文件; 若存在本地 Agent 配置则自动挂载独立 `agent` sidecar, 换模型/换密钥仅需秒级重启 Agent 进程.
- **BREAKING** 精简本科毕设实验体系 (`experiments/`):
  - 收拢原 `E1-E8` 为 4 组直击安全性, 动态灵活性与轻量化效率的核心实验 (`Exp-1` 功能闭环与第二业务通用性, `Exp-2` SG1-SG6 代表性攻防回归, `Exp-3` 动态调整与撤销窗口实测, `Exp-4` C0/B0/B1 延迟拆解/深度扩展/链上链下开销对照), 移除历史 `v2` 分析器版本号与冗余测试样板.

## Capabilities

### New Capabilities

- `extensible-agent-framework`: 业务无关, 面向不可信多跳智能体的通用跨域认证与可扩展委托框架 (六模块单向依赖边界, 链上声明式 `AuthModeRule` 与链下 `AuthModeRegistry`, 通用单调收缩约束算子引擎, 通用 `AuthGateway` 中间件与 `ActionHandler` 插件机制, 框架零业务/零 MCP/零 LLM 约束及多业务通用性验证).

### Modified Capabilities

- `verifiable-protocol`: 移除 `grad-auth-v1` / `schemaVersion` / `-v1` 等冗余版本标识及采购硬编码字段, 将委托声明, 任务规范与访问请求重构为通用 `Constraints` 与通用 `payload` 协议契约.
- `authorization-registry`: 将链码与登记管理去采购化与去版本化, 支持声明式可扩展根授权模式规则与通用域授权权威 (`DomainAuthority`), 合并历史补丁迁移并去掉 `/v1` 管理路由前缀.
- `permissioned-ledger`: 移除 `deploymentId` 中的 `schemaVersion` 绑定与写死采购通道/单任务创建者的限制, 保持 Fabric SmartBFT 许可通道治理与部署隔离契约.
- `fixed-height-state`: 将状态源与发送意图持久化契约去采购化 (移除报价专属绑定方法), 保留固定高度一致视图, 单调探针租约与历史 `h`/`r` 复核能力.
- `direct-access-gateway`: 将资源网关重构为业务无关的通用 `AuthGateway` 与通用未知动作核账内核, 通过 `ActionHandler` 与扩展策略包挂载采购等具体业务, 去掉 `/v1` 路径前缀.
- `agent-tool-runtime`: 将框架隔离钱包 (`AgentWallet` + `ExecutionScope`) 与 MCP/LLM 彻底解耦; 将独立参考 Agent 提取为零系统依赖的 `grad/agent` 模块并统一配置与自检工具; 将 MCP 包装与 Scoped Token 鉴权归属业务层; 更新 6 模块架构守卫规则.
- `domain-web-workbench`: 将三域工作台重构为 `apps/procurement` 示范应用, 起点改为表单直达, 补齐 B 域派单视图与全角色统一 Agent 入口和 MCP 令牌管理中心, 去掉 `/api/v1` 前缀, 解绑 `demo:up` 对 LLM 配置与 `material_digest` 的强依赖.
- `reproducible-procurement-experiments`: 将正式实验收口为 4 组精简本科毕设核心实验 (`Exp-1` ~ `Exp-4`), 对接新 6 模块布局并移除历史 `v2` 分析器版本号与 `experiments/llm.env` 硬编码配置.
- `project-task-interface`: 更新根 `mise.toml` 任务目录以反映 `fwctl`, `procurement-node`, `grad-agent` (`agent:doctor`), 零 LLM 可启的 `demo:*` 以及 `Exp-1` ~ `Exp-4` 入口, 移除 `ledger:mcp`.

## Impact

- **代码与模块**: 新增 `framework/`, `apps/procurement/`, `agent/`; 重构 `protocol/`, `chaincode/`, `experiments/`, `web/`, `infra/`; 迁移完成后完整删除 `platform/`.
- **数据库与部署**: 折叠 17 个历史 SQL 迁移为框架 `schema.sql` 与采购 `schema.sql`; 演示部署目录结构简化且不再将模型凭据纳入实例材料摘要.
- **API 与协议**: 属于 `v1.0.0` 前的破坏性架构重整; 所有自研协议与 HTTP 路由去掉 `schemaVersion` 与 `/v1` 前缀, 外部 Agent 接入统一升级为业务侧 Streamable HTTP `/mcp` + Scoped Bearer Token.
- **文档与论文**: 同步更新 `AGENTS.md`, `README.md`, `TODO.md`, `docs/DESIGN.md`, `docs/IMPLEMENTATION.md`, 新增 `docs/AGENT.md`, 支撑论文以"通用智能体安全框架 -> 采购示范实例化 -> 四组精简实验验证"为主线成文.
