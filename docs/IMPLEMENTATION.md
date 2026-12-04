# 系统实现契约

本文整合技术栈与模块边界, 部署与链上登记, 协议编码与测试向量, 证据交付与网关执行, 策略输入与数据约束, REST 接口与响应码以及订单核账. 总体设计, 信任前提与安全目标见 [DESIGN.md](DESIGN.md).

## 1 技术栈与模块边界

C 在同一份授权视图中核对主体密钥, 祖先授权和任务. Fabric 的提交校验码决定登记写集是否有效, C 从自己的可信 Peer 接收完整块并原子生成视图, 将一次访问所需的所有依赖固定到同一高度. [Fabric 区块交付](https://hyperledger-fabric.readthedocs.io/en/latest/peer_event_services.html).

### 1.1 网络与治理

| 决定 | 配置和职责 |
| --- | --- |
| 业务域 | 采购 A, 协作 B, 供应 C 各有一个 Peer 和独立业务 MSP. PA 属于 A, C 独立决定接受订单 |
| 身份权威 | 三域共同预置 T 根. T 认证域及 IA/IB/IC 的签发资格, 用 TMsp 客户端提交提案和读结果 |
| 排序 | 默认 authchannel 通道有四个 SmartBFT 排序身份, 由 A/B/C 及独立运维方分别控制. 区块签名策略要求其中三个 |
| 登记 | 日常登记使用任意两个业务组织的 Peer 背书. 三域共同批准链码定义和初始根, 关键应用通道配置由三域管理员共同治理 |
| 准入 | 节点和客户端各有 MSP 证书, 节点 TLS 材料分离. 链码以 MSPID 和客户端证书 DER 的 SHA-256 核对对象写权限 |
| 时间 | 各 Peer 开启 TimeWindowCheck, 最大提案偏差 w=2 秒. 校时误差假设为 epsilon<=1 秒, 受理资格按 3 秒裕度检验 |
| 读取 | C 使用自行管理的可信 Peer, 保留可重放的完整区块. C 的 PostgreSQL 同事务保存版本和检查点 |
| 新鲜度 | 每在线实例用专用客户端发送探针. 默认间隔 1 秒, 原发送后 5 秒到期, 仅可采用本进程发出且已应用的有效探针 |

四节点 SmartBFT 在协议假设成立时容忍一个拜占庭排序节点. 同机 Compose 部署中, 所有容器和密钥仍由同一宿主及运维控制, 容器停机与恢复只验证节点级故障. 机构级容错需要独立管理和故障域. 提案时间窗口与探针期限分别约束管理受理和在线视图. 记录时钟偏差和原始时间样本. [SmartBFT 配置](https://hyperledger-fabric.readthedocs.io/en/latest/bft_configuration.html).

### 1.2 六模块工作区与组件选型

Go 1.27 工作区按模块隔离协议, 授权框架, 采购应用和 Agent. 架构守卫核对生产代码的导入方向, 禁止协议核, 链码和框架引入采购词汇或工具和模型 SDK. 框架领域包通过端口访问存储与传输适配器.

| Go 模块 | 职责与边界 |
| --- | --- |
| `grad/protocol` | 纯协议核, 提供规范编码, 签名, 凭证, 委托和证据验证. `registry` 子包保持零第三方依赖 |
| `grad/chaincode` | Fabric `authregistry` 链码, 只使用协议登记子包和链码运行时 |
| `grad/framework` | 账本端口, 身份, 委托, OPA 网关, 钱包, Fabric/PostgreSQL/集中式适配器及运维入口 `fwctl` |
| `grad/procurement` | 三域采购领域逻辑, HTTP 和 MCP 服务, 凭据与种子准备, 单域进程 `procurement-node` |
| `grad/agent` | 独立模型客户端, MCP 客户端, 工作进程和助手, 无本仓模块依赖 |
| `grad/experiments` | 统一 `exp` 入口, 采样及离线复算, 使用被测模块的公开 API |

Fabric 3.1.5 用 SmartBFT 排序. PostgreSQL 17.9 保存可信 Peer 交付的有效写集, 一致快照和核账证据. 框架和采购应用各自用一份初始化 SQL. `grad/protocol` 对原始 ES256 签名字节验签, 使用严格 I-JSON 和 RFC 8785 计算规范摘要. OPA 基线策略由框架执掌, 采购扩展从业务回调获得可信金额并核对各跳约束.

工作台由 React, TypeScript 和 Caddy 组成. Caddy 通过 HTTPS 将同源 `/api/*` 及 `/mcp` 转发到本域采购后端. Agent 使用 OpenAI 兼容或 Anthropic 协议进行有界工具调用, 只经 MCP 访问业务接口. [Agent 接入和诊断](AGENT.md).

三域预置根 DID 及文档摘要, T 签发域认证, IA/IB/IC 签发本域凭证. 节点签名, TLS, 管理客户端和 DID 应用密钥分别保管. DID 文档由获准解析器按固定摘要核验. 见[3.1.4 DID文档, 公钥与凭证上下文编码](#314-did文档-公钥与凭证上下文编码).

### 1.3 部署冻结条件

记录创世块和公开 MSP, 四排序身份及控制方, 通道和链码策略, 已提交定义及 sequence, 各组织安装 package ID, 构建和清单摘要, 实例标识, 容器资源及历史保留范围. 一次接受需要原交易的 VALID 校验码和块内位置. 在新实例使用新部署标识, 重新绑定签名向量和夹具. 记录本次部署使用的时钟误差界, 网络控制方和读取期限. 详见[2 部署与链上登记](#2-部署与链上登记).

### 1.4 账本配置与构建约束

| 项目 | arm64 配置 |
| --- | --- |
| Peer 3.1.5 | OCI 索引 digest `sha256:e07c735b6f2d131315f3ae6e582c5aa602143d9d14805bb98be8ebc9d6baa82c` |
| Orderer 3.1.5 | OCI 索引 digest `sha256:dcb4c042237993a6f537b2f54e701e749f8e108f25c0cbe0c6742c205fccc3d5` |
| 链码 baseos 3.1.5 | OCI 索引 digest `sha256:48f66ba5da1dac8276138c80bf09d17fa68c6b729ea3bd2fc182b1898cc3f0c5`, 每 Peer 一份 TLS 链码服务 |
| PostgreSQL 17.9 Alpine | OCI 索引 digest `sha256:c7526c0f6c3f30260a563d7bcf8ad778effac59a44f8ffa86678c35418338609` |
| 资源上限 | 每个 Peer, Orderer 和数据库 1 CPU/512 MiB, 每个链码服务 0.5 CPU/192 MiB |
| Go 与依赖 | Go 1.27 (`mise.toml` 锁定), `CGO_ENABLED=0`, `linux/arm64` 链码构建使用 `-trimpath`. 核心依赖: `go-jose/v4 v4.1.9`, `fabric-chaincode-go/v2 v2.3.0`, `fabric-gateway v1.13.0`, `fabric-protos-go-apiv2 v0.3.7`, `pgx/v5 v5.12.0`, `opa v1.4.0`, `cobra v1.10.2`, `modelcontextprotocol/go-sdk v1.8.0`, `openai-go v1.12.0`, `anthropic-sdk-go v1.84.0`, `testify v1.12.1`, `testcontainers-go/modules/postgres v0.45.0`, `testcontainers-go v0.45.1-0.20261109125418-f31e98d4ee9b`, `renameio/v2 v2.0.2`, `csvutil v1.10.1`, 传递依赖由各模块 `go.mod`/`go.sum` 与根 `go.work.sum` 固定 |
| 链码定义 | `authregistry` 版本 1.0, sequence 1, 固定批准清单摘要和初始化证书. 锁定两组织背书及三域生命周期治理 |
| 排序与视图 | SmartBFT 请求批等待 200 ms. 提交延迟和探针确认间隔以实测为准, Peer 和 C 的视图保留通道完整历史 |

## 2 部署与链上登记

### 2.1 部署与引导

```mermaid
flowchart TB
    T["T 客户端及独立应用根"] -->|"域与签发资格登记"| L["Fabric authchannel 通道"]
    A["A 域服务与 Peer"] --> L
    B["B 域服务与 Peer"] --> L
    C["C 域服务与 Peer"] --> L
    S["A/B/C 与运维的四个 SmartBFT 排序身份"] --> L
    L -->|"C 的可信 Peer 交付完整块"| V["C 的 PostgreSQL 状态与历史视图"]
    V --> C
```

1. A/B/C 分别运行一个 Peer 并加入同一业务通道. MSP 限制通道准入, TLS 保护连接. A/B/C 及独立运维方分别控制四个排序身份, 区块签名取三者. 日常链码背书取 A/B/C 任意两个 Peer, 链码生命周期及关键应用通道政策由三域共同批准. T 以独立 TMsp 客户端提交及查询, 业务域仍是 A/B/C 三个. 后续业务服务端口为 8101/8102/8103, 第二个 C 网关为 8104, T 为 8100. 见[1 技术栈与模块边界](#1-技术栈与模块边界).
2. 三域核对同一公开引导清单. 清单固定通道, T 的 `RootRecord`, 初始化客户端, 可创建任务的主体清单, 资源所有者绑定, 授权模式规则与 `instanceId`. 链码从独立模块 `chaincode/` 编译并以 CCaaS 打包, 源码摘要覆盖链码模块定义, 校验和, 链码源码与共享登记包生产源码. 各组织安装的链码包绑定通道, 清单摘要和初始化证书. 初始化入口核对调用者和完整摘要, 读取未占用的根键, 原子写入根, 引导清单与模式规则. 根 DID 文档随信任材料分发并核对摘要, 固定根变更需要新部署.
3. 实例标识为随机 32 字节的无前缀小写 hex. `deploymentId` 绑定 `channelId`, 创世块头哈希, 链码名, `instanceId` 与 `purpose="deployment"`. 通道已提交定义提供版本, sequence 和策略. 各组织安装 package ID 另随构建和清单摘要锁定. 启动核对信任材料, 实际通道与配置, 链码定义, 根, 任务资格与初始授权模式, 再续读原检查点. 通道配置或链码定义出现未批准的变更时停止在线检查. 见[3.4 部署绑定与管理证明](#34-部署绑定与管理证明).
4. T 核实企业域身份及域 DID, 管理员, 注册机构和 IA/IB/IC 的控制权. 挑战绑定部署, 域, DID, 管理证书绑定, 申请范围和期限, 应用密钥版本与文档摘要, 一次性 nonce 和会话. 域及身份机构各证明应用密钥和管理证书私钥控制权, 管理员和注册机构各证明自己的管理证书私钥. T 消费挑战, 以 T 管理证书提交引导交易, 域初态 PENDING, 只登记域与其身份机构.
5. 首份认证引用已经 CONFIRMED 的引导操作, 并匹配批准的域, 机构, 范围及期限. T 用根应用密钥签 DomainAuthorityCredential, 用根管理证书登记结构字段和摘要. 首份认证将域置为 ACTIVE 并设置当前认证指针. 后续业务认证续发或变更须重新核实双证明, 原子替换认证和指针, 保留 ACTIVE/SUSPENDED, REVOKED 为终态. 原正文先持久化, 原交易 VALID 后复核当前资格和实际期限, 然后投递. 收件人核对签名, 摘要和当前指针并按原 ID 保存.
6. 本域注册机构核对普通主体会话及域内账号承诺. 注册挑战绑定 deploymentId, 域, DID, 管理证书绑定, 应用公钥/版本, 文档摘要和截止时间. 应用密钥作 ES256 JWS, 管理证书私钥签同一挑战的规范字节. 机构核对两份证明后原子消费挑战并受理登记. 签发机构凭当前 T 认证登记本域凭证锚, 链码核对主体归属, 密钥版本和批准范围.
7. C 的服务 DID 持 IC 签发的 supplier-service 凭证. 后续由本域管理员调用 `SetDomainAuthority` 将 PA 登记到采购使用的域权威作用域, C 发布引用固定 T 根的策略包. 服务 DID 及当前域认证通过受控渠道交付 A/B, 按已核验身份和配置核对 HTTPS 端点. 风险环境由 C 的独立观测源写入主库.

### 2.2 登记权限与交易结果

Fabric 为每次调用验证客户端签名. 链码从该 X.509 客户端证书计算 (MSPID, SHA-256(DER)), 用当前登记绑定确定角色. 业务键按类型及 SHA-256(UTF-8(ID)) 定位. 授权模式键为 `mode/{modeId}`, 模式记录由批准清单绑定到当前部署. 逐键读取调用者绑定, 域与当前认证指针, 凭证锚, 任务, 目标授权和祖先. 唯一 ID 或证书绑定在写入前读取, 使并发创建进入 MVCC 校验. expectedRevision 和预期摘要约束业务版本, 保留终态及原摘要.

| 写入 | 调用者与条件 |
| --- | --- |
| 初始化根及资格 | 仅清单指定的客户端, 清单摘要匹配且根键不存在 |
| 域/机构引导与首份认证 | 仅 T, 域从 PENDING 到 ACTIVE, 机构版本及有限范围与域匹配. T 可以按预期 revision 暂停域或恢复仍具资格的域 |
| 普通身份 | 本域当前注册机构, subjectId 和管理证书绑定唯一, 初始版本为 1 |
| 凭证锚 | 本域当前具资格的签发者, 核对凭证类型, 声明名, 主体归属和双方密钥版本. 签发区间满足 `cert.nbf <= credential.nbf` 及 `credential.exp <= cert.exp` |
| 域权威 | 当前域管理员设置或清除指定作用域的本域有效服务 DID, 核对当前域状态与预期 revision |
| 任务 | 调用者必须匹配清单中的域, 主体和管理证书, 并使用已登记的模式, 当前身份与凭证 |
| 根授权 | 根据任务的 `modeId` 读取规则, 核对签发者类型, 资源所有者或域权威等资格及根受托者 |
| 子授权 | 父 grantee 调用, 核对父 ID/摘要, 根, 任务, 模式, 双方凭证/密钥, 期限和剩余深度 |
| 撤销或替换 | issuer, grantee, 根 issuer 或资源方可撤销 (`ACTIVE` 与 `SUSPENDED` 均允许终态撤销, 重复撤销返回 `ALREADY_REVOKED`), REVOKED 为终态, T 没有采购撤销权. 仅原 issuer 可撤旧并建新 ID, 保持父, 根权源, 任务与模式 |
| 公开读取 (`Read`) | 须先经 `cid.New` 校验通道 X.509 客户端身份, 仅允许查询公开前缀 (`bootstrap`, `mode/`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`, `probe/`), 拒绝 `binding/` 等内部键 |
| 探针 | 每实例专用证书, 写入该证书的专用键, 写集与登记键分开 |

完整业务生命周期延续相同角色边界. 域认证的续发, 替换及撤销由 T 控制, 域管理员不能独立改变被认证的角色和范围. 普通身份状态和恢复按第 2.3 节办理, 双域关联由两端注册机构审批同一摘要. 域权威根由任务域当前登记在指定作用域的合资格主体签发给任务创建者. 策略发布由 C 策略管理员签名, 采用递增版本和摘要, 内容寻址签名包先保存并预编译. 采购方和资源方的授权各遵循自己的权源.

有资格要求的管理操作按提案时间 t 检查 `t - (w + epsilon) >= nbf` 且 `t + (w + epsilon) < exp`. 三个 Peer 启用同一时间窗口 w, 校时误差界为 epsilon. 子区间还须结构上包含于上级批准区间内. 已背书交易可以晚于业务期限通过提交校验, 交付和业务定案仍以可信实际时钟重验全部期限与当前资格. 有权调用者可撤销已经到期的记录.

账本登记可共享的结构字段, 原文摘要, 状态和版本. 提案参数, 公开写集及事件同样遵守该披露边界, 链码错误码统一输出规范码字符串 (不带 `D0:` 历史前缀). 凭证正文, 披露盐, 签名委托, 策略正文和报价留在受控链下存储. 服务端核对原签名, 任务摘要, 逐跳约束收缩与可信动作字段. `apps/procurement/seed` 生成并登记三域身份, 域认证, 凭证和域权威, 在 `fixtures.json` 记录登记锚点和公开 DID 文档引用. 私钥和受控出示保存在 `<instance>/private/`. 正常采购在表单确认后根据本次任务签发 G0, G1 和后续委托.

#### 2.2.1 提交确认与恢复

新操作按操作键协调并发. 持久化部署, 调用者, 输入摘要, 原签名提案和 txID 后背书, 首次广播前持久化完整已签交易. T 的挑战消费, 核实记录, 原签名材料和待办操作须在同一本地事务提交. 同键同输入查询原操作, 同键异输入为冲突. 原广播后按原 txID 查询可信 Peer, 需要时重投原已签字节.

初始化已有效提交而部署清单缺失时, 续跑以原批准包及原签名交易为依据. 核对可信 C Peer 的原区块, 校验码及已登记的根后写出清单. 重复初始化的拒绝在验收中检查.

| 原始证据 | 结果 |
| --- | --- |
| 原提案确定性拒绝 | FAILED, 阶段 ENDORSE. 有可核对的原响应时映射具体原因, 其余确定性拒绝为 ENDORSEMENT_REJECTED |
| 广播接收, 超时或 Peer 尚未看到原结果 | PENDING. 保存实际阶段和故障信息 |
| 原交易为 VALID | 核对原签名交易, txID, 通道, 调用者, 链码, 块号/哈希和交易位置后 CONFIRMED |
| 原交易入块无效 | FAILED, 阶段 COMMIT. MVCC_READ_CONFLICT 为 STATE_CHANGED, 其它无法细分的结果为 COMMIT_INVALID |
| 原交易重播 | 记录排序入口拦截或 Peer 的 DUPLICATE_TXID. 只归并与原已签字节相符的最初结果, 无法核对时保持待查 |

新请求在受理前发现版本冲突返回 409 STATE_CHANGED. 已受理请求返回 202 和原 operationId. 查询为 200, 并返回原操作的 PENDING, CONFIRMED 或 FAILED. 原因以原提案响应或原区块校验码为准, 事后模拟没有取证效力. 只有确认 VALID 且交付时资格及期限仍有效才开放材料. 见[6.2 REST 接口](#62-rest-接口)与[4 证据交付与网关执行](#4-证据交付与网关执行).

采购管理入口和 `fwctl invoke` / `operation` 使用 `fabric.Journal` 记录原交易. 宿主将管理后端, 仓储及 CA 读取器注入 `identity.Service`, 运行 `RunRecovery` 消费持久化待定请求. 管理证书指纹匹配宿主持有的签名身份. 请求的规范输入与认证调用者随受理事务保存. 注册双证明在短事务中认领挑战, 在事务外预检和准备原签名提案, 再按认领令牌提交挑战和操作. 普通管理操作返回 202 后由后台推进. 原交易日志以持久化租约串行化原提案与交易字节的写入, 在与 Peer 通信前归还数据库连接. 部署和种子命令续期持久化工作租约, 在 Fabric 调用与本地准备期间释放数据库连接. 进程恢复仍使用同一操作键, 原签名字节与 txID. 已确认结果保留原提交及交付事实, 迟到结果不覆盖终态.

### 2.3 身份状态与管理账户恢复

普通身份包含 U, A₁/B₁, PA 和 C 资源服务; 域 DID 和 IA/IB/IC 的引导身份按 T 管理分支处理. 每个 IdentityRecord 登记后存储状态为 ACTIVE, 其所属域仍为 PENDING 时也不能有效使用. 有效身份要求身份为 ACTIVE 且所属域/当前域认证有效, 身份机构还须符合当前资格与密钥版本.

| 转换 | 普通身份的调用者 | 域 DID/身份机构引导身份的调用者 | 前提 |
| --- | --- | --- | --- |
| ACTIVE -> SUSPENDED | 本人当前管理账户或本域当前注册机构 | T | 版本匹配, 原因非空 |
| ACTIVE/SUSPENDED -> REVOKED | 本人当前管理账户或本域当前注册机构 | T | 版本匹配, 终态不可恢复 |
| SUSPENDED -> ACTIVE | 本域当前注册机构复核后提交 | T 复核后提交 | 所属域和当前认证有效; 机构须同时匹配当前认证 |

同状态的新操作或从 REVOKED 发起任何变更返回 IDENTITY_STATE_CONFLICT. 原操作键的精确重试仍返回原 operationId. 域资格失效期间允许上述有权者暂停/撤销既有身份, 不允许恢复, 普通换钥或普通管理账户恢复. 域 DID/机构的非终态密钥及管理账户恢复由 T 引导接口处理, 不受普通域有效前提阻塞, 但不自动恢复身份或域状态; 新钥仍须重新认证. T 可为已登记且暂停的非终态机构绑定新认证, 该认证不改变其暂停状态, 待资格/密钥匹配后另行恢复身份. T 根不走此入口.

普通管理账户恢复先由当前注册机构重新认证原域内账号, 确认原 accountCommitment 和恢复理由, 不依赖已丢失管理密钥的签名. 恢复挑战是 JCS UTF-8 对象, 必填 purpose="identity-recovery", deploymentId, domainId, subjectId, accountCommitment, oldManagementIdentity, newManagementIdentity, expectedRevision, expectedKeyVersion, newAppKeyId, newAppKeyVersion, newAppPublicKey, newDidDocumentDigest, challengeId, nonce, issuedAt, expiresAt. 管理证书绑定/公钥/文档摘要按[3.1.4 DID文档, 公钥与凭证上下文编码](#314-did文档-公钥与凭证上下文编码)表示; nonce 统一遵守[3.2.1 挑战 nonce 编码](#321-挑战-nonce-编码), 有效期最多 300 秒. 新管理证书绑定须未绑定其它身份, 且与旧地址不同; 新应用密钥不得与旧钥相同, newAppKeyVersion=expectedKeyVersion+1.

新应用密钥以 ES256 JWS 签挑战, 新管理证书私钥以 P-256 ECDSA 签同一 JCS 字节的 SHA-256. 注册机构核对当前 revision/密钥版本, 两份证明, 会话与期限, 并按[第 3.1.4 节](#314-did文档-公钥与凭证上下文编码)核对已保存候选文档的 id, 新 keyId/公钥/用途及摘要. 在同一本地事务中消费挑战, 保存恢复核实记录及待提交管理交易. 链码仅接受本域当前注册机构, 原子更换管理证书绑定, 文档及应用密钥, 增加 revision 和 appKeyVersion, 保留 subjectId/domainId/accountCommitment/原 status; 并发变更使读集校验失败. 结果未知按原 operationId/txID处理, 不再次消费挑战生成另一操作.

成功确认后旧管理证书绑定不再代表该身份, 旧密钥版本的凭证, 关联及委托按访问/关联规则失效, 不改写它们的原始存储状态. SUSPENDED 身份恢复账户后仍是 SUSPENDED, 须另走注册机构恢复状态操作. REVOKED 身份不得通过恢复或再次注册同一 DID 重新启用.

## 3 协议编码与测试向量

标记为示例的签名和部署值须由实际夹具生成.

### 3.1 身份与委托字段

协议使用 UTF-8 JSON 与 Unix 秒, 区间左闭右开. ES256/P-256 用于应用签名. 业务摘要为 SHA-256 小写 hex, Fabric 登记值保存无前缀的 64 位小写 hex. SD-JWT 内部摘要用无填充 base64url. 输入拒绝重复键, 未知信封字段, 非法整数和重复集合项. 整数不得超过 2^53-1, 请求体上限 256 KiB.

RootRecord 固定 rootDid, managementIdentity, didDocumentDigest, appKeyId, appKeyVersion, appPublicKey, 均与本地受信部署清单一致. T 不属于 A/B/C 任一业务域, 不走普通身份的域内注册入口.

IdentityRecord 绑定 deploymentId, subjectId, domainId, kind, managementIdentity (MSPID 与 X.509 证书 DER 指纹), didDocumentDigest, appKeyId, appKeyVersion, appPublicKey, accountCommitment, status, revision. DomainRecord 绑定 deploymentId, domainId, domainDid, administrator, registrar, currentCertificationId, status, revision 以及 `authorities` 作用域到 DID 的映射. `identityIssuers` 是本域已登记身份机构 DID 的有序字符串数组. 每个机构的应用密钥版本, 凭证类型与声明范围由当前域认证给出. 域管理员另行指定各作用域权威. 恢复和轮换保留变更历史.

IdentityRecord.status 为 ACTIVE/SUSPENDED/REVOKED, 初始 ACTIVE, REVOKED 终态. 普通主体包括业务服务, 与域 DID/身份机构引导身份分开管理. [2.3 身份状态与管理账户恢复](#23-身份状态与管理账户恢复)固定调用者权限; 恢复管理账户保留原 status 并增加 appKeyVersion, 不续用旧密钥的凭证和关联. DID 文档及公钥按第 3.1.4 节编码, 不能自行选择另一种序列化后求摘要.

域状态初始 PENDING, T 登记首份认证后转 ACTIVE. ACTIVE/SUSPENDED 的转换和 REVOKED 终态见[2.2 登记权限与交易结果](#22-登记权限与交易结果). 域有效要求 status=ACTIVE, 当前认证有效且 T 签名和正文绑定均通过, 不能只看域记录的 status.

账号承诺为 `SHA256(JCS({purpose,domainId,localAccountId,salt}))`, purpose 固定为 account-commitment, 盐至少 128 位. 原账号和盐只在域内保存.

#### 3.1.1 双域关联

用于记录两个域认可的账户对应关系. 两端必须是不同域的已登记 USER 主体. 双方应用密钥对同一规范化提案签名.

| 字段 | 约束 |
| --- | --- |
| id, deploymentId | 新关联 ID 与当前部署, ID 不复用 |
| sourceSubject, targetSubject | 按 UTF-16 字典序固定端点, 前者严格小于后者 |
| sourceDomain, targetDomain | 与两端主体的登记域对应 |
| sourceKeyId, targetKeyId, sourceKeyVersion, targetKeyVersion | 对应两端已登记的应用密钥及其版本 |
| sourceAccountCommitment, targetAccountCommitment | 与两端 IdentityRecord 的账号承诺一致 |
| proposedAt, expiresAt | 提案和有效性区间的 UTC 秒, proposedAt < expiresAt |

`proposalDigest` 是提案 JCS 字节的 SHA-256. 源端注册机构提交后, 链上记录 `PENDING` 及提案摘要, 保留两端域, 主体, 密钥版本, 账号承诺和期限. 目标端注册机构在期限内批准相同摘要, 合约核对两端当前状态和版本后记为 `ACTIVE`, 同时原子更新主体对索引. 每个主体对同一时点最多一条有效关联. 到期, 撤销或端点换钥后, 可用新提案和新 ID 重新批准.

链上记录含 `approvedBy`, `approvedAt`, `revokedBy`, `revokedAt`, `reason`, `status`, `revision` 及 `effectiveActive`. 任一端管理账户或任一所属域注册机构可以终态撤销. 查询使用固定高度的状态和验证时点, 仅在关联 ACTIVE, 两域和身份当前有效, 密钥版本及账号承诺匹配且 `proposedAt <= now < expiresAt` 时判为有效. 网关按原主体校验凭证与委托, 普通访问无需携带关联.
#### 3.1.2 域认证与身份凭证

DomainAuthorityCredential 是 T 签发的完整可见 VC, 用 ES256 compact JWS 封装, 不使用 SD-JWT 披露或 KB. 必填字段及其约束如下:

| 字段 | 约束 |
| --- | --- |
| @context, type | VC v2 上下文及固定企业扩展上下文, 含 VerifiableCredential 和 DomainAuthorityCredential |
| id, deploymentId | 新认证 URI 和当前部署, ID 永不复用 |
| issuer, issuerKeyVersion | 必须等于 RootRecord.rootDid 及其固定 appKeyVersion |
| credentialSubject.id, credentialSubject.domainId | 企业域 DID 及域标识, 对应 DomainRecord.domainDid/domainId |
| credentialSubject.identityIssuers | ID 列表与 DomainRecord.identityIssuers 逐项一致, 非空, 按 id 升序, 每项 id 必须属本域, 密钥版本须匹配 IdentityRecord |
| validFrom, validUntil / nbf, exp | UTC 秒精度日期与 NumericDate 对齐, nbf < exp |
| credentialStatus | {id,type:"RegistryDomainCertificationStatus"}, id 等于认证 id, 结合 deploymentId 定位状态 |

顶层 iss/sub 分别等于 issuer/credentialSubject.id. identityIssuers 中 credentialTypes 和 claimNames 为非空, 去重的字典序有限集合, 禁止通配符, 每集合至多 64 项, 每域至多 8 个身份机构. 各域各一个 IA/IB/IC, 业务类型仅 EnterpriseIdentityCredential (通用 VerifiableCredential 基础类型不计入业务范围), claimNames 为 domain/role 及夹具预先配置的合成属性. 资格不允许转授, 不存在 parentEndorsementId 或 remainingHops. T 不作为 EnterpriseIdentityCredential 签发者.

DomainCertificationRecord 保存 deploymentId, certificationId, domainId, issuerKeyVersion, digest, nbf, exp, status, revision 及与正文一致的 `identityIssuers` 权限条目. 域 DID 与管理员, 注册机构绑定保存在 DomainRecord. digest=SHA256(ASCII(compactJws)), 锚定 T 签名的原始 compact 字节. 初始状态 ACTIVE, 撤销或替换转为不可恢复的 REVOKED, 到期按 nbf <= now < exp 判断. 域的 currentCertificationId 必须指向本认证. 新认证通过 expectedRevision 和 expectedCertificationId 原子替换, 首份认证的预期指针为空字符串.

下表定义各域身份机构签发的 EnterpriseIdentityCredential:

| 字段 | 约束 |
| --- | --- |
| @context, type | VC v2 上下文及固定企业扩展上下文; 含 VerifiableCredential 和 EnterpriseIdentityCredential |
| id, issuer, credentialSubject.id | 凭证 URI, 可信签发者, 登记主体; 始终可见 |
| credentialSubject.domain, role | 本场景必需披露; domain 与登记主体一致 |
| appKeyVersion, deploymentId | 扩展字段, 必须与注册状态和当前部署一致 |
| validFrom, validUntil / nbf, exp | 日期与 NumericDate 一致 |
| credentialStatus | 项目 RegistryCredentialStatus 类型, 凭证 ID 及部署索引 |
| cnf.jwk | 持有者应用公钥, 指纹与登记版本一致 |
| _sd_alg, _sd, Disclosures | SHA-256; 不可重复或出现未被签名摘要引用的披露 |

域认证实例: T 分别签发 urn:grad:domain-certification:A, urn:grad:domain-certification:B, urn:grad:domain-certification:C, 绑定各域和 IA/IB/IC 的版本 1 资格. T 对 IB 的认证只证明 IB 有资格为 B 域作证, B₁的归属由 IB 的下一份身份凭证证明.

业务实例: IB 为 B₁签发 `urn:grad:credential:B1`, 域 B, 角色 `broker-agent`, 公钥版本 1, 期限覆盖 G2; 其余测试属性按需要隐藏. U 的角色为 `procurement-owner`, A₁为 `procurement-agent`. PA 使用 IA 签发的 `urn:grad:credential:PA`, 域 A, 角色 `procurement-authority`, 类型 SERVICE; 角色与 域的对应 `authorities` 作用域当前登记必须同时匹配. C 资源服务使用 IC 签发的 urn:grad:credential:C, 域 C, 角色 supplier-service, 类型 SERVICE. 祖先凭证引用进入授权签名, 属性更新需重签相关路径. T 的域认证不替代 PA 采购业务资格或 C 的资源所有权.

凭证载荷直接以 VC 为顶层 JSON, issuer 为 DID 字符串, credentialSubject 是单对象. 顶层 iss/sub 分别等于 issuer/credentialSubject.id, nbf/exp 与 UTC 秒精度 validFrom/validUntil 对齐. 顶层另含 appKeyVersion, deploymentId, cnf.jwk, _sd_alg="sha-256". credentialStatus 固定为 {id,type:"RegistryCredentialStatus"}, id 与凭证 id 相同, 结合 deploymentId 定位登记. domain 和 role 是 credentialSubject 内两个独立的带盐披露, _sd 在该对象内, 签发前按摘要字典序排序. 其它合成属性按同层单独披露. 夹具按属性名排序选取披露, 以原始 ASCII 字节参与 sd_hash. 域名和角色均取自核验后的出示. C 端策略包只能引用与本地预置清单及 RootRecord 一致的 T 根, 见[5.1 OPA 输入与策略包](#51-opa-输入与策略包).

凭证锚定摘要只覆盖 issuer-signed compact JWT, **不包括**可变披露集合及每次变化的 KB-JWT, 否则一次新出示会错误地要求重新登记凭证.

#### 3.1.3 委托与任务

| 字段组 | 具体字段与校验 |
| --- | --- |
| 标识 | `id`, `deploymentId`. ID 不复用 |
| 链关系 | `parentId`, `parentDigest` 仅 G0 为 null, `rootId` 固定为当前根 ID |
| 任务与模式 | `taskId`, `taskSpecDigest`, `authorizationMode`, `principalDomain`, `resourceId` 逐跳相等并匹配当前锚点 |
| 主体 | `issuer`, `grantee`, `issuerKeyVersion`, `granteeKeyVersion`, `issuerCredentialId`, `granteeCredentialId` 均与当前登记匹配 |
| 基础权限 | `resources`, `actions`, `audiences` 为最多 32 项的非空规范集合, 子委托使用其子集 |
| 约束 | `constraints` 为字段名到 `{op,value}` 的映射, 子委托保留父键和算子, 可增加约束 |
| 时间和深度 | `nbf`, `exp` 落在父区间内, `remainingDepth` 非负且逐跳减少 |
| 状态 | 从同一固定高度的登记读取, 签名载荷不带可变状态 |

`mode/{modeId}` 对应批准清单中的 `AuthModeRule`. `issuerRule` 支持 `RESOURCE_OWNER`, `DOMAIN_AUTHORITY`, `TASK_CREATOR` 与 `REGISTERED_ISSUER`. 规则声明允许的签发者类型及是否需要与任务主体同域. 域权威规则按 `requiredAuthorityScope` 查询任务域当前的 `authorities`. 已登记签发者规则通过 `issuerSubject` 固定签发者. 任务创建者规则要求根签发者为任务创建者, 受托者为同域的另一个智能体, 其余模式根授权给任务创建者. 授权模式不在转委托或改派时切换.

`taskSpec` 的必填字段是 `resources`, `actions`, `description`, `constraints`. 动作与资源为有序非空集合. 任务锚保存其 JCS 摘要, 委托与证据出示均绑定该摘要. 变更已批准任务的规格或模式需要建立新任务与根授权.

| 算子 | 值与单调收缩条件 |
| --- | --- |
| `max` | 安全整数, 子上界不大于父上界 |
| `min` | 安全整数, 子下界不小于父下界 |
| `in` | 非空无重复字符串集合, 子值为父值的非空子集 |
| `eq` | 规范 JSON 值, JCS 字节逐字相等 |

`OperatorRegistry` 可注册自定义验证, 收缩与匹配逻辑. 父键缺失, 算子替换或越界均拒绝整条委托路径. 应用将实际动作的可信字段提交给约束求值, 例如采购订单总额取自持久化报价. 第 3.3 节给出任务和请求摘要向量.

#### 3.1.4 DID文档, 公钥与凭证上下文编码

| 字段或材料 | 固定编码 |
| --- | --- |
| didDocumentDigest | 对完整 DID JSON 文档严格解析, 拒绝重复键和非 I-JSON 值, 取 SHA256(JCS(document) 的 UTF-8 字节), 输出无前缀 64 位小写 hex; 链码登记同一 hex. HTTP 空白, 属性顺序及传输头不参与摘要, 数组顺序保留, 不做 JSON-LD 展开或 Unicode 归一化 |
| appPublicKey | P-256 非压缩点, 按单字节 0x04, X, Y 顺序连接为 65 字节, X/Y 各 32 字节大端并保留前导零. JSON 及链码值使用无前缀的 130 位小写 hex. 拒绝压缩点, 错误长度, 无穷点和非曲线上点 |
| managementIdentity | JSON 对象包含 mspId 与 certificateSha256. 指纹对 X.509 证书原始 DER 字节求 SHA-256, 输出无前缀的 64 位小写 hex. 恢复挑战的 oldManagementIdentity/newManagementIdentity 使用同一编码 |
| publicKeyJwk, cnf.jwk | 协议公钥对象恰含 kty="EC", crv="P-256", x, y; 坐标各取上述 32 字节的无填充 base64url, 不含私钥 d. 解码坐标须与 appPublicKey 相同 |
| 公钥指纹 | 按 RFC 7638 对 crv/kty/x/y 四字段的规范 JSON UTF-8 求 SHA-256, 用无填充 base64url 表示, 不对整个 DID 文档求指纹 |
| appKeyId 与版本 | appKeyId 为以 subjectId 加片段组成的绝对 DID URL, 对应 verificationMethod.id, controller 等于 subjectId. 每次换钥/恢复使用新 appKeyId, appKeyVersion 从 1 递增, 旧 keyId 不复用; 方法必须具有所需 authentication/assertionMethod 用途 |

DID 主机提供 application/did+json, 其受控 HTTPS/mTLS 传输适配与本地 CA 位于 `framework/transport/didweb`, 协议核仅依赖纯抽象 `DIDResolver` 接口与并发安全深拷贝的 `ArchivedDIDResolver`. T 预置副本与在线解析文档采用同一摘要规则, 每个副本按摘要保存. 验证只取登记 keyId 对应的 JsonWebKey/publicKeyJwk, 拒绝悬空或重复的 `authentication`/`assertionMethod` 引用, 不跟随任意外部密钥引用. 验签始终使用收到的原始 JWS 字节; DID 文档使用 JCS 不改变域认证, 凭证和委托以原始 compact 字节锚定的规则. [JCS](https://www.rfc-editor.org/rfc/rfc8785.html), [JWK 指纹](https://www.rfc-editor.org/rfc/rfc7638.html).

两种凭证的 @context 精确取下列数组, 次序固定. 第二项是项目的内联扩展上下文, @vocab 为自定义类型和属性提供固定命名空间, 包括部署预配置的合成属性; 该命名空间是标识符, 不作为请求时下载入口. 封装字段与业务声明的区分仍由本协议 schema 决定, 不由 @vocab 推导签发权限. type 中的业务类型与 credentialTypes 逐字比较, 不接受语义别名替换.

```json
[
  "https://www.w3.org/ns/credentials/v2",
  {"@vocab": "https://grad-auth.example.test/vocab#"}
]
```

签发者和验证端内置上述数组, 对不相等的上下文返回 INVALID_SCHEMA. 基础 VC v2 上下文的本地副本随部署依赖清单固定摘要; 若工具需要 JSON-LD 处理, 仅从该副本解析, 不在线下载上下文. 签名和业务摘要仍按原始 JWS/JCS 规则处理. [VC v2 上下文](https://www.w3.org/TR/vc-data-model-2.0/#contexts).

以下仅为公钥转换和 DID 文档摘要的编码向量, 不用作部署身份或私钥. 对完整 JSON 文档计算上述 didDocumentDigest, 应为 `e08e529fe445c3506b707a790adc556b93148015621303fb48a7ccd7f1b3e8e8`. 公钥指纹应为 `xx0BcA-wMohw8atYDJOe6peGModklG2wRHBlXHMvl0M`, appPublicKey 应为 `046b17d1f2e12c4247f8bce6e563a440f277037d812deb33a0f4a13945d898c2964fe342e2fe1a7f9b8ee7eb4a7c0f9e162bce33576b315ececbb6406837bf51f5`.

```json
{
  "id": "did:web:example.test:subjects:vector",
  "verificationMethod": [{
    "id": "did:web:example.test:subjects:vector#key-1",
    "type": "JsonWebKey",
    "controller": "did:web:example.test:subjects:vector",
    "publicKeyJwk": {
      "kty": "EC",
      "crv": "P-256",
      "x": "axfR8uEsQkf4vOblY6RA8ncDfYEt6zOg9KE5RdiYwpY",
      "y": "T-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU"
    }
  }],
  "authentication": ["did:web:example.test:subjects:vector#key-1"],
  "assertionMethod": ["did:web:example.test:subjects:vector#key-1"]
}
```

### 3.2 证据包与摘要

访问证据包结构确定为 `request`, `taskSpec`, `challengeId`, `leafPresentation`, `ancestorCredentials`, `grants`, `trustPaths`. `leafPresentation` 为含 KB-JWT 的完整 SD-JWT 出示; `ancestorCredentials` 为不含当前 KB 的签名身份凭证及必要披露; `grants` 按根至叶子排序; `trustPaths` 按 `issuer` ID 排序, 每项包含一份域认证原始 JWS.

U 使用 RP 根直接访问时, 委托材料仅携带 G0, 仍须包含 IA 签发的 U 凭证及 IC 签发的 C 服务凭证, 身份资格分别追溯到 T 的 A/C 域认证. 原始 compact 的登记摘要是 H(A(compact)), 交付包摘要是 H(J(package)), 编码函数见下文.

**序列化契约.** 字段均为必填. leafPresentation 是字符串. ancestorCredentials 为按 credentialId 升序的 `{credentialId,presentation}` 数组, presentation 是保留末尾波浪号的 SD-JWT 字符串. grants 为原始 compact JWS 字符串数组. trustPaths 的每项为 `{issuer,domainCertification}`, domainCertification 是 T 签发的当前域认证原始 compact JWS 字符串. issuer 为 IA/IB/IC 的 DID, 必须出现在该认证的 identityIssuers 中且属于凭证主体域. 每项固定一个 T 到域机构的资格证明, 不能用空路径, 域间背书或 T 直接签普通身份替代. 每个被引用凭证须恰有一份, 每个身份签发者须恰有一项, 拒绝额外或重复项. 同一域多个签发者可各带相同认证字节, 解析及状态查询按 certificationId 去重. 两处引用同一凭证只传一份. 核对数组标签与已验签正文, 区分证据缺失与链上对象不存在.

定义 H(b) 为输入字节的 SHA-256 小写 hex, J(x) 为 JCS 的 UTF-8 字节, A(s) 为 ASCII 字节. 下列对象键名和数组顺序用于两端复算. leafPrefix 包含紧邻 KB 的最后一个 `~`, 不包含 KB. 保留收到的披露顺序.

```text
requestHash = H(J(request))
chainHash = H(J([H(A(g)) for g in grants]))
anc = [{credentialId: a.credentialId, digest: H(A(a.presentation))} for a in ancestorCredentials]
paths = [{issuer: p.issuer, domainCertification: H(A(p.domainCertification))} for p in trustPaths]
evidenceHash = H(J({leaf: H(A(leafPrefix)), ancestors: anc, taskSpec: H(J(taskSpec)), trustPaths: paths}))
```

挑战和 KB 的时间均取 Unix 秒. 要求 `issuedAt - epsilon <= iat <= now + epsilon`, `iat < expiresAt` 且最终定案时 `now < expiresAt`. 盐与账号承诺使用独立的随机源输出. 每个属性的披露摘要为 base64url(SHA256(ASCII(D))), D 为原始无填充 base64url 披露串.

KB 的受保护头为 `{alg:"ES256",typ:"kb+jwt",kid:叶子当前认证密钥ID}`. 载荷必含 aud, nonce, iat, sd_hash, 另用唯一扩展键 `urn:grad:binding` 存放 `{challengeId,requestHash,chainHash,evidenceHash}`. aud 是单个受众字符串. sd_hash 以 leafPrefix 计算并用无填充 base64url 表示. 域认证 JWS 的 typ 固定为 vc+jwt, 授权为 grad-delegation+jwt, 域内身份凭证为 vc+sd-jwt, 三者受保护头均含 alg="ES256" 和 kid. 域认证以预置 T 根的 assertionMethod 验证, 委托和域内身份凭证按各自签发者 assertionMethod 验证, KB 按叶子 authentication 验证. [RFC 9901](https://www.rfc-editor.org/rfc/rfc9901.html), [VC JOSE/COSE](https://www.w3.org/TR/vc-jose-cose/).

#### 3.2.1 挑战 nonce 编码

访问挑战, 注册, 域认证, 双域关联及管理账户恢复的挑战 nonce 统一由对应服务生成 32 字节密码学安全随机数, 使用 RFC 4648 base64url 无填充编码, JSON 类型为字符串. 规范形式恰为 43 个 ASCII 字符, 字符集为 A-Z, a-z, 0-9, 下划线和连字符. 严格解码必须得到 32 字节, 按同一规则重编码后须与原字符串逐字相等. 拒绝 `=` 填充, `+`/`/`, 空白, hex 表示, 错误类型/长度以及非零尾部填充位, 不自动修正后接受. Fabric 提案 nonce 由客户端 SDK 生成并与序列化调用者身份一起绑定 txID. 它与挑战 nonce 分开.

客户端校验挑战响应中的规范编码后, 将 nonce 字符串原样写入 KB 的 nonce claim 或相应管理证明, 不把解码结果再次编码后替换原值. 服务端保存生成的规范字符串, 校验 KB 的字段类型及编码后按 ASCII 字符串逐字比较当前 challengeId 绑定的 nonce. 格式不合法返回 400 INVALID_SCHEMA; 格式合法但值不符返回 401 CHALLENGE_MISMATCH. 两者均不消费挑战, 不形成终态决策或业务效果. 管理证明的编码错误按 schema 拒绝, 编码正确但绑定不符沿用相应注册/关联/恢复证明错误码. [base64url](https://www.rfc-editor.org/rfc/rfc4648.html#section-5), [KB nonce 字符串](https://www.rfc-editor.org/rfc/rfc9901.html#section-4.3).

下列为编码测试向量, nonceRawHex 仅描述测试输入, 不进入挑战响应或访问证据包. 生产挑战不得使用这组固定字节. 对 00 至 1f 的连续 32 字节无填充 base64url 编码, 结果如下:

```json
{
  "nonceRawHex": "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f",
  "nonce": "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
}
```

该 nonce 长度为 43. 追加 `=` 必须拒绝; 将末字符 `8` 改成 `9` 虽可能被宽松解码器还原成相同 32 字节, 也必须因重编码不相等而拒绝. 请求与任务规格的摘要不包含 nonce.

### 3.3 请求与可复算向量

请求信封绑定部署, 执行主体, 责任域, 授权模式, 任务, 受众, 资源, 动作与幂等键. `payload` 为动作输入的 JSON 对象, 完整参与摘要. 具体字段由动作处理器定义. 资源使用规范 URI, 例如 `urn:grad:resource:records:documents`. 服务端以已注册的资源和动作对路由执行.

任务规格向量如下.

```json
{
  "resources": [
    "urn:grad:resource:records:archive",
    "urn:grad:resource:records:documents"
  ],
  "actions": [
    "doc.archive",
    "doc.read"
  ],
  "description": "Read or archive the specification",
  "constraints": {
    "documentId": {
      "op": "in",
      "value": [
        "spec"
      ]
    }
  }
}
```

`taskSpecDigest` 为 `902ee0ced7822861d1546e98652ebe621b9f669eb82d3678bb5f9ad6fddec234`.

受控文档读取请求向量如下. 全零 `deploymentId` 仅用于编码核对. 实际访问需绑定当前部署.

```json
{
  "deploymentId": "0000000000000000000000000000000000000000000000000000000000000000",
  "actor": "did:web:broker.example.test:agents:b1",
  "principalDomain": "A",
  "authorizationMode": "RESOURCE_PREAUTH",
  "taskId": "urn:grad:task:records-001",
  "audience": "https://records.example.test",
  "resource": "urn:grad:resource:records:documents",
  "action": "doc.read",
  "idempotencyKey": "records-001",
  "payload": {
    "documentId": "spec",
    "maxRows": 100
  }
}
```

`requestHash` 为 `92d35b59ae8e28051ff54174dddd4e54e73bd1bb6380d22822b36df909b9ea78`. 两项摘要均为对应完整 JSON 对象的 JCS UTF-8 字节的 SHA-256 小写 hex.

业务幂等摘要等于 `requestHash`. 挑战, nonce, KB-JWT 和证据包在请求摘要之外. 重试沿用原业务字段, 使用新挑战与当前有效证据. 同一部署下以 actor, taskId, action 与 idempotencyKey 协调幂等. 同键异摘要冲突, 未执行的终态拒绝不占用空闲业务键.

### 3.4 部署绑定与管理证明

`deploymentId = SHA256(JCS({channelId,genesisHash,instanceId,purpose,registryName}))`, purpose 固定为 deployment. genesisHash 是 Fabric 创世块头的哈希, instanceId 是随机 32 字节, 两者均用无前缀小写 hex. 区块头哈希按 Fabric 对 (number, previousHash, dataHash) 的 ASN.1 DER 序列编码后求 SHA-256, number 为整数, 其余字段为 OCTET STRING. 正常重启沿用 instanceId, 干净重建生成新值. 已提交的链码定义及各组织安装标识在独立信任清单核对.

注册挑战 purpose 固定为 identity-registration, 绑定本部署, 所属域, DID, 本域账号承诺, 管理证书绑定, 应用密钥 ID/公钥/版本, 文档摘要, challengeId, nonce, issuedAt, expiresAt 及服务端会话. 引导, 双域关联与恢复使用各自的 purpose 和字段. 注册, 恢复及需要双证明的引导主体提交如下两份证明.

1. 管理证明使用该绑定对应的 Fabric 客户端证书私钥 P-256 ECDSA, 签署 SHA-256(JCS(challenge)). 签名编码为 ASN.1 DER ECDSA-Sig-Value 的无填充 base64url. 核对证书 DER 指纹, 所属 MSP, 客户端角色, 证书有效性及撤销状态.
2. DID 应用证明使用 ES256 compact JWS, 受保护头含 alg, kid 和 typ=grad-management-proof+jwt, 载荷为同一份 JCS(challenge) UTF-8 字节. 服务端检查 kid, 用途和文档公钥, 核对与管理证明绑定完全相同的会话, challengeId 和部署. 任一证明或期限失败均不消费挑战. 见[2 部署与链上登记](#2-部署与链上登记).

下列固定向量的证书是独立生成的测试公钥材料. 用 deployment 对象复算 deploymentId, 用 challenge 对象复算 challengeSha256. 管理签名直接验证 challengeSha256, 应用签名验证 `appJwsProtected + "." + BASE64URL(JCS(challenge))`, 签名为 64 字节 r||s. 两份证明均应验证成功, 修改 nonce 或 deploymentId 后均失败. 向量覆盖编码和密钥控制权验证, 本地集成夹具另验证真实 MSP 管理交易与登记约束. 真实 DID 解析, 域认证 JWS 和 SD-JWT 出示由业务场景验证.

```json
{
  "appJwsProtected": "eyJhbGciOiJFUzI1NiIsImtpZCI6ImRpZDp3ZWI6ZXhhbXBsZS50ZXN0OnZlY3RvciNrZXktMSIsInR5cCI6ImdyYWQtbWFuYWdlbWVudC1wcm9vZitqd3QifQ",
  "appJwsSignature": "2LYaffMKE64NCpnUxIYVB00_70QyslIaqjBMjPcqwRWWscw13tnxbAVTLfNAqCKQSD_FL7wk1B1H7N5JR-LNJA",
  "challenge": {
    "accountCommitment": "4444444444444444444444444444444444444444444444444444444444444444",
    "appKeyId": "did:web:example.test:vector#key-1",
    "appKeyVersion": 1,
    "appPublicKey": "040e91c7239c2640d7d28a3e39d4583fa63c0bc0a5df64a4fe672e573045ca78965df65c3b550dba221a22733bb8e0bd6d7e68833575e7a5ae138046543140ad55",
    "challengeId": "registration-vector",
    "deploymentId": "d3e5d04291347d3ce747a4024c6d466379c1451a867e7fe890a5f28568d11a5d",
    "didDocumentDigest": "3333333333333333333333333333333333333333333333333333333333333333",
    "domainId": "A",
    "expiresAt": 1794270060,
    "issuedAt": 1794270000,
    "managementIdentity": {
      "mspId": "AMsp",
      "certificateSha256": "c9e005f9ca9cd1c111927c213f7448a3817ebbb1deaf6d055a8f15e714d6ae56"
    },
    "nonce": "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8",
    "purpose": "identity-registration",
    "subjectId": "did:web:example.test:vector"
  },
  "challengeSha256": "9e73d8720434f7ffa0763e30185ee2d502f62fc43f1b2244cccc3d0c2b24c5a1",
  "deployment": {
    "channelId": "authchannel",
    "genesisHash": "1111111111111111111111111111111111111111111111111111111111111111",
    "instanceId": "2222222222222222222222222222222222222222222222222222222222222222",
    "purpose": "deployment",
    "registryName": "authregistry"
  },
  "deploymentId": "d3e5d04291347d3ce747a4024c6d466379c1451a867e7fe890a5f28568d11a5d",
  "managementCertificateDer": "MIIBVjCB_aADAgECAgEBMAoGCCqGSM49BAMCMCsxDzANBgNVBAsTBmNsaWVudDEYMBYGA1UEAxMPcHJvdG9jb2wgdmVjdG9yMB4XDTI2MTEwOTIzMjAwMFoXDTI2MTExMDAxMjAwMFowKzEPMA0GA1UECxMGY2xpZW50MRgwFgYDVQQDEw9wcm90b2NvbCB2ZWN0b3IwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAATW0zre-hlbB6fDbaCQhTuM_YzRxoi1ikHe3Wk9HHhN74SquhbuGV1-P3gkX1WKXcsJoWarS5Xt7VUMEkWT0bymoxIwEDAOBgNVHQ8BAf8EBAMCB4AwCgYIKoZIzj0EAwIDSAAwRQIhAP0vtyBt2PlbhA6tNAnbw1VRi0_IIH87IdCUK3usbVtZAiBtNXQjtuq4x4J_cQpZbXkLRsUG1T3Mp3xSba4fDnshFQ",
  "managementSignatureDer": "MEUCIEcZm1d3Z4K5z9fHepa7j-2z8UUPlXiTPEGTKFi_R4pDAiEAoftb2cyAbnNFStb_tblPBPAvaUxNK4dl1hpjn_xtJpQ"
}
```

## 4 证据交付与网关执行

### 4.1 签名材料的逐跳交付

```mermaid
sequenceDiagram
    participant T as T 认证服务
    participant I as IA/IB/IC
    participant R as C 或 PA
    participant U as U 钱包
    participant A as A₁钱包
    participant B as B₁钱包
    T->>I: 已确认的本域认证及签发资格
    I->>R: 本域身份凭证及 T 域认证
    R->>U: G0, taskSpec, 根服务凭证及 T 域认证
    U->>A: G0/G1, taskSpec, 上游最小身份出示
    A->>B: G0/G1/G2, taskSpec, 上游出示及 T 签发的各域认证
    B->>B: 补本人 VC, 核对当前登记和私钥, 准备询价
```

每跳先从受托者钱包经授权 mTLS 接口取得最小身份出示, 验证资格和父链, 用 issuer 的应用密钥签 JWS, 再由其 Fabric 管理证书提交登记. 签名前固定任务和批准范围. 发送方持久化原始签名字节与发件箱, 原交易 VALID 且实际交付时资格和期限仍有效才开放投递. 接收方在新鲜一致视图核对登记/摘要和实际收件人, 域内事务原子写材料与回执. 按 (部署,recipient,grantId) 去重, 相同包重复确认, 同键异包拒绝. 缺材料时按原摘要恢复. RP 带 IC 签发的 C 服务最小出示, BM 带 IA 签发的 PA 最小出示, 两者均带对应 T 域认证. 各受托者先从本域机构取得本人 VC 和域认证, 交付链按身份签发者去重装配 trustPaths. 两种模式均由 B₁自己保管私钥. T 的认证服务不在逐次请求路径上.

对于接入 LLM 的智能体 (`A₁`, `B₁`/`B₂`), 上述登记, 验签, 摘要计算, 凭证封装与 `client_actions` 意图锁均封装为受控的确定性本地协议工具 (`inspect_wallet`, `delegate_grant`, `request_quote`, `create_order`, `reconcile_order` 等). LLM 仅根据 `taskSpec`, 收到的委托上限, 报价与网关错误码决定业务意图参数并触发工具调用; 工具层负责强制校验参数结构, 执行密码学签名和发件/意图锁, 防止模型越过密钥隔离或篡改协议字节.

`delegate_grant` 与 `replace_grant` 将非正额度作为 `INVALID_SCHEMA` 拒绝, `inspect_wallet` 读取意图仓储失败时报告 `STATE_UNAVAILABLE`. 在线改派在提交前持久化原签名和请求摘要. 改派提交后缺失可验证的签发域认证材料时返回 `MATERIAL_NOT_SYNCED`. 相同参数的重试继续查询原交易并用原签名向新受托者交付, 同一替换 ID 下不同申请返回 `IDEMPOTENCY_CONFLICT`.

### 4.2 固定高度的读取器

在线读取返回部署, 区块号/哈希, 登记依赖和探针原期限. 可用结果表示登记事实在该进程的期限内可用. 应用签名, DID 文档, 策略及采购准入仍按后续校验. 历史模式按显式高度返回块末尾事实, 与在线就绪和探针期限分离. 授权网关 (`framework/gateway`) 通过存储端口和事务访问决策事实, 通过 `ledger.StateSource` / `ledger.HistoricalStateSource` 读取当前或历史视图. 采购业务回调读取价格, 报价和订单行.

| 步骤 | StateProvider 的行为 |
| --- | --- |
| 建立信任 | 核对 C 的可信 Peer, 创世块, 当前通道和链码定义, 固定根与实例及任务资格. 重连先核对原检查点及校验元数据 |
| 应用区块 | 核对通道, 块号, 数据哈希, 父哈希和校验码. 依交易位置应用 VALID 的登记写集, 在同一事务更新当前值, 历史和检查点. 记录删除标记和同块多版本 |
| 装配 | 只读 REPEATABLE READ 内读取检查点和全部必要依赖. 包括根, 域状态及当前认证指针, 域机构和各主体身份/凭证, 任务, 根到叶子各授权, 以及业务网关需要的 C 资格和策略锚. 新发现的引用继续使用同一事务 |
| 新鲜度 | 每个进程记录自己的探针 txID 和首次广播前的单调时间. 只采用本进程发出, Peer 为 VALID 且完整应用的原探针. nowMono 必须严格早于该探针原期限. 默认 1 秒发送, 5 秒期限 |
| 异常 | 缺依赖或历史缺口时整次失败. 同高冲突, 回退, 缺块或信任材料变化使在线未就绪. 单纯断流可用完整旧视图至原期限. 连续续读并取得新鲜已应用探针后恢复. 重启重新发探针 |
| 最终复核 | 取得业务锁后短时共享锁定检查点, 比对初验的 h/hash. 变化则回滚并整次重验. 再遇竞争返回 409 STATE_CHANGED |

`check` 输出 mode=online 和已采用的探针, `inspect --block` 输出 mode=historical 和明确的历史高度. C 的可信 Peer 保留完整区块供重放. 逐项 Evaluate 用于部署检查或对照测试, 在线装配走上述视图事务.

部署内只读观测通过 Fabric `View.ListAppliedBlocks` 按检查点枚举已应用区块和原始字节. 交易的 `ProposedRegistryWrites` 可连同交易校验码导出提议写集. `View.ReadAppliedVersion` 返回指定高度以内的最新有效版本及原交易坐标, 并区分删除标记与键尚未登记. 在线探针租约复用连接初始化时已验证的发送方身份.

静态验签缓存键包含原始字节摘要, 算法, 应用 keyId 和密钥版本. 采用新高度时必须核对当前根, 域资格, 版本和状态. 当前认证有效但正文缺失返回 MATERIAL_NOT_SYNCED, 域状态无效报 DOMAIN_INACTIVE, 当前域认证无效报 DOMAIN_CERTIFICATION_INVALID, 越界声明报 ISSUER_SCOPE_INVALID. T 根文档从核对过摘要的本地副本读取, 访问期间无需调用 T. 见[4.3 撤销后的决策窗口](DESIGN.md#43-撤销后的决策窗口).

### 4.3 C 如何提交订单

| 时点 | 业务主库事务与响应 |
| --- | --- |
| 模式校验 | 入口在读取挑战与数据库前严格校验规范资源 URI (`urn:grad:resource:C:quotes` 对应 `quote.read`, `urn:grad:resource:C:orders` 对应 `order.create`), 拒绝任何短别名, 失败返回 `400 INVALID_SCHEMA` (`decisionId: null`) 且不消费挑战 |
| 挑战 | 在主库生成唯一 ID/nonce, 绑定 actor/taskId/requestHash 和受众. 锁行后先查已消费, 再查到期与绑定 |
| 初验 | 用选定高度验证持有者, 身份, 各级委托和任务. 通过无锁读取取得当时的可信环境和业务事实, 在输入齐备时预检约束及 OPA. 初验结果用于定位并发变化, 定案以锁后复核为准 |
| 加锁 | READ COMMITTED 事务锁挑战行, 共享锁读取可信环境行并保留该副本, 行锁持有到事务结束. 以 (actor,taskId,action,idempotencyKey) 唯一占位. 并发冲突者等锁后读胜者. 拒绝时撤销暂存业务键 |
| 最终求值 | 在所有可能等锁的操作后, 锁定并比对当前视图检查点, 检查挑战, 报价归属和总价. 使用所选块的已核验事实, 锁住的当前环境副本及实际核验时间重新构造完整 OPA 输入, 重算新鲜度及有效截止并求值. 只有此次返回 true 才可放行, 不复用初验 allow |
| 定案 | 锁后取 `clock_timestamp()` 作为定案时点. 数据库 `decisions.decision_at` 使用 TIMESTAMPTZ, 浏览器投影另提供 `decisionAtNs`, 检查原探针单调期限, 当前环境时效, 挑战及全部业务期限. 已消费挑战直接报 CHALLENGE_REPLAY. 若检查点变化则回滚并整次重验 |
| 提交 | 新允许决定将挑战消费, 决策, 原始证据 (`decision_evidence`), 唯一业务键及报价/订单一并提交; 提交成功后触发可选的 `ObserveDecision` 亚秒时序观测接口. 同键同摘要且重新授权成功返回原业务 ID 和新决策. 同键异摘要冲突. 已证明持有者的业务拒绝只记决策和消费. 临时故障回滚 |
| 回应 | 收到数据库提交确认才返回终态结果. 所有错误统一通过 `httpx` 返回 `{requestId,code,decisionId,message}`. 未取得提交确认时 B 按未知结果保留原键并进入核账 |

订单请求的字段和摘要见[3.3 请求与可复算向量](#33-请求与可复算向量). 提交结果未知时按[7 订单核账](#7-订单核账)恢复.

最终求值至业务提交共享锁定视图检查点, 在获取所有可能等待的业务行锁之后才取得此锁. 检查点变化则回滚并整次重验. 环境由共享行锁固定, 初验后已提交的 ELEVATED/BLOCKED 必须进入最终求值, 行锁取得之后的观测更新等本事务结束再生效. 决策保存实际用于最终求值的环境版本/副本, 核验时间和有效截止, 不把后来取得的版本号附到旧策略结果上.

锁后的数据库时间使用 `clock_timestamp()`, 禁止用 `now()`/`CURRENT_TIMESTAMP` 代替实际当前时间; 后两者在 PostgreSQL 中固定为事务开始时间. 探针使用进程内单调钟. 业务有效期使用可信当前时钟, 校时异常时停止定案. [PostgreSQL 当前时间语义](https://www.postgresql.org/docs/current/functions-datetime.html#FUNCTIONS-DATETIME-CURRENT).

询价取 C 目录单价, 检查数量和乘法溢出. 报价绑定部署, 主体, 任务, 商品, 数量和币种, validUntil=min(签发时刻+300 秒, 任务截止). 下单时以报价行核对真实总额, 再比较全部祖先上限. 调价不改已有报价. 到期当秒拒绝. 报价可供同一主体在同一任务内凭不同键分别下单, 每一单都要重新授权. 正常客户端每个采购意图只下一单.

### 4.4 演示与交付

工作台用运行 ID 关联已确认的采购任务, 原管理操作, A1/B1 工具调用以及 C 决定. U 通过 `GET /api/runs/{runId}/evidence` 读取自己任务的可分享证据. 完整决定通过 `GET /api/decisions/{decisionId}` 按实际请求主体或经授权的 C 审计者查询. 完整决定的授权在后端逐条检查. 受控服务的原始出示材料和历史复核证据保存在原服务边界内. 浏览器投影排除私钥, 令牌, 盐值和未披露属性. 见[6.4 浏览器工作台接口](#64-浏览器工作台接口).

| 视图 | 可核对的事实 |
| --- | --- |
| 身份与信任 | T 根, 域认证及当前签发资格, 实际参与域和主体的 DID, 状态和密钥版本 |
| 凭证披露 | 实际出示中的声明及已用资格, 对照相应签发者与认证 |
| 委托树 | G0/G1/G2 的签发者和受托者, 父委托, 金额, 截止时间, 深度和失效祖先 |
| 采购任务 | 被确认的草稿版本和任务参数, 原链上交易, 报价和业务主库中已提交的订单 |
| 决策时间线 | 关联工具调用和决定 ID, 实际准入结果或失败对象, 策略及环境版本, 采用块高/哈希, 原探针期限 |

委托树按链上锚点核对实际签发材料或已验证的收件回执. 在 C 产生第一条决定前, 已锚定各跳的授权额度即可随当前链上状态显示. RP 的 G0 尚未送达时, A 可向 C 查询与本任务锚点绑定的额度摘要.

任务运行区分处理中, 模型停止, 网关拒绝, 业务结果未知和已定案. C 预检发现失效授权时按请求 ID 记录脱敏观测, 包含挑战 ID, 失败授权 ID, 固定块与原探针. 可信本地调用方可通过 `ObservePrechecks` 读取, 挑战保持未消费. 已定案交易以决定 ID 读取原决定. 用 C 主库订单核对定案结果. 800 元和 1200 元流程以 C 实际报价及订单请求为依据. 暂停 G1 后从 C 选用的区块及失败祖先核对下游失效, 恢复时对照 G1 的原截止. 需要补充模型没有触发的负例时, 使用与模型工具相同的确定性业务操作. U 持 C 签的 G0 完成询价是直接访问示例.

确认后, 任务与运行使用各自的标识. 工作台先等原登记交易确认, 再核验授权送达, 然后执行下一步. 原管理操作到达终态前, 重启按持久记录查询并推进原交易. 已送达的授权复用相同回执. B 域按原运行 ID 接单, 询价和下单各使用该运行固定的业务键. 订单结果未知时, 采购侧保留原请求和意图锁, 通过 C 核账取得回执前保持未知状态. 网关和钱包之间的核账约束见[7 订单核账](#7-订单核账).

`claim_task` 返回 `taskId`, `runId` 及不透明的 `leaseId`. `finish_task` 完成或释放时必须回传三者, 由服务端对当前主体和租约做原子比较. 每个认领后的 Actor 动作同样必须回传该次认领的 `leaseId`. Agent 在模型之外附加租约, 模型只收到任务字段. A 域在同一事务提交 A1 初始派单和运行进入 `EXECUTE` 的状态迁移. 派单按最久未认领顺序轮转. 暂停的授权延后检查, 到期或撤销的授权退出新动作队列, 旧派单仍可核对已经发出的订单意图. 运行到期前尚未发出的采购可收敛为 `EXPIRED`, 到期结算优先核对已提交订单与可能已发出的订单意图, 并在没有订单或待核账意图时保留已提交的下单或询价拒绝.

暂停, 恢复和撤销以采购员, 运行及 HTTP 幂等键持久绑定原方法, 原版本和登记输入. 精确重试复用原 Fabric 操作及已保存的 HTTP 结果. 控制只修改授权状态和版本, 采购状态由协调器根据业务证据更新. 采购员读取决策时以决策的任务 ID 直接查验运行归属.

A 域采购员可调用 `GET /api/build-identity` 读取 `deploymentId` 与 `backends` 中 A/B/C 的后端 SHA-256. 各域从本进程可执行文件计算摘要, A 通过受限 mTLS 读取 B/C 的摘要并检查域与部署一致.

两域的后台轮询按持久化的下次处理时间和运行 ID 选取待处理记录. 每次取得运行锁后更新时间, 仍待处理的运行排到已等待的记录之后. 重启从同一持久化顺序继续.

任务到期后, A 域按原运行 ID 只读查询 B 域的派发结果, 已接收的运行继续等待原结果. 运行详情读取 B 域最新持久化的脱敏工具轨迹, 包括终态后的补充探针. B 域暂不可达时, 页面仍可读取 A 域已保存的轨迹.

## 5 策略输入与数据约束

### 5.1 OPA 输入与策略包

网关核验固定高度上的身份, 任务和授权路径, 在业务事务中读取可信环境和应用事实. `policy.Input.request` 保存原始签名请求, `facts` 保存动作处理器从资源主库核定的值. 采购从锁定报价取得总额, 再按有效授权中的 `amountMinor` 上界核对整条路径.

| 输入 | 来源 |
| --- | --- |
| `deploymentId`, `serviceDid`, `serviceRole` | 资源网关的可信配置 |
| `actor`, `actorRole`, `principal`, `principalDomain`, `authorityRole`, `authorizationMode` | 已校验身份凭证, 任务记录与根授权模式 |
| `request` | 通过持有者证明的签名请求 |
| `facts` | 业务回调给出的可信字段, 如采购供应商, 商品, 币种, 数量和金额 |
| `context`, `now`, `verification` | 锁定环境副本, 实际定案时钟, 验证结果和有效期 |

`framework/policy/base.rego` 要求身份, 任务, 路径, 约束以及有效期均通过, 可信环境新鲜且风险为 NORMAL 或 ELEVATED. `apps/procurement/domain/policy.rego` 继续限制责任域, 供应商, 商品, 货币, 动作和资源. 域权威模式需要采购权威角色. NORMAL 允许符合任务和金额限制的询价或下单. ELEVATED 仅允许询价. BLOCKED 两种动作均拒绝.

引擎验证输入 schema, 严格处理求值错误. 只有框架基线, 业务规则和已声明的模式扩展均允许时才能执行. 模式扩展通过 manifest 的 `modeModules` 声明. 启用自定义模式须同时注册校验器并封存其对应的 Rego 模块. 缺失或摘要不一致时网关拒绝启动. 求值时钟取自服务端已核对的输入. 规则加载拒绝依赖外部 I/O 或非确定性时间源的内建函数.

manifest 固定部署, 资源服务, 策略标识, 版本, 可信根及内容文件的 SHA-256. 内容文件包含实际执行的框架基线 `base.rego`, 应用模块及输入契约. 策略摘要由 JCS(manifest) 计算. 网关验证发布摘要, 各内容文件与链上可信根后加载不可变策略包. 历史重放使用原决定中的摘要选择完整归档包. 应用仅可通过已批准的内容更新策略. 以新部署切换 T 根.

每次决定在同一块核对域状态, 当前认证编号, 域认证资格, 正文摘要和有效期. 凭证签发者须在域登记与有效域认证的范围内, 证据仅公开本次验证所需的实际披露. 取得挑战, 业务和状态锁后, 网关再次核对原探针及各截止, 用当时的可信上下文和业务事实进行最终求值.

### 5.2 数据库唯一性与审计字段

各域使用独立账户和库. 同一部署的两个 C 网关共用以下业务约束, 保留期覆盖全部未结核账.

| 表或记录 | 必须保留的约束 |
| --- | --- |
| challenges | 主键为 (deploymentId,challengeId), nonce 保存独立生成的 32 字节随机值的无填充 base64url 字符串, 校验为 43 字符且严格解码/重编码一致. 保存 actor/taskId/H, audience, issuedAt/expiresAt/consumedAt |
| trusted_contexts | 每任务一条固定主键的当前记录, 受信观测器原地更新并递增 contextVersion, 记录 sourceId, observedAt, riskLevel 和绝对截止. 任务可执行期间不删建该行, 执行端持共享行锁至事务结束 |
| business_keys, orders | (actor,taskId,action,key) 唯一, 绑定 businessHash 和业务 ID. 订单对 (actor,taskId,key) 唯一, decision_id 指向首次创建决定 |
| quotes, decisions | 报价行不可变. 每挑战至多一条终态决定, 记录实际块号/哈希, 原探针 txID, 探针块, 发送与原期限, 进程启动标识及 decision_at, T 根标识及密钥版本, 所用 domainId/certificationId/digest/域 revision, 身份签发者, 策略摘要, 最终求值使用的 contextVersion/环境副本/核验时间及有效截止, 路径与失败对象 ID |
| decision_evidence | 按 (deploymentId,decisionId) 唯一, 与 ALLOW 决策和业务写入原子保存原始出示, 当时 DID 文档及原探针单调核验时点, 用于固定高度审计重放. 不向智能体或公开取证导出披露材料 |
| reconciliation_outbox | 按 (deploymentId,caseId,checkNo) 唯一, 审计端原子保存不可变待送回执, 接收端对全部绑定及历史结果去重, 记录原审计时点. 重启投递保留原 checkNo, 迟到 UNKNOWN 不重开终态意图 |
| certification_outbox, certification_receipts | T 保存原认证 JWS 和原操作的提交证据, 按 (deploymentId,domainId,certificationId,recipient) 唯一投递; 各域保存已核验认证正文, 不能用缓存覆盖新块的认证状态 |
| operations, grant_outbox, wallet_receipts | 按部署与操作键协调并发, 保存调用者绑定和输入摘要, 原签名提案/txID, 首次广播前已签交易, 原阶段和校验码, 区块号/哈希及交易位置. PENDING/CONFIRMED 的 failureCode 为 null, 具体失败绑定原提案或原块, 通用码为 ENDORSEMENT_REJECTED 或 COMMIT_INVALID. 原交易 VALID 且交付时资格/期限有效才开放原包. 发件和收件按 (deploymentId,recipient,grantId) 唯一 |
| fabric_head, fabric_block, fabric_version, fabric_current | 按 deploymentId 隔离, VALID 写集及含删除的历史按 blockNumber/txIndex 保存, 当前值及检查点同事务提交. 读取按只读 REPEATABLE READ 固定同一高度 |
| client_actions, reconciliation_audits | B 按意图保存代次, 全部挑战及已有的确定失败码, C 按 (caseId,checkNo) 追加核账结果与待投回执 |
| registration_submission_leases, fabric_operation_leases | 按注册挑战或原交易操作键认领, 记录令牌与失效时间. 已接管的旧令牌不能提交原写集 |
| runs, dispatches, grant_controls | 运行与派单独立认领, 短事务凭租约 ID 推进状态. 授权控制存储原键对应的输入与已定案响应 |
| reconciliation_outbox | 按原回执复合键认领. 归还连接后发起 HTTP 投递, 确认事务核对令牌, 失败或过期后保留原序号供重投 |

C0 将 Fabric 区块与探针字段留空, 记录中心化一致快照的 revision. 业务键与决策记录只在本地事务提交时生效. 私钥, 账号盐和完整披露不进访问日志.

最终事务先锁挑战, 业务键, 报价和当前环境等业务行, 再共享锁定视图检查点. 检查点变动后释放锁并用新视图完整重验, 保留原请求与业务键. 取得全部锁后按实际时间重算 OPA 输入和有效截止. 锁后风险变为 ELEVATED 或 BLOCKED 时拒绝下单. 挑战已消费返回 CHALLENGE_REPLAY, 当前时间等于任何业务截止或单调时钟到达原探针期限时拒绝. `decision_at` 是最终复核时点. 允许时在同一事务提交挑战消费, 决策和唯一业务行, 临时失败回滚. 见[4.3 C 如何提交订单](#43-c-如何提交订单).

## 6 REST 接口与响应码

### 6.1 客户端调用顺序

B1/B2 的执行主体取自受限 MCP Token 和有效的任务认领. 隔离钱包用已验证的 TaskSpec 和委托确定部署, 任务, 模式, 受众与持有者. 采购动作的资源 URI 是 `urn:grad:resource:C:quotes` 和 `urn:grad:resource:C:orders`. `quote.read` 的 `payload` 含 `supplierId`, `productId`, `quantity` 和 `currency`. `order.create` 增加 `quoteId` 和整数分 `amountMinor`. 两个动作分别绑定独立业务键.

钱包先计算规范请求摘要, 再向 C 申请挑战, 用原样 nonce 生成持有证明并提交证据包. 有副作用的动作在发送前持久记录原请求, 业务键和挑战, 按[7 订单核账](#7-订单核账)处理结果未知. [3.2 证据包与摘要](#32-证据包与摘要)定义线协议.

成功执行返回 `{decisionId, code, result}`, 业务对象位于 `result` 中. 报价绑定执行主体, 任务和采购条款, 原始总额以分表示, 有效期为签发后 300 秒和任务期限中的较早值. 钱包核对报价和订单回显. 采购后端从目录初始化 P1 为 80000 分, P2 为 120000 分. C 在事务内锁定原报价, 核对主体, 任务, 商品, 数量, 币种, 真实总额及当前授权. 同键同请求可复用原业务对象.

### 6.2 REST 接口

网关使用严格有界 JSON 请求体和统一错误信封. 请求标识经 `X-Request-Id` 回传. 宿主从受信客户端证书取得域与角色, 并为受控入口配置调用者.

| 方法和路径 | 结果及约束 |
| --- | --- |
| POST /auth/challenges | 201. 绑定 actor, taskId, requestHash 及本服务受众, 返回 30 秒挑战 |
| POST /access/execute | 200 或规范错误. 提交一次性的挑战, 委托证据和持有证明 |
| POST /contexts/{taskId} | 200. 受信观察者用预期版本提交风险与访问期限 |
| GET /decisions/{id} | 200. 查询原定案, 限请求主体或授权审计者 |
| POST /internal/reconciliation-cases | 202. 仅授权恢复角色登记不可变核账案, sendRevision 至少为 2 |
| POST /audit/reconciliations | 200. 受授权审计者查询业务主库存证并登记回执 |
| POST /internal/reconciliation-receipts | 200. 接收端按获准资源服务身份和原案核对回执 |
| POST /registry/management/{method} | 202. 通过内部 mTLS 受理登记操作, 绑定 `Idempotency-Key`, 返回原 `operationId` |
| GET /registry/operations/{id} | 200. 获准调用者查询原交易状态和失败证据 |

身份管理, 链上对象变更和材料交付通过 `framework/identity`, `framework/delegation` 的服务端口及 `fwctl` 入口操作. 管理请求绑定调用者, 原操作键和规范输入, 同键同内容复用原操作, 同键不同摘要返回 `IDEMPOTENCY_CONFLICT`. 链上写入靠可信 Peer 给出的原交易校验码和块内位置确定, 详见[2.2.1 提交确认与恢复](#221-提交确认与恢复).

登记管理监听器按已验证的客户端证书指纹, MSPID 和 `REGISTRY_MANAGEMENT` 角色绑定本域 Fabric 管理签发者. 写入使用严格有界 JSON. 普通身份注册通过双证明协调器执行, 通用写入口拒绝直接提交 `RegisterIdentity`.

### 6.3 响应码

本表用于当前 HTTP 请求的同步结果. 管理 POST 已返回 202 后的链上失败使用 operation.failureCode, 不再次返回本表的 HTTP 错误. ENDORSEMENT_REJECTED 和 COMMIT_INVALID 用于异步操作的相应阶段.

| HTTP | code | 含义 |
| --- | --- | --- |
| 400 | INVALID_SCHEMA / INVALID_DISCLOSURE | 格式, 缺失字段, 非法披露或非规范数值 |
| 401 | SIGNATURE_INVALID / HOLDER_MISMATCH | 签名或持有者公钥绑定失败 |
| 401 | CHALLENGE_EXPIRED / CHALLENGE_MISMATCH | 挑战过期或绑定不符 |
| 401 | CHALLENGE_UNKNOWN | 本部署无此 challengeId |
| 413 / 415 | PAYLOAD_TOO_LARGE / UNSUPPORTED_MEDIA_TYPE | 请求体超过上限或请求体类型错误, 在验签前返回 |
| 403 | IDENTITY_INACTIVE / CREDENTIAL_STATUS_INVALID / KEY_VERSION_STALE | 身份来源, 凭证或密钥状态无效 |
| 403 | DOMAIN_INACTIVE / DOMAIN_CERTIFICATION_INVALID / ISSUER_SCOPE_INVALID | 域非 ACTIVE, 或域认证不受预置 T 认可/非当前/撤销/到期/字段不符, 或域机构越界签发 |
| 403 | TRUST_MANAGEMENT_FORBIDDEN | 非 T 角色试图准入域, 变更认证范围或管理域状态 |
| 403 | IDENTITY_MANAGEMENT_FORBIDDEN / IDENTITY_RECOVERY_FORBIDDEN / RECOVERY_PROOF_INVALID | 无权变更身份状态或恢复管理证书绑定 / 恢复挑战的账号核实, 绑定或新钥双证明无效 |
| 409 | IDENTITY_STATE_CONFLICT | 身份状态转换非法, 或试图轮换/恢复已撤销身份 |
| 403 | GRANT_INACTIVE / UNAUTHORIZED | 访问所用叶子已暂停或撤销 / 调用者无权变更该授权 |
| 409 | TASK_STATE_CONFLICT | 新的取消操作不满足 ACTIVE 到 CANCELLED 的转换前提 |
| 409 | GRANT_STATE_CONFLICT | 管理操作的目标状态转换非法或授权已到期 |
| 403 | DELEGATION_EXPANSION / PATH_INVALID / ANCESTOR_INACTIVE | 子权限扩张, 链拼接或祖先失效 |
| 403 | TASK_INACTIVE / GRANT_EXPIRED | 任务或时间约束失败 |
| 403 | POLICY_DENIED | 动态策略或 C 准入/销售策略明确拒绝 |
| 403 | ROOT_AUTHORITY_INVALID / AUTHORIZATION_MODE_MISMATCH | 根来源/采购授权机构无效, 或请求/任务/路径模式不一致 |
| 401 | DID_DOCUMENT_MISMATCH | 文档与当前锚不符 |
| 403 | DID_KEY_PURPOSE_INVALID | kid 不具备要求用途 |
| 403 | TASK_SCOPE_MISMATCH | 商品/数量/供应商超出已锚定任务范围 |
| 403 | LINK_PROOF_INVALID / LINK_APPROVAL_FORBIDDEN | 关联认证/持有证明无效, 或审批者不是对应端所属域注册机构 |
| 409 | CHALLENGE_REPLAY / IDEMPOTENCY_CONFLICT / STATE_CHANGED | 并发重放, 同键不同请求或状态竞争 |
| 409 | LINK_PROPOSAL_MISMATCH / LINK_STATE_CONFLICT | 关联提案摘要不符, 重复关联/审批, 版本变化或超出可审批期限 |
| 403 | REGISTRATION_PROOF_INVALID / UNAUTHORIZED | 注册双证明或域内归属无效 / 调用方或收件人不符合已批准的交付范围 |
| 409 | DELIVERY_CONFLICT / MATERIAL_INVALID | 同一收件键的包摘要冲突 / 登记已可见但正文, 路径或引用不能通过核验 |
| 503 | MATERIAL_NOT_SYNCED | 指定块的登记或锚定材料尚不可用, 含有效认证对应正文暂缺; 不写钱包收件回执 |
| 403 | AUDIT_FORBIDDEN | 已登录但不是 C 审计员, 不能按业务键核账 |
| 403 | AMOUNT_LIMIT_EXCEEDED | 可信总额与请求一致但超过任一祖先或叶子上限 |
| 403 | QUOTE_SCOPE_MISMATCH | 报价不存在, 不属于当前任务/主体或商品等字段不匹配 |
| 409 | AMOUNT_MISMATCH / QUOTE_EXPIRED | 可信报价与提交业务不一致 |
| 503 | PRICE_UNAVAILABLE | 已通过任务和准入校验, 新询价在 C 目录无对应价格行 |
| 503 | STATE_STALE | 当前视图缺少本实例已应用的有效探针, 或到达原探针期限 |
| 503 | STATE_UNAVAILABLE / CONTEXT_STALE | 视图, 数据库或所需策略不可用, 缺失可信状态或环境过期 |
| 404 | NOT_FOUND / OPERATION_UNKNOWN | 对象或可查原操作不存在 |
| 500 | INTERNAL_ERROR | 未编码内部错误 |

只有已确认提交的终态决策返回 decisionId. 未证明持有者, 挑战已用或过期, 暂时不可判定和提交结果不明均返回 decisionId=null. 不返回原挑战对应的订单或原决策 ID. 拒绝体没有 quote/order. 传输中断时客户端可能连 requestId 都收不到, 可按本地已持久化的 challengeId 对账.

### 6.4 浏览器工作台接口

浏览器以同源 `/api/*` 调用本域服务, `GET /api/openapi.json` 提供 [OpenAPI 契约](../apps/procurement/api/openapi.json). 工作台只从服务端会话确认身份, 域和角色. 会话 Cookie 只送往本域, 写操作校验 CSRF. 对话先准备结构化操作卡, 采购确认继续使用草稿版本登记任务并派发, 同版本重试复用原任务和运行.

| 入口 | 会话与业务边界 |
| --- | --- |
| `/api/session/login`, `/api/session`, `/api/session/logout` | 登录, 读取会话和退出. 服务端只存会话摘要. |
| `/api/management/purchasing-authority`, `/api/operations/{operationId}` | 管理员核对域授权设置及原提交结果, 以幂等键约束写请求. |
| `/api/drafts`, `/api/drafts/{draftId}`, `/api/drafts/{draftId}/confirm` | U 创建, 编辑或确认自己的草稿. |
| `/api/runs`, `/api/runs/{runId}`, `/api/runs/{runId}/{suspend,resume,revoke}` | U 查询运行或按当前版本控制自己已签发的 G1. 列表按确认时间和运行 ID 倒序, 每页最多 100 条. 在所有本人运行上先应用 `search`, `status`, `mode` 筛选. 请求下一页时将响应的 `next` 作为 `before` 传入. 已确定的任务登记失败以 `FAILED` 步骤记录原错误码及可用的交易 ID. |
| `POST /api/runs/{runId}/reassign` | U 以同一幂等键批准由 B1 改派到 B2. A1 在新租约中执行已批准的替换. |
| `/api/runs/{runId}/evidence`, `/api/decisions/{decisionId}` | 按任务归属和审计权限提供可分享证据和原决策. |
| `GET /api/runs/{runId}/progress` | A 域买方读取本人运行的 `businessStatus` 与独立执行 `phase`, 执行者, 最近失败, 重试时间及证据标识. 助手 `get_run_progress` 复用同一视图. |
| `/api/dispatches` | B 域管理员查看本域派单及脱敏执行轨迹. |
| `/api/audit/reconciliations` | C 域审计员用会话, CSRF 和已登记案号复核未知结果. |
| `/api/mcp`, `/api/mcp/tokens`, `/api/mcp/tokens/{id}`, `/mcp` | 查看本域 MCP 地址和工具范围, 签发及撤销限定令牌, 建立标准 Streamable HTTP MCP 会话. |
| `POST /api/assistant/chat` | 接收 `message` 和可选 `history`, 历史最多 8 条 `user` 或 `assistant` 消息, 每条最多 4000 字符. 保序转发至获准助手, 通过当前会话签发短命 USER 令牌供其回调本域 MCP. 会话退出或轮换立即使令牌失效. 本次令牌撤销后按其标识和会话读取 `proposals`, 与助手文字 `reply` 一起返回. 未配置或未就绪返回 503, 上游失败返回 502, 超时返回 504. |
| `POST /api/assistant/proposals/{proposalId}/confirm` | 使用原浏览器会话及 CSRF, 请求体只含 `version`. 首次受理只接受已向该会话发布的当前卡片版本, 并使用已保存的类型, 目标版本和参数重核操作资格. 返回原受理或处理回执及对应证据标识. 未发布返回 404, 版本冲突返回 409, 超过 15 分钟且尚未受理的提议返回 410. |
| `GET /api/assistant/proposals`, `PUT /api/assistant/proposals/{proposalId}/draft` | 查询当前会话已展示的卡片和回执, 或在明确确认前修改采购草稿. 更新在同一事务内推进草稿和卡片版本, 保留原受托者. |
| `GET /api/audit/reconciliations/{caseId}` | C 域审计员按案号读取原核账记录. 可用 `checkNo` 指定核查编号, 省略时读取最近一次. |

草稿, 运行和委托记录使用 `RESOURCE_PREAUTH` 和 `DOMAIN_AUTHORITY`. 后端根据任务状态, 版本, 确认记录和当前授权决定可用操作. 真实定案由 C 执行, 工作台证据只保留脱敏后的关联标识与结果.

提议记录绑定部署, 域, 主体, 账号版本, 会话摘要及本次助手令牌标识. 确认先保存受理状态和原业务键, 再执行已有用例. 确认中断后同一会话可按原版本继续恢复已受理操作. C 域在同一数据库事务内保存原核账记录及确认回执. 外部 USER Token 仅保留获准查询能力.

#### 6.4.1 域间工作台接口

A 经域间 mTLS 向 C 申请 RESOURCE_PREAUTH 根授权并初始化已登记任务的可信环境, 向 B 递交派单与逐跳受控证据. B 按部署, 任务, 受托者和委托摘要核验收到的材料后入队. A 可通过原运行标识查询送达结果, 并按任务从 C 读取报价, 订单和原决定的脱敏投影. 网关不会根据普通请求头授权域间调用.

改派保存在原采购运行下, 绑定被替换子委托的原始版本, 摘要, 新受托者, 授权额度和期限. A1 使用原操作键重试 Fabric 原子替换, B 核对旧子委托已撤销及新委托的关联后, 原子更新本域派单. B1 对旧派单仅保留原意图核账权限, B2 在新租约内重新询价. C 对工作台任务串行核对已提交的订单, 确保跨旧新执行主体最多产生一笔订单. 同一动作键的精确重试仍复用原结果.

服务端在主动失败释放或过期回收租约时最多计入一次失败. 每轮最多 3 次, 两次退避分别为 5 秒和 15 秒, 且任务期限仍有效才会重新认领. `finish_task` 的可选 `failureCategory` 接收 `MODEL_ENDED_EARLY`, `MODEL_REQUEST_FAILED`, `COMPLETION_UNCERTAIN`. 省略时仍按原 `FAILED` 释放语义处理. 用尽后买方可确认原运行的 `RETRY` 卡, 服务端核对授权, 现有交付及原订单意图后打开新一轮. B 域通过后台按原订单键停发及核账, 可在没有执行租约时恢复.

A 通过 `GET /internal/dispatches/{runId}/progress` 读取该运行在 B 的有界派单投影, 按当前获准执行者和已知委托绑定采纳. 旧执行者的核账引用通过 `previousReconciliation` 随原运行展示, 派单解除授权后若无尚待核对的业务结果则显示 `AUTHORIZATION_INACTIVE`. B 域不可达时保留已核对投影和核账引用并标明暂不可用. 最终成交及拒绝由 C 的业务记录和决定提供, 证据历史继续按域间分页接口读取.

## 7 订单核账

B₁提交订单后超时, 再用新挑战重试时 G1 已被撤销. 第二次的拒绝只说明这一次无权执行. 第一笔订单是否已提交, 要查 C 的业务主库.

```mermaid
flowchart TB
    U["B 保存原请求 R, 业务键 k, 摘要 H 和所有已准许发送的挑战"] --> T["订单响应丢失"]
    T --> A{"仍能按原请求重新授权?"}
    A -->|"能"| R["用新挑战重试同一 R 和 k"]
    R -->|"成功并核对回显"| O["保存原 orderId, 结束意图"]
    R -->|"仍未知或旧路径被拒"| F["锁定意图, 停发, 提交核账单"]
    A -->|"不能"| F
    F --> C["C 审计员核对挑战, 业务键, 订单和创建决策"]
    C -->|"CREATED"| O
    C -->|"NOT_CREATED"| N["取得有效授权后可重新采购"]
    C -->|"UNKNOWN"| W["保持停发, 后续只重查核账单"]
```

### 7.1 B 如何排除重复下单

B 在发送 execute **之前**持久化 intentId, 原请求, H, k, challengeId 和发送代次, 将意图标记为 OUTCOME_UNKNOWN (`framework/wallet`, PostgreSQL 表 `client_actions`). 发送前以短事务核对意图代次并释放数据库锁, 同一钱包内按意图串行执行网络发送. 停发时递增 sendRevision (>= 2), 固定完整尝试清单并拒绝旧代次申请后续发送. 已认领的在途请求由 C 核账统一判定. 已绑定 caseId 的意图也拒绝读取当前 sendRevision 的新工作进程, 内存钱包遵循同一规则. 网关在决策前以无决策 ID 的 `CHALLENGE_EXPIRED` 或 `ANCESTOR_INACTIVE` 明确拒绝首次发送时, 原意图回到 `PENDING`. 挑战过期后可用原请求和新挑战重试, 祖先停用时须等授权恢复. 先前已发送且结果不明的订单只能核账. 受限的 `request_quote` 在响应丢失后可用新挑战重试原请求, 保留动作键, 请求摘要和原入参. 网关在原键下返回已提交的原报价, 并重新核对当前授权和业务期限. 网关明确记录原报价过期后, 钱包使用下一尝试键重新询价. 采购应用在意图转为 COMPLETED 前核对响应与原请求, 包括主体, 任务, 商品, 总价及适用的报价和订单标识. 未确认的订单响应保留 OUTCOME_UNKNOWN.

任务仍有效且 C 已记录可重试的无副作用拒绝时, B 可以用新报价提交新订单尝试. 钱包保留旧请求和拒绝决定, 封存旧发送代次, 并为新入参保留独立键. 未定案的发送继续使用原请求和原核账案. 派单到期或退役后, B 后台以既有恢复身份登记已持久化的未决意图, 无须 Agent 令牌或有效认领. 核账登记及回执校验使用排序去重后的挑战 ID 清单.

采购运行协调器向 C 查询单笔订单是否已创建及适用的拒绝决定码. 工作台证据历史独立分页读取. 买方授权控制保留原方法, 输入, 调用者和原交易键. 后台结合原 Fabric 日志恢复未结算控制, 确认采购状态与授权状态各自按原事实更新.

### 7.2 C 如何确认业务事实

C 业务网关 (`framework/gateway` 与 `framework/transport/gatewayhttp`, 表 `reconciliation_cases`, `reconciliation_audits`, `reconciliation_outbox` 和 `decision_evidence`) 与 B 侧意图存储严格解耦, 不读写 `client_actions`. B 恢复服务用绑定角色的 mTLS 向 C 提交 {caseId,sendRevision,deploymentId,request,requestHash,challengeIds} (`POST /internal/reconciliation-cases`), 其中 `sendRevision >= 2` 表示 B 已完成停发. C 验证发送域与 actor, 同一 caseId 的内容不可改. C 审计员在工作台通过 `POST /api/audit/reconciliations` 复核已登记的案号. 框架的 `POST /audit/reconciliations` 保留角色绑定的 mTLS 入口. C 也会领取已授权且持久登记的核账案, 用单独的本地核账主体自动复核, 暂未定案的记录按有界间隔重查. B 的恢复身份只可提交自己绑定的核账案. 服务身份从已验证 mTLS 客户端证书的 DID URI 与角色 OU 取得, 或由宿主在可信进程内通道 (`framework/transport/mtls`) 安装; X-Caller-* 请求头不能授予或覆盖身份. B 恢复服务, C 审计员与 C 回执服务分别使用宿主配置的认证客户端, MCP 工具参数不能选择服务身份. 在主库按 actor/taskId/H 枚举所有相关挑战, 与 B 的清单取并集并按 ID 排序加锁. 在所有行取得锁之后重新读取业务键与订单.

| 证据 | 可给出的业务结论 |
| --- | --- |
| 同部署/主体/任务/键/摘要的业务行与订单双向匹配 | CREATED, 返回原 orderId. 即使旧策略包已不可取也应停止补单 |
| 查无订单, 已验证停发与清单完整, 所有挑战均已消费且有拒绝决策或未用且已过期, 无待提交事务 | NOT_CREATED. 到期用锁后的可信主库时钟检查 |
| 有仍可执行的挑战, 清单不完整, 业务键与订单矛盾或已放行但缺业务行 | UNKNOWN, 继续停发 |
| 读库或锁等待失败 | 返回 503, B 保留未知状态 |

### 7.3 用决策的高度解释结果

1. 从订单的 creationDecisionId 找到首次允许的决策 d1, 核对请求摘要和挑战. 后续重试的拒绝 d2 单列. 两个 C 实例使用同一主库, 各自记录 verifierId 和本次启动标识.
2. 从 d1 取 deploymentId, h/hash, 原探针 txID, 发送时间及原期限, 本进程标识, decision_at 和环境观测. 按 h 复查完整历史的 T 根, 域及认证指针, 身份和凭证, G0/G1/G2 及策略. 从可信 Peer 原撤销交易的 VALID 校验和位置定位 r/hash, 在 r 核对 G1 为 REVOKED. h < r 的允许仍须落在原探针期限和全部业务期限内. h >= r 时凭失效祖先放行, 或超过原期限才定案, 记录为 MISMATCH. 历史复查不为原视图续期.
3. 按决策保存的 certificationId/digest 恢复当时 T 签发的域认证并用固定 T 根验签, 不使用今天的域认证替代历史资格. 按签名包摘要恢复 C 当时的策略, 用决策中复制的 contextVersion/riskLevel/observedAt/accessDeadline 和原报价复核. 核账期间保留历史状态, 锚定内容及决策记录. 创建决策与原始已验证 AccessEvidencePackage, 当时的 DID 文档及原探针单调时钟检查时点在同一事务保存到 decision_evidence. 历史重放只使用这些文档, 在 h 重新校验 T 签名, 全部凭证状态/期限/密钥版本, 委托链和 KB-JWT 绑定, 根据实际披露属性与路径上界构造策略输入. 材料缺失为 INCOMPLETE, 状态或签名矛盾为 MISMATCH, 历史不可读时记录缺口.
4. 历史复核另记 MATCHED / INCOMPLETE / MISMATCH / NO_DECISION. 确有订单却缺创建决策, 固定高度状态或依赖历史时, 记录 CREATED 和 INCOMPLETE 并投递回执. 核账与历史复核均不得更改原订单或原挑战.

C 将审计记录和 reconciliation_outbox 待送回执原子保存, outbox 按 (deploymentId,caseId,checkNo) 唯一. 宿主在启动后和投递重试时调用 `DeliverPending`. 发送方在短事务中写入独立的 `reconciliation_outbox` 租约和尝试次数, 释放行锁与连接后发送原回执. 确认事务只接受当前未过期的租约令牌, 并在确认送达或记录失败后释放租约. 进程中断时由后续投递者在租约到期后接管. 响应丢失仍保留待送状态, 本轮继续尝试其它待送回执. 重投使用原 `sendRevision` 和 `checkNo`. 经授权 mTLS 发送 {caseId,checkNo,sendRevision,deploymentId,actor,taskId,requestHash,outcome,orderId}. B 验发件角色和全部绑定, 同代次同序号同内容只入库一次. 迟到的 UNKNOWN 不能重开已结意图.
