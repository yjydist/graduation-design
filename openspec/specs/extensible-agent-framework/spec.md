# extensible-agent-framework Specification

## Purpose

提供业务无关, 面向不可信多跳智能体的通用区块链跨域认证与可扩展委托授权框架, 以严格六模块单向依赖隔离协议核, 链码, 框架运行时, 业务应用, 独立智能体与实验驱动, 并支持通过声明式授权模式, 通用单调收缩约束与插件化网关动作零修改承载任意跨域业务.

## Requirements

### Requirement: 六模块单向依赖与框架零业务零传输耦合
仓库工作区 (`go.work`) SHALL 组织为六个独立 Go 模块 (`protocol/`, `chaincode/`, `framework/`, `apps/procurement/`, `agent/`, `experiments/`). 核心框架模块 `grad/framework` SHALL 仅单向依赖 `grad/protocol`, 严禁出现采购业务硬编码或导入 `apps/procurement`, `agent`, MCP SDK (`modelcontextprotocol/go-sdk`) 或任何 LLM SDK (`openai-go`, `anthropic-sdk-go`). 独立智能体模块 `grad/agent` SHALL 零依赖 `grad/protocol`, `grad/chaincode`, `grad/framework` 与 `grad/procurement`. 架构边界 SHALL 由各模块 `arch_test.go` 与 `infra/check_go_dependencies.py` 在测试期静态强制阻断.

#### Scenario: 静态依赖守卫校验六模块边界

- **WHEN** 运行仓库架构与依赖检查 (`mise run test:arch`) 扫描六模块 Go 包导入图与 `go.mod` 依赖
- **THEN** `grad/framework` 零采购业务类型, 零 MCP SDK 导入且零 LLM SDK 导入; 领域包 (`identity`, `delegation`, `policy`, `gateway`, `wallet`) 生产代码零 `pgx`, `fabric-gateway` 或 `net/http` 导入
- **AND** `grad/agent` 不导入本仓其他任何 Go 模块, `grad/experiments` 仅调用各模块公开 API, 任一越层或污染导入均导致检查失败

### Requirement: 声明式可扩展根授权模式与通用域权威
框架 SHALL 支持可扩展的根授权模式体系而非硬编码固定业务授权方式. 登记链码 SHALL 维护可注册的 `AuthModeRule` 规则 (约束允许的根签发者类别, 域权威作用域与主体类型) 以及每域通用多作用域 `DomainAuthority` 映射. 框架链下委托引擎 SHALL 提供 `AuthModeRegistry` 允许按 `modeId` 注册模式校验器与 OPA 策略模块, 并内置 `RESOURCE_PREAUTH` (资源方预授权) 与 `DOMAIN_AUTHORITY` (域权威授权) 两种标准模式.

#### Scenario: 内置双模式运行且不改框架主干扩展第三种授权模式

- **WHEN** 部署同时启用内置的 `RESOURCE_PREAUTH` 与 `DOMAIN_AUTHORITY` 模式, 并额外注册一种新授权模式 (如 `SELF_DELEGATION`, 允许任务发起者本人直接签发根授权 `G0` 给其智能体)
- **THEN** 链码依据已注册的 `AuthModeRule` 分别校验三种模式的根签发者资格, 无需修改链码主干逻辑; 链下委托与网关引擎按 `modeId` 路由到对应校验器与策略模块
- **AND** 提交未注册 `modeId` 或与对应规则不匹配的根签发者时, 链上与链下均确定性拒绝

### Requirement: 通用单调收缩约束算子引擎
框架协议核 SHALL 通过通用的 `Constraints` 映射表达委托细粒度约束, 内置 `max` (数值上界不增), `min` (数值下界不减), `in` (有限集合非空子集) 与 `eq` (逐跳相等) 四种确定性单调收缩算子, 并开放 `OperatorRegistry` 供业务或新授权模式注册自定义单调收缩算子. 多跳委托链校验 SHALL 对父子委托的全部约束执行统一单调收缩验证, 拒绝任何维度的权限扩张或缺失父约束键.

#### Scenario: 多跳委托跨不同业务约束统一执行单调收缩

- **WHEN** 业务分别使用 `{amountMinor: max 100000, currency: eq "CNY", productId: in ["P1"]}` 或 `{maxRows: max 500, department: in ["cardiology"]}` 签发多跳子委托, 并配对测试合法收缩与越界扩张 (如子 `max` 大于父 `max`, 子 `in` 引入父集合外元素, 子 `eq` 改值或删除父约束键)
- **THEN** 所有合法收缩链均在零业务硬编码的统一协议校验器中通过
- **AND** 任一维度的扩张, 改值或丢键均被确定性返回 `DELEGATION_EXPANSION` 拒绝

### Requirement: 插件化通用资源网关与多业务零修改验证
框架 `framework/gateway` SHALL 提供业务无关的 `AuthGateway` 中间件与 `ActionHandler` 注册接口, 由框架统一负责挑战签发, 固定高度状态快照装配, 信任链与委托链核验, OPA 基线与业务策略锁后复核, 幂等键协调, 决策审计与未知动作核账; 业务应用仅需注册 `(resource, action)` 对应的执行回调与业务策略规则. 框架测试套件 SHALL 包含独立于采购的极简第二业务 (如跨组织受控文档读取 `doc.read`), 证明零修改框架代码即可承载不同跨域业务.

#### Scenario: 同一框架零修改同时验证采购业务与受控文档读取业务

- **WHEN** 在 `framework/testkit` 中注册一个极简受控文档读取业务 (`doc.read`, 约束文档集合与最大行数), 使用框架提供的身份注册, 委托签发, `AgentWallet.InvokeAction` 与 `AuthGateway` 执行完整跨域访问与祖先撤销拒绝测试
- **THEN** 在不修改 `protocol/`, `chaincode/` 或 `framework/` 任何代码的前提下, 第二业务完整复用跨域身份链, 固定高度视图, 单调约束校验, OPA 锁后复核与审计记录
- **AND** 越出文档集合或祖先撤销后的请求均被框架网关确定性拦截且零业务副作用

### Requirement: 框架内核面向不可信多跳智能体的五大原生安全边界
框架内核 SHALL 针对自主多跳且推理不可信的 AI 智能体威胁模型原生提供五项安全保证: 明确区分 `USER`/`AGENT`/`SERVICE` 主体与人类责任人 (`Principal`) / 执行智能体 (`Actor`) 边界; `AgentWallet` 与 `ExecutionScope` 实现零私钥与零披露盐值暴露及单任务范围收口; 权限强制绑定 `taskSpecDigest` 与单调收缩多跳链并支持原子改派; 写操作强制发送前持久化意图锁并支持停发核账; 资源网关基于固定高度与锁后策略兜底拦截失常智能体越权.

#### Scenario: 模拟失常智能体在无 Prompt 保护下发起越权与重复写操作

- **WHEN** 测试桩模拟被提示词注入的不可信调用方绕过提示词约束, 通过 `AgentWallet` 与 `AuthGateway` 尝试读取私钥/盐值, 冒充人类主体自签根授权, 跨任务复用旧委托, 超出约束上限或超时后改参重复提交写动作
- **THEN** `AgentWallet` 所有返回与错误输出不含私钥字节或原始披露盐值, `ExecutionScope` 阻断跨任务/跨主体调用, 链码与网关拦截非法根签发与约束越界, 发送前意图锁与 `sendRevision` 阻断改参重复提交
- **AND** 同样接口由人类手动操作或确定性程序直接调用时保持一致的认证与授权语义
