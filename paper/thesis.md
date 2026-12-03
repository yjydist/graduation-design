# 基于区块链的智能体跨域认证与委托授权方法研究

> 本文档为毕业设计论文的单文件 Markdown 写作草稿. 正文全部完成后统一复制到学校 `.docx` 模板进行排版. 写作期间保持简体中文与 ASCII 半角标点, 确保文字复制比小于等于 10%.

## 摘要

[TODO: 300-500 字中文摘要, 概括研究背景 (R1), 共同身份信任根与区块链分布式信任锚机制 (R2), 基于 SD-JWT 与固定高度视图的轻量化跨域认证协议 (R3), 策略驱动的逐跳收缩委托授权与动态准入模型 (R4), 以及基于 Hyperledger Fabric 3.1.5 / Go / OPA / MCP 的原型系统与 Exp-1 至 Exp-4 实测结论 (R5).]

**关键词:** 区块链; 智能体; 跨域认证; 委托授权; 可验证凭证; 策略驱动访问控制

## Abstract

[TODO: 英文摘要与中文摘要逐段对应.]

**Keywords:** Blockchain; AI Agents; Cross-Domain Authentication; Delegated Authorization; Verifiable Credentials; Policy-Driven Access Control

---

## 第 1 章 绪论

### 1.1 研究背景与意义

- 多主体与大模型智能体 (`AI Agent`) 跨组织协同采购等场景中的身份异构, 信任边界模糊与授权动态变化问题 (对应 R1, 参考 [S4](references.md)).
- 传统中心化身份联盟与静态宽权限令牌在多级转委托, 上游撤销级联失效及可审计追责方面的不足.
- 结合联盟链分布式信任锚与链下确定性协议工具层隔离 LLM 幻觉/越权风险的工程价值.

### 1.2 国内外研究现状简述

- 跨域身份与去中心化标识研究现状 ([A1, A2, A3](references.md)).
- 轻量化跨域认证与凭证撤销研究现状 ([B1, B2, B3, S1, S5](references.md)).
- 策略驱动访问控制与受限多跳委托研究现状 ([C1, C2, S2, S3, S4](references.md)).
- 现有方案在"三域平等协作 + 统一高度一致视图 + 动态风险环境 + 真实智能体工具隔离"组合场景中的研究缺口.

### 1.3 本文主要研究内容

对照[任务书要求](../毕设要求.md) R1-R5 与五项具体任务展开:

1. **跨域身份信任链机制 (R2 / 任务 1)**: 共同身份信任根 T, 域签发资格认证, 域内身份注册, 双域关联与密钥/管理账户恢复.
2. **轻量化跨域认证协议 (R3 / 任务 2)**: 链下 SD-JWT 按需披露, 挑战持有者绑定 (`KB-JWT`), 固定高度一致视图与单调时钟探针新鲜度界定.
3. **策略驱动细粒度委托授权模型 (R4 / 任务 3)**: 双模式根授权 (`RESOURCE_PREAUTH` / `DOMAIN_AUTHORITY`), 逐跳权限收缩, 祖先失效级联拦截, 锁后 OPA 动态复核与未知订单核账.
4. **原型系统实现与实验验证 (R5 / 任务 4, 5)**: 基于 Hyperledger Fabric 3.1.5 (SmartBFT), Go 六模块架构, OPA 与 MCP 的三域原型系统, 配合 Exp-1 至 Exp-4 验证功能和安全并量化性能.

### 1.4 论文组织结构

- 概述第 2 章至第 6 章的内容安排.

---

## 第 2 章 相关工作与技术基础

### 2.1 跨域身份与去中心化信任模型

- 梳理 [A1] 的 SSI 信任边界分析框架, 明确链上登记不等价于签发者真实可信.
- 对比 [A2] (账号承诺与链上绑定) 与 [A3] (层级签发与委托链), 说明本课题引入共同权威根 T 认证域资格的取舍.

### 2.2 轻量化跨域认证与凭证状态撤销

- 对比 [B1] (zkSNARK 匿名凭证), [B2] (FIDO-AC 会话绑定) 与 [S1] (区块链跨域认证) 在交互轮数, 计算开销和审计需求上的权衡.
- 对比 [B3] (累加器撤销) 与 [S5] (周期发布撤销) 的状态传播延迟与离线边界, 引出本课题基于可信 Peer 固定块高与单调时钟探针的撤销窗口模型.

### 2.3 策略驱动授权与受限多跳委托

- 结合 [C1] (Cedar 策略语言) 与 [S2] (动态跨域 ABAC), 讨论策略输入可信性与求值确定性.
- 结合 [C2] (受限再委托), [S3] (SSI/VC 委托模型) 与 [S4] (AI 智能体可认证委托), 分析智能体身份与委托权限分离及权限逐跳不扩张约束.

### 2.4 关键技术基础

- Hyperledger Fabric 3.1.5 许可通道与 SmartBFT 拜占庭容错排序.
- `did:web`, W3C VC v2.0, RFC 9901 SD-JWT (`KB-JWT`) 与 RFC 8785 JCS 规范化摘要.
- 内嵌 OPA / Rego v1 策略引擎与 PostgreSQL 行锁事务一致性.
- Model Context Protocol (MCP) 与智能体决策层/确定性工具层解耦.

---

## 第 3 章 总体设计与跨域身份信任机制

> 对应需求 R1, R2; 设计依据详见 [docs/DESIGN.md](../docs/DESIGN.md).

### 3.1 三域协同采购场景与系统总体架构

- 采购域 A (`U`, `A₁`, `PA`), 协作服务域 B (`B₁`/`B₂`), 供应商域 C 与外部共同身份信任根 T 的角色分工.
- 两条逻辑证据链分离: 身份证据链 (`T -> IA/IB/IC -> 主体`) 与采购委托链 (`G0 -> G1 -> G2`).
- 六模块工作区的单向依赖与 LLM 决策和确定性工具执行的进程隔离. 采购应用注册业务动作并提供 MCP, 独立 Agent 仅通过 MCP 使用工具.

### 3.2 共同身份信任根与域签发资格认证

- 固定预置根 T 的 `RootRecord` 与本地根 DID 文档摘要校验, 换根须新部署的边界.
- `DomainAuthorityCredential` 结构与 `identityIssuers` 有限权限集合约束 (禁止通配符, 禁止跨域签发与转授资格).
- 域状态 (`PENDING` / `ACTIVE` / `SUSPENDED` / `REVOKED`) 与域认证原子替换语义.

### 3.3 域内身份注册, 双域关联与账户恢复

- 带盐账号承诺 (`account-commitment`) 与应用密钥/Fabric 管理证书双证明注册流程.
- 双域关联 (`IdentityLink`) 的对称审批提案, 有效性与不转移采购权的隔离原则.
- 身份状态机 (`ACTIVE` / `SUSPENDED` / `REVOKED`), 密钥轮换与无旧管理私钥前提下的注册机构核实恢复流程.

### 3.4 威胁模型与安全目标 (SG1-SG6)

- 攻击者能力建模 (含 LLM 幻觉, 目标漂移与提示词注入诱导的越界/重放请求) 与显式信任假设.
- 六项安全目标 SG1-SG6 及其依赖前提矩阵.

---

## 第 4 章 轻量化跨域认证协议与委托授权模型

> 对应需求 R3, R4; 协议字段与执行规格详见 [docs/IMPLEMENTATION.md](../docs/IMPLEMENTATION.md).

### 4.1 链下凭证按需披露与请求持有者绑定

- 完整访问证据包 (`AccessEvidencePackage`) 的七字段序列化契约与 `requestHash` / `chainHash` / `evidenceHash` 复算公式.
- 32 字节规范无填充 base64url 挑战 `nonce` 编码与 `KB-JWT` (`urn:grad:binding`) 单次请求绑定机制.
- 链上仅存摘要, 版本与状态, 链下按需披露与逐跳 mTLS 受控交付的通信开销优化.

### 4.2 固定区块高度一致视图与新鲜度界定

- C 端从自管可信 Peer 接收完整块并在同一 PostgreSQL 事务中应用 VALID 写集与检查点 (`fabric_head` / `fabric_block` / `fabric_version` / `fabric_current`).
- 只读 `REPEATABLE READ` 固定高度装配全部依赖, 消除跨对象状态撕裂.
- 进程内单调时钟专用探针 (`sentMono + deltaState`) 机制与撤销后的有界决策窗口 (`h < r` 与 `h >= r`) 形式化分析.

### 4.3 双模式根授权与逐跳收缩委托链

- 资源方预授权 (`RESOURCE_PREAUTH`, C 签发) 与域权威授权 (`DOMAIN_AUTHORITY`, A 域 PA 签发) 两种 G0 权源的统一验证路径与分支资格校验.
- 子授权五维收缩规则 (资源/动作/供应商有限子集, 任务/模式/受众/币种逐跳相等, 单笔上限不增, `[nbf, exp)` 嵌套包含, 剩余深度递减).
- 祖先暂停/撤销/原子替换 (`ReplaceGrant`) 的 O(1) 级联失效语义.

### 4.4 锁后复核策略求值与未知订单核账

- 网关执行事务加锁顺序 (`challenges -> business_keys -> trusted_contexts -> action inputs -> fabric_head`), 锁后取 `clock_timestamp()` 重算 OPA 输入与有效截止.
- 基于 `client_actions` 意图锁, `sendRevision >= 2` 停发机制与 `reconciliation_outbox` 的未知订单三态核账 (`CREATED` / `NOT_CREATED` / `UNKNOWN`).
- 基于 `decision_evidence` 的固定高度历史审计重放 (`MATCHED` / `INCOMPLETE` / `MISMATCH`).

---

## 第 5 章 原型系统实现与实验评估

> 对应需求 R5; 实验方案与证据索引详见 [experiments/README.md](../experiments/README.md).

### 5.1 原型系统实现

- 六模块 Go 1.27 工作区 (`protocol`, `chaincode`, `framework`, `apps/procurement`, `agent`, `experiments`) 及其单向包依赖约束.
- Fabric 3.1.5 + SmartBFT 四排序节点 + CCaaS `authregistry` 链码部署与交易确认恢复机制 (`Journal`).
- 浏览器工作台 (A/B/C 三域同源 `/api`, 会话/CSRF/mTLS 隔离, 五类可核对证据视图) 与 MCP 工具层接入真实 LLM 智能体.

### 5.2 实验环境与对比基线设计

- 硬件, 容器资源配额 (1 CPU / 512 MiB Peer/Orderer/PG, 0.5 CPU / 192 MiB Chaincode) 与软件版本锁定.
- 对比基线配置定义: `C0` (中心化一致快照), `B0` (Fabric 固定高度视图, 无跨请求验签缓存) 与 `B1` (相同 Fabric 视图, 启用静态验签缓存).
- 指标定义: 端到端与分阶段延迟 (`P50`/`P95`), 链上登记及链下请求字节数, 撤销传播和旧视图窗口, 安全拒绝及业务副作用.

### 5.3 功能与安全回归验证

- [TODO: 填入单元测试, PostgreSQL 集成测试, 隔离 Fabric 实机验收及安全负例矩阵结果 (覆盖 SG1-SG6, 越界金额, 伪造签发者, 祖先撤销, 挑战重放, 锁后风险升级等).]

### 5.4 动态授权与性能评估

- [TODO: 根据 Exp-1 和 Exp-2 证据填写双模式采购, 第二业务及安全目标 SG1-SG6 的验证结果.]
- [TODO: 根据 Exp-3 样本分析暂停, 恢复, 替换, 撤销和风险调整的定案, 以及不同探针期限下的撤销窗口.]
- [TODO: 根据 Exp-4 样本比较 C0/B0/B1 阶段延迟, 链上登记成本, 请求大小及委托深度开销.]

### 5.5 讨论与局限性分析

- 同机 Docker Compose 实验与跨机构物理部署的差异说明.
- 信任假设边界 (T 根安全性, 域内机构诚实性, 累计预算与真实资金支付留作未来工作).

---

## 第 6 章 总结与展望

### 6.1 全文总结

- [TODO: 归纳围绕 R1-R5 完成的理论设计, 协议机制, 原型实现与实测贡献.]

### 6.2 未来工作展望

- 面向隐私保护的零知识凭证/选择性匿名扩展.
- 多任务累计预算约束与跨组织真实结算通道集成.
- 跨广域网真实多机构独立运维环境下的大规模性能调优.

---

## 参考文献

[TODO: 最终排版时按 GB/T 7714-2015 格式从 [references.md](references.md) 生成正式编号参考文献列表.]

## 致谢

[TODO: 致谢指导教师, 同学及家人.]
