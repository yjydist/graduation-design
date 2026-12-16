# AGENTS.md

## 最高工程准则

- **核心框架与上层业务及底层底座双解耦**. 协议与域节点只表达认证, 委托和准入. 场景装配负责选择业务处理器, 策略, 账本和存储实现, 并指定域拓扑.
- **本科毕设精简原则**. 使用单一 `go.mod`, 优先选择职责清晰的深模块. 按当前用例定义窄接口, 保持实现可独立阅读和验证. 并且需要评估并保证项目规模符合本科生毕设的水平.

## 仓库结构与包依赖

仓库使用根目录 `go.mod`. `cmd/grad` 处理命令行并调用 `internal/lifecycle` 装配应用与运行环境, `cmd/chaincode` 启动 Fabric CCaaS 链码.

| 路径 | 职责 |
| --- | --- |
| `internal/protocol/` | 签名材料, 登记记录, 委托范围与持有者绑定. |
| `internal/chaincode/`, `internal/fabric/` | 登记合约, Fabric Gateway 与事件缓存. |
| `internal/framework/` | 通用域节点, 隔离钱包, 准入流程与适配器接口. |
| `internal/accesshttp/` | 通用挑战与准入 HTTP 端点, 协议错误响应. |
| `internal/procurement/` | 商品目录, 报价与幂等下单. 采购 SQL 适配器使用 SQLite 事务及 rowid. |
| `internal/demoagent/`, `internal/web/` | B1 的模型采购与演示控制台. |
| `internal/store/`, `internal/policy/` | 本地 SQLite 与 OPA/Rego. |
| `internal/lifecycle/`, `infra/fabric/` | 隔离实例, Fabric 通道与 CCaaS 部署. |
| `internal/exp/`, `experiments/` | 实验运行代码与实验使用文档. |

- 协议核仅依赖 Go 标准库与 go-jose. 链码仅依赖协议核与 Fabric 链码 SDK. 框架仅依赖标准库与协议核, 域节点只读登记, 网关通过 VerificationState, Store, PolicyEvaluator 与 BusinessHandler 调用外部能力.
- `mise run build` 构建主程序与链码. `mise run test` 执行离线单测及架构守卫. `mise tasks` 显示公开任务.
- 真实 Fabric 验证使用 `grad up --ephemeral`, 实验默认使用独立临时实例. 仅清理本次创建的隔离实例, 保留用户的命名实例和历史验收材料.



## 代码修改, 重构与演进

- **拒绝最小补丁心态**: 在既有代码库中新增功能或修复缺陷时, 不要只寻找成本最低的补丁方案. 必须思考 "如果系统最初就包含该需求, 其优雅架构应该长成什么样", 并主动将代码重构至该理想形态.
- **v1.0.0 前允许破坏性重构**: 在打上 `git tag v1.0.0` 之前, 允许破坏性重构, 不考虑任何历史兼容性, 一切选择最优设计. 涉及目录组织, 模块边界, 公开 API, 协议字节格式, REST 接口, 链码接口, 数据库表结构与 CLI 时, 优先追求高内聚, 低耦合, 深模块与严格单向依赖, 直接移除过时字段, 历史前缀, 上帝包与过渡适配层, 并同步更新契约与规范.

## 文档, OpenSpec 与论文规范

- **格式与标点**: 项目文档使用 Markdown (`.md`), 直接阅读和编辑, 不生成文档 PDF 或维护文档构建脚本; 不写文档版本号或创建/更新/修订日期等维护元信息 (论文版本, 依赖版本, 任务期限和实验时间等正文事实按需保留). 文档间使用相对链接指向 `.md` 源文件; 需要引用章节编号的标题显式保留编号并同步更新引用. 所有文档正文与代码统一使用 ASCII 半角标点 (顿号用半角逗号加空格替代, 句末用半角句号, 引号用半角双引号; 引用他人原文按原样保留并标注出处). 图形优先使用 Mermaid 源码 (`flowchart TB` 方向) 放在 `mermaid` 围栏代码块中.
- **内容边界**: 机制由 [docs/DESIGN.md](docs/DESIGN.md) 定义 (内置 R1-R5 需求追踪总表), 契约与测试向量由 [docs/IMPLEMENTATION.md](docs/IMPLEMENTATION.md) 维护, 仅在设计或契约变化时更新, 不记录阶段状态, 排期或运行日志, 不得链接 TODO, 变更任务, 核验记录, 证据索引或含进度内容的模块 README (任务和核验记录可引用 `docs/`). `README.md` 维护阅读与运行入口, `TODO.md` 维护进度与退出条件.
- **OpenSpec 工作流**: 项目契约或实验规范变化时走 OpenSpec. 所有 OpenSpec 制品与 `openspec-verify-change` 检验报告必须使用简体中文和 ASCII 标点符号. 活动变更制品随规划, 实施和核验更新, `openspec/changes/archive/` 历史归档保留当时的任务与结论, 不随当前进度改写.
- **论文工作区与原创要求**: `paper/` 仅保留单文件论文草稿 (`thesis.md`), 稳定编号的参考文献元信息表 (`references.md`) 与工作区入口 (`README.md`), 不在仓库内保存参考论文 PDF. 论文文字复制比必须小于等于 10%.
