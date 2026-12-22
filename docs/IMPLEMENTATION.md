# 系统实现契约

[系统设计](DESIGN.md)定义身份信任, 两种根授权与安全目标. 本文给出单模块原型的接口与编码契约.

## 1 技术栈与模块边界

仓库使用单一 `go.mod` 和 Go 1.27. `cmd/grad` 解析命令行并调用 `internal/lifecycle`. 后者选择域拓扑, 采购场景, 策略, 存储与账本实现并装配 HTTP 服务. `cmd/chaincode` 启动 Linux arm64 CCaaS 服务. `cmd/grad-clean` 独立回收闲置会话, 只依赖 Go 标准库和 `internal/workspace`.

| 模块 (位于 `internal/`) | 职责和依赖边界 |
| --- | --- |
| `protocol` | 签名, 凭证和委托规则. 只依赖标准库与 go-jose. |
| `framework` | 域钱包与通用准入. 仅依赖标准库与协议, 节点只用登记端口的 `Read`, 网关依赖 `VerificationState`, `Store`, `PolicyEvaluator` 和 `BusinessHandler`. `framework.Ledger` 是装配单个签名身份的端口. |
| `accesshttp` | 通用挑战与准入 HTTP, 只依赖标准库与协议. |
| `procurement` | `Client` 协调场景操作, `Domain` 持有本域节点和签名身份, 通过场景的 `Ledger` 提交登记, 不依赖 Fabric 或 OPA 实现. 采购 SQL 采用 `database/sql` 事务和 SQLite 的 `rowid`, 不直接导入驱动. |
| `demoagent`, `web` | B 域模型调用和演示控制台. 分别注入 B 域买家能力和无钱包的采购客户端. |
| `fabric`, `store`, `policy` | 分别对接 Fabric Gateway, SQLite 和 OPA. 不引用采购业务. |
| `workspace` | 工作区标识, 实验批次, 会话目录与锁, Docker 资源归属及回收. 仅依赖标准库. |
| `chaincode` | 登记与核验合约, 只依赖标准库, 协议以及 Fabric 链码 SDK 和接口所需的消息类型. |

依赖检查解析全部生产 Go 源文件的导入, 包括当前平台和构建标签未选中的文件.

许可通道 `authchannel` 由 `AMsp`, `BMsp`, `CMsp` 各运行一个 Peer. `TMsp` 提供 T 的客户端身份. `OrdererAMsp` 至 `OrdererDMsp` 构成 4 节点 SmartBFT. 三 Peer 安装相同 CCaaS 包并连接 `chaincode:9999`, 普通事务按 `OutOf(2)` 业务组织背书. Peer 与 Orderer 启用 TLS, 共享 CCaaS 位于实例私有网络.

## 2 部署与链上登记

管理主体 `Management` 由 `organization` 和 `subjectDigest` 标识. 前者为合法记录标识, 后者为 64 位十六进制摘要. 本次部署分别取组织 MSP ID 和证书 DER 的 SHA-256. 装配端从管理证书构造登记, 链码独立从调用身份取值, 两项均须匹配. 通道和链码名由 Fabric 适配器定义, 部署时经 `GRAD_CHANNEL` 绑定链码允许的通道.

`Initialize` 读取部署预置 T 根, 仅接受绑定的 TMsp 和证书 DER 哈希, 按 `protocol.RootModes()` 的固定顺序写入根记录及两种授权模式. 签发场景按 `Task.RootIssuer` 返回的 DID 选择签名钱包. 登记任务和核验路径通过 `Root.AuthorizedIssuer` 同时检查模式许可, 资源所有者与签发规则. 未知模式, 未启用模式及空签发者均拒绝. 所有调用先经 Fabric 通道身份校验. 合约查阅 MSP 与证书指纹确定实际调用角色.

| 操作 | 资格与状态 |
| --- | --- |
| `RegisterDomain`, `CertifyDomain`, `RevokeCertification`, `SetDomainStatus` | T 提交 `{domain, registrarIdentity}` 原子登记域与初始注册机构, 后续身份登记核验该机构及所属域的活跃态. T 管理当前域认证及域状态. 认证内的签发者及版本须已登记. |
| `SetDomainAuthority` | 本域管理员为采购作用域绑定已登记且有效的本域主体. |
| `RegisterIdentity`, `SetIdentityStatus`, `RotateKey` | 本域注册机构登记与更新身份状态, 自暂停返回 `STATE_CONFLICT`, 绑定的管理证书发起换钥, 应用密钥版本递增 1. |
| `ProposeIdentityLink`, `ApproveIdentityLink`, `RevokeIdentityLink` | 源域和目标域注册机构分别批准同一关联摘要. 读取时再检查两端版本, 状态, 域认证及期限. 任一端的活跃管理员或注册机构可撤销关联. 关联到期不影响独立的采购授权. |
| `RegisterCredential`, `RevokeCredential` | 域身份签发机构登记签发 JWT 的摘要, 主体及签发者版本与期限. |
| `RegisterTask`, `CancelTask` | 发起域管理员登记或取消任务. 多跳由 A 登记, 单跳资源预授权由 B 登记. C 的资源所有者来自当前作用域配置. 根签发者与首跳受托者相同返回 `PATH_INVALID`. |
| `RegisterGrant` | 签发者提交 ES256 签名, 账本核对根规则, 祖先约束及状态. |
| `SuspendGrant`, `ResumeGrant`, `ReplaceGrant` | 原签发者按修订号更新. 改派在一个交易中撤销原记录并登记新记录. |
| `RevokeGrant` | 签发者, 受托者, 根签发者或资源所有者. |

变更用 `expectedRevision` 校验竞争覆盖, 提交时还由 Fabric MVCC 校验读集版本. 公开读取 `Read(key)` 允许 `root`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`. 仅根记录可省略 ID, 非根登记空 ID 返回 `INVALID_SCHEMA`. 账本读故障返回 `STATE_UNAVAILABLE`. `GetHistoryForKey(key[, before])` 返回不超过 256 KiB 的 `entries` 页, 含交易 ID, 秒级时间, 原记录 JSON 和删除标志. 首次取最近一页, 页内按提交先后排序. 以响应的 `before` 交易 ID 取严格更早的一页并前置到已读记录, 末页省略游标. 未找到该交易时返回 `INVALID_SCHEMA`. 所有变更事务发送 `RegistryChanged` 及变更对象列表. Gateway 同步提交写事务并等待提交确认.

登记值最多为 256 KiB 减 256 字节, 为历史条目, 游标和响应封装保留空间. 任务登记前按取消后的状态与修订号检查大小. 委托登记与替换在写入前试读完整快照并按域, 身份和委托的最大修订号校验返回预算. 活跃路径上任务取消与委托过期同时成立时返回 `TASK_CANCELLED`. 委托已失效或路径读取失败时保留各自错误.

### 2.1 前台会话

`mise run build` 使用 Go 1.27.5 构建主程序与 Linux arm64 链码. `mise run test` 运行离线测试和包边界检查. `mise run demo` 构建后执行 `./build/grad up --open`, 请求打开本机浏览器. 直接执行 `./build/grad up` 或打开失败时提供含操作凭据的本机入口. `up --ephemeral` 与 `--open` 互斥, 只做双模式验证. `mise run exp` 调用 `grad exp` 在独立环境运行实验.

工作区内互斥执行一次会话. 每次生成独立目录, 钱包, MSP 与创世块, 使用本次构建的链码. 通过进程环境传入 Compose 项目名, 端口与资源标签. 各组织安装后批准同一链码定义, 向三 Peer 发送提交请求. 服务就绪前不交给演示或实验调用方.

### 2.2 停机与回收边界

前台演示按 Ctrl+C 停止. 正常结束, 取消或失败都会尝试释放资源, 同时报告业务与回收错误. 仅删除匹配工作区, 名称, 临时属性和分配标识的托管 Docker 资源及本次会话目录. `mise run clean` 只处理本工作区已中断的临时会话, 拒绝接管活动会话, 不追随重定向路径, 不删除历史命名实例或旧演示目录.

`workspace.Root.NewRunDirectory` 在固定的 `.local/experiments/` 下为每次运行创建独立的 `run-*` 子目录. 核对输出路径的符号链接和挂载关系后再分配实验实例. 报告在实例回收后保留.

## 3 协议材料与测试向量

T 先生成应用身份, 将公开根记录提供给链码和验证方. 每次会话单独部署, 不复用旧账本和密钥.

实验换钥时, 所属域先检查登记, 生成新密钥和 DID 文档. 用原管理身份和修订号提交 `RotateKey`, 成功后保存新密钥. 旧凭证和旧委托失效, 后续使用新凭证须显式签发. 提交或本地写入失败时终止本轮, 不自动恢复.

协议载荷上限 256 KiB. 生成端对紧凑 JWS, 带披露的出示和追加 KB-JWT 后的最终字节数分别检查, 超限返回 `INVALID_SCHEMA`. JSON 摘要使用去除空白, 顺序固定且保留整数精度的规范字节, SHA-256 输出 64 个小写十六进制字符. 应用公钥为 P-256 SEC 1 未压缩点小写十六进制, DID 文档可公开其 EC JWK. 私钥以 P-256 定宽标量保存于域内. 账号承诺对 `purpose=account-commitment`, `domainId`, `localAccountId`, `salt` 的规范 JSON 求摘要, 盐至少 16 字节, 只有承诺上链.

did:web 验证解析结果的摘要, 文档 ID, 应用密钥 ID, P-256 公钥及对应的 `assertionMethod` 或 `authentication` 用途. 本机端点以 `127.0.0.1%3A<port>` 表示带端口的 DID 主机. T 根从预置副本加载. HTTP 解析器将 401 和 403 映射为 `UNAUTHORIZED`, 将 503 映射为 `STATE_UNAVAILABLE`. 其余域和主体使用 `/.well-known/did.json` 或 `/subjects/<actor>/did.json`.

| 材料 | 签名类型与锚定 |
| --- | --- |
| 域认证 | `vc+jwt`, 由 T 签发, 包含域, 签发者版本, 允许声明和有效期. |
| 企业身份 | `vc+sd-jwt`, 域签发者签名, 账本只锚定 issuer-signed compact JWT. 证明内携带可选披露和持有者 P-256 JWK. |
| 委托 | `grad-delegation+jwt`, 签发者签名, 绑定任务摘要, 父 ID/摘要, 两端凭证, 区间和权限约束. |
| 持有者绑定 | `kb+jwt`, 叶子持有者签名, 绑定 `nonce`, `aud`, `iat`, `challengeId`, `requestHash`, `chainHash`, `sd_hash`. |

凭证固定 `@context` 为 `["https://www.w3.org/ns/credentials/v2",{"@vocab":"https://grad-auth.example.test/vocab#"}]`. 披露串为无填充 base64url 编码的 `[salt, claimName, claimValue]`, 披露摘要为其原字符串的 SHA-256 无填充 base64url. `domain` 与 `role` 为采购核验必需, 其他声明按需披露. 域资格收缩后, 披露被移除的声明返回 `ISSUER_SCOPE_INVALID`. 缓存键绑定材料摘要, 算法, 密钥 ID 与版本及公钥.

### 3.1 编码向量

| 输入 | 预期结果 |
| --- | --- |
| ` { "z":2,"a":9007199254740993 } ` | `{"a":9007199254740993,"z":2}`. |
| `{"a":1,"a":2}` | `INVALID_SCHEMA`. |
| 32 个全零字节的 nonce | `AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA`. 加入 `=`, 换行或非零尾部填充位均拒绝. |
| 金额父上限 `100000`, 子上限 `120000` | `DELEGATION_EXPANSION`. |
| 父角色集合 `["buyer","delegate"]`, 子角色 `eq="buyer"` | 子约束允许. |
| P-256 零值私钥标量或 `04` 后接 64 个零字节的公钥 | `INVALID_SCHEMA`. |

## 4 网关执行与审计

`framework.Store` 仅要求 `PutChallenge`, `Challenge`, `CommitAccess` 和 `RecordDecision`. 采购网关负责记录日志和提供事件查询, 采购存储负责管理查询及风险调整. 事务内风险读取仍在 `CommitAccess` 中完成.

### 4.1 原生协同核验

C 使用 `EvaluateTransaction("VerifyChainState", leafGrantID, nowUnix)` 读取一次交易模拟快照. 合约由叶子沿父路径读取并返回按根到叶排序的委托, 关联任务, 身份/凭证, 域资格和 T 根. 快照中的 `authorities` 只包含资源域在本任务 `authorityScope` 下的权威, 以及域授权模式下委托域在该范围的权威. 通过 `Read(domain/<id>)` 读取完整配置. 区间采用 `[nbf, exp)`. 已取消的任务返回 `TASK_CANCELLED`. 委托要求签发者与受托者不同. 父路径无效返回 `ANCESTOR_INACTIVE` 和失败对象 ID, 旧密钥版本返回 `KEY_VERSION_STALE`. 底层读失败返回 `STATE_UNAVAILABLE`, 缺失或无效的域和凭证按对应拒绝码处理.

后台监听 C Peer 的 `ChaincodeEvents`. 收到登记事件后清空状态, 验签及以 DID 和文档摘要为键的文档缓存. 文档缓存按密钥 ID 复用已解析的 P-256 公钥. 每次命中仍核对当前登记公钥和本次请求的用途. 断流清空并直查, 重连从最后观察到的区块重读. 验签缓存只跳过已核对 ES256 的静态计算, 实际披露, 路径和时点仍重新核验.

### 4.2 最终事务与审计

SQLite 文件按域分开, 启用 WAL, busy timeout 和 `BEGIN IMMEDIATE`. 锁内读取可信时钟和任务风险, 核对未消费挑战, 评估证据有效期与原报价, 由框架调用策略和约束检查. SQLite 适配器通过 `WithBusiness` 把本次事务绑定给业务处理器. 框架只接收业务事实和一次写入操作. 插件在锁内准备业务事实, 框架裁决通过后才执行写入. 通用回执与挑战, 决策及业务写入同时提交. 锁定报价来自 P1 80000 分, P2 120000 分, 有效期 30 秒. `ELEVATED` 只询价, `BLOCKED` 禁止询价和下单. 同次事务记录挑战消费, 订单或报价和决策. 协议字段 `idempotencyKey` 对应 SQLite 列 `idem`. `access_receipts` 主键为 `(actor, task, action, idem)`, `orders` 唯一键为 `(actor, task_id, action, idem)`. 相同键和摘要复用订单, 同键异摘要返回 `IDEMPOTENCY_CONFLICT`. 新挑战下的同键同摘要重试先返回原回执, 即使随后升高风控或报价过期. 报价 ID 的唯一索引保证一张报价只产生一笔订单.

业务写入可以省略回执. 非空回执必须是合法 JSON 且可随决策编码返回. 若校验失败, 回滚本次业务和新增幂等记录, 消费挑战, 写入 `STATE_UNAVAILABLE` 决策并报告 `INVALID_RECEIPT`. 幂等行中的回执或业务事实损坏时, 不再次执行业务, 原记录保留供核对. 即使没有回执, 也要在提交前检查包括业务事实在内的完整成功响应. 拒绝决策无法编码或超限时省略扩展业务事实, 保留原拒绝原因并消费挑战. 策略或业务拒绝也只返回拒绝决策, 不返回已回滚的业务回执. HTTP 响应在发送状态码前编码, 编码错误报告 503.

采购处理器在同一事务中将决策的请求摘要写入 `orders.request_hash` 和 `access_receipts.receipt` 内的 `requestHash`. 首次成交和幂等重放都要求原始回执可解码, 摘要为 64 位小写十六进制 SHA-256 值且与本次决策一致. 网关不补写或覆盖回执摘要. 旧回执缺少摘要时按异常回执处理, 原订单仍可在审计中核对.

`list_catalog` 的工具消息内容直接编码为 JSON 商品数组, 与 Web 的 `GET /api/state` 响应中 `catalog` 的值相同. 名称和分辨率只用于选品, 不参与请求签名或修改报价格式. C 按商品 ID 和数量锁定总价.

| `productId` | `name` | `resolution` | `unitPriceCents` (分) |
| --- | --- | --- | --- |
| P1 | 标准显示器 | 1920x1080 | 80000 |
| P2 | 专业显示器 | 3840x2160 | 120000 |

委托签名覆盖约束键的来源前缀. `request.quantity` 读取请求属性, `disclosed.department` 读取叶子身份凭证的已验签披露, `business.amount` 读取实际支出金额. 任一来源缺值或值类型不匹配均拒绝. 询价支出为零, 下单金额来自原报价.

通过凭证与持有者绑定验证后才记录 `actor`. 未验证的拒绝及缺少 `requestHash` 的旧拒绝不展示主体. 决策保存主体, 任务, 动作, 规范码与失败对象, 委托 ID, 请求和路径摘要, 风险及插件提供的 `business` 事实, 缓存命中与阶段耗时. `verifiedDisclosures` 记录验签和持有者绑定通过后的披露字段名. 早期拒绝和已有历史记录可能没有该字段的值. `blockNumber` 为缓存监听器在读取时最近观测到的登记事件区块, 直查路径可能没有该字段. 采购审计中的 `business.total` 记录报价总额, 单位为分. 审计省略超长标识与原因. `stateRead` 表示是否进入状态核验, 为假时不将 `cacheHit=false` 解释为缓存未命中. 旧记录可能没有该字段. `transactionMillis` 截至写入决策前, Exp-4 的 `committed_transaction_ms` 还包括审计写入和提交. 页面按任务读取最近至多 200 条决策, 总预算 128 KiB. 单条历史记录的可选业务事实或披露字段超出整页预算时, 只省略可选字段, 存储原文仍保留. 订单历史以独立的只读查询读取.

买家域读取本地路径和公开材料, 通过场景选定的 `Access` 申请挑战并提交持有者绑定的证据. 钱包私钥不交给操作端, 验证域或模型. 实验可为同一出示流程选择单独的网关与存储.

## 5 HTTP 接口

`internal/accesshttp.Register` 将同一对挑战和准入路由挂到场景的 HTTP 服务. 通用网关返回 `decision` 和成功时的 `receipt`. 采购适配器把回执编码为 `quote` 或 `order`. 两种端点均用协议错误码确定 HTTP 状态并返回已提交的拒绝决策.

| 接口 | 入参与响应 |
| --- | --- |
| `POST /auth/challenges` | `actor`, `taskId`, `aud`, `requestHash`. 采购场景要求主体专用 Bearer 凭据. 生成 30 秒有效的 `challengeId` 和 32 字节 nonce. |
| `POST /access/execute` | 请求, 任务, 挑战 ID, 叶子出示, 祖先凭证, 签名授权路径及域认证. 成功时返回决策和报价或订单. 已放行但原始订单回执无法核对时返回 HTTP 503, 保留 `decision` 的 `ALLOW`, 省略 `order`. |

| `GET /.well-known/did.json`, `GET /subjects/{actor}/did.json` | 公开 DID 文档. |
| `GET /health` | 只返回当前监听的域名, 不用于确认身份或修复材料. |

访问请求使用 `aud` 表示受众. 以下为协议字段往返样例, 未知字段如 `audience` 返回 `INVALID_SCHEMA`.

```json
{"action":"read","attributes":{"quantity":1},"aud":"C","idempotencyKey":"k","resource":"record","taskId":"t"}
```

会话内通过 C 的只读端口查询事件和审计. 最近事件最多 256 条. 实验通过 `OrderCount` 核对订单总数, `OrdersForTask` 查询任务的全部原始订单, `DecisionByID` 读取指定完整决策. 这些查询不受页面上限影响. 读取失败可保留已读到的成交事实, 不得将部分结果用作无成交的证据.

B 在进程内为一轮模型采购绑定任务和 B1 钱包. 启动时通过 `BuyerAssignment` 读取有效持有者和额度. 模型只能提交下表中的 JSON 对象, 不传主体, 任务, 数量或权限.

| 函数 | 全部参数 | 约束 |
| --- | --- | --- |
| `list_catalog` | `{}` | 返回第 4.2 节的商品数组. |
| `request_quote` | `{"productId":"P1"}` | 商品必须在目录内, 数量固定为 1. |
| `create_order` | `{"quoteId":"<本轮报价 ID>"}` | 只接受本轮核实过的报价. 以原报价提交, 由 C 独立判定是否超额. |

参数越界或报价不属于本轮时返回 `TOOL_REJECTED`, 不产生 C 的拒绝审计. 首次提交锁定报价, 仅已成交的相同报价可复用回执. 受控实验只开放后两个函数, 限定商品和一次成功询价.

B 在交付精简结果前按任务, 操作及钱包签署的请求摘要核对 C 的决策. 通过持有者验证时还核对钱包 DID, 成功时核对商品, 数量, 金额和回执标识. 早期拒绝按本次响应关联, 未验证的主体, 披露和决策摘要保持为空. 模型只接收目录或报价要点. 下单或拒绝后结束调用, 控制台显示经核对的结果. 运行步骤的 `requestHash` 来自 B 发出的请求, 可在 C 响应中断时与订单历史核对. 无法确认已发订单则标记 `UNCONFIRMED`, 本轮停止询价和下单, 不自动重试.

事件记录包含交易 ID `txId`, Fabric 区块号 `block`, 对象类型 `kind`, 对象 ID `id`, 状态 `status` 和 C 网关完成缓存失效时的 Unix 纳秒时间 `observedUnixNs`. 缓冲保存在 C 网关内, 事件流重连时可能再次观测到同一交易.

采购模块限定 `NORMAL`, `ELEVATED` 和 `BLOCKED`. 查询或准入事务未读取到该任务的风险行时使用场景默认值 `NORMAL`, 读取失败直接报错. 采购策略拒绝使用 `code=POLICY_DENIED`, 并在 `reason` 提供 `AMOUNT_LIMIT_EXCEEDED`, `QUOTE_EXPIRED`, `TASK_RISK_ELEVATED` 或 `TASK_RISK_BLOCKED` 等原因. 委托状态拦截使用 `ANCESTOR_INACTIVE`, 失败对象为对应委托, 原因是其链上状态. Fabric 链码错误文本以 `CODE: OBJECT: REASON` 传递带原因的拒绝.

### 5.1 本地演示控制台

`Instance.Ports()` 仅包含 T/A/B/C 四个协议域. 演示使用独立的 `127.0.0.1:<HTTPBase+4>` 控制台端口. 临时验证和实验不启动控制台.

分配网络前检查 `LLM_BASE_URL`, `LLM_MODEL`, `LLM_API_KEY`. 按键优先取进程环境, 包括显式空值. 缺项从根目录至多 1 MiB 的 `.env` 读取首次赋值, 不执行脚本. 基础地址须为 HTTP 或 HTTPS, 不含凭据, 查询串, 片段和末尾的 `/chat/completions`. 不预先请求模型. 配置检查不适用于无界面验证和默认实验.

前台进程为每域装配本域 SQLite, 管理身份和本机监听端口. 场景通过 `procurement.Client` 调用管理操作, 域端口不提供通用管理路由. 前三组实验通过 HTTP 访问 C 的挑战和准入接口, 独立核对原始订单. 安全实验还核对决策历史, 撤权实验在计时结束后查询. 性能实验使用未登记为业务主体的 C 组织 User4 读取账本, 使用独立磁盘 WAL SQLite 数据库提交测量请求. 每个配置直接读取本次存储中对应任务的原始订单, 包括预热期和早于最近 200 笔的记录. 任一被拒报价出现订单或查账中断均使本次测量失败.

委托状态请求交给 C 定位签发域. 若签发域是 C, 复用定位时的登记. 其他签发域只读一次本域委托登记, 同时核对归属并取得 `expectedRevision`. 错域或修订冲突时拒绝提交.

引导执行一次 `Bootstrap`. T 初始化并原子登记各域与注册机构, 各域登记持有者并签发身份材料. 接收方校验锚点和公开材料. A 和 C 设置采购权源, A 与 B 双端确认关联. 会话默认仅有 B1, 批次含 Exp-2 或 Exp-3 时增加 B2.

链上确认后逐跳交付签名委托. 接收方核对登记和摘要, 最终买家从本地材料和有效路径快照建立出示路径. 仅当已确认的锚点暂不可见时执行有界等待. 提交结果未知时不重投. 多跳注册可能只完成部分步骤, 重新演练须用新任务.

登记任务前按 256 KiB 上限检查内置采购钱包的完整出示包预算. 计入任务 ID 和权限的 JSON 字节, 以及各跳签名中重复字段的 base64url 编码开销. 为各跳的其他签名字段预留 1280 字节, 为请求, 任务元数据, 认证, 凭证和持有者绑定共预留 12 KiB. 超出预算返回 `INVALID_SCHEMA`, 不占用任务 ID. 实际报文仍受协议上限约束.

单跳资源预授权由 B 登记任务, 其余由 A 登记. `RegisterTask` 原子检查唯一性. 委托和改派由 A 从本域钱包核对调用者的签发角色. 改派仅用于实验与测试. 从原买家路径确定源委托及其修订号, 链码原子执行撤销与新授权登记. 新授权的范围, 剩余深度及时间窗不可超过被替换委托. 正常风险继承原时间窗. 风险升高或阻断时, 生效时间取原起点与签发时刻的较晚者, 截止时间取原截止与签发时刻加 10 秒的较早者. 读取风险失败时停止签发. C 仍按访问时的状态独立准入, 到达截止秒返回 `GRANT_EXPIRED`. 操作 ID 仅用于派生委托标识. 已成交订单仍按幂等键和请求摘要返回原回执.

| 接口 | 入参与响应 |
| --- | --- |
| `GET /`, `GET /static/app.css`, `GET /static/app.js` | Go 二进制内嵌的原生页面和静态资源. 同源静态白名单还包含 `ibm-plex-sans.woff2` 和 `ibm-plex-sans-LICENSE.txt`. |
| `GET /api/state` | 公开的实例与端口, 商品目录及主体映射 `actors`. |
| `GET /api/tasks/{id}` | 当前任务, 到期时间, 风险, 委托链, 关联的 `events` 和 `evidence`. C 按任务筛选最新至多 200 条决策 (同时受 128 KiB 预算限制). 每项保留 `decision`, 只有核实放行与原订单后才附 `order`. 幂等重试保留各次决策, 同一订单只附一次. |
| `POST /api/grants/{id}/status` | `status` 取 `ACTIVE`, `SUSPENDED` 或 `REVOKED`. |
| `POST /api/tasks` | `id`, `mode` 和 `maxCents`. 路径固定为根签发者到 A1, B0, B1 三跳. 任务 ID 最多 236 个 UTF-8 字节, 超长以及 `.` 或 `..` 返回 `INVALID_SCHEMA`. 重复任务 ID 返回 `STATE_CONFLICT`. |
| `POST /api/tasks/{id}/risk` | `risk` 取 `NORMAL`, `ELEVATED` 或 `BLOCKED`. |
| `GET /api/demo/agent` | 返回 `available`, 模型名 `model`, 下次运行标识 `nextRunId` 及当前或最近一轮 `run`. |
| `POST /api/demo/runs` | 用 `runId`, `taskId`, `goal` (1 至 300 个字符) 申请运行. B 从有效委托读取单笔额度, 不从目标解析权限. 受理后返回运行状态. |
| `POST /api/demo/runs/{id}/cancel` | 请求体为 `{}`. 仅停止对应运行, 重复取消返回其状态. 本页发起采购后, 启动回执或后续状态查询确认 `taskId`, `runId` 和 B1 均匹配且仍在运行时, 操作者可取消. 整页刷新后不能取消旧页面或其他页面发起的运行. 取消不撤销已经发出的订单. |

写操作要求 `application/json` 和控制台专用 Bearer 凭据. 通过 `./build/grad up` 获得会话地址, 浏览器读取并移除地址片段后在会话内提交凭据. 会话同时记录首次响应中的分配标识, 页面重载后仍核对该标识. 端口被其他分配复用时清除旧会话. 若请求带有 `Origin` 或 `Sec-Fetch-Site`, 其值须分别为当前回环服务源和 `same-origin`. 凭据缺失, 无效和跨站来源均返回 HTTP 403 和 `UNAUTHORIZED`. 管控成功返回 `code: ALLOW`, 新建任务返回对应 `grantId`. 创建和采购接口拒绝额外参数, 如 `actor`, `target`, `depth` 或 `quantity`, 返回 HTTP 400 和 `INVALID_SCHEMA`. 页面先创建授权, 再用该任务 ID 及当前有效的运行标识启动 B1. 工具由 B1 调用.

控制台通过进程内接口请求 B 查询, 启动与取消运行. B 受理时原子消费运行标识, 仅当前或最近一轮同标识同参数可重发. 异参和旧标识返回 409 与 `RUN_CONFLICT`, 即使实例繁忙也先检查冲突. 仅持下一有效标识且实例忙时返回 409 与 `RUN_BUSY`. 运行器不可用返回 503. 运行标识不能代替操作者凭据.

`run` 返回 `runId`, `taskId`, `actor`, 运行状态 `status` (`running`, `completed`, `failed`, `timeout`, `cancelled`), 可选失败阶段 `stage` 及 `steps`. 每步记录工具名 `tool`, 结果 `code` 和已确认的 `productId`, `quoteId`, `requestHash` 或 `execution`. 步骤内的 `execution` 携带已核实的网关决策和回执. 运行状态与订单是否成交分别记录. 每轮最多 2 分钟和 12 次函数调用, 单次模型响应上限 1 MiB. 按调用 ID 回传结果, 模型可无订单结束. 模型故障标明失败阶段. 取消后不再发起新调用, 已提交的下单请求自提交起最多等待 15 秒且不超过本轮截止时间. 保留已确认的事实, 未确认时须按摘要查账. 重启服务不恢复对话. `B-AGENT` 日志不含密钥, 目标或对话.

每次采购均创建新任务. 金额按十进制文本校验到分, `maxCents` 在 1 至 9007199254740991 分之间. 创建时拒绝超出范围的输入, 详情读取拒绝无法准确表示的金额上限. 采购目标去除首尾空白后按 Unicode 码点计数. 本页只跟踪当前采购步骤, 在运行时约每秒串行读取 B 的进度, 按 `taskId`, `runId` 和 B1 核对归属. 终态不回退. 分配变更时清除旧会话和本轮数据. 同分配查询失败保留已确认的证据并提示.

`run.result` 表示本轮的采购结论. 既无网关结果也无待确认订单时省略. `index` 是对应工具步骤在 `steps` 中从 0 开始的下标. `state` 取 `quoted` (已报价), `approved` (已成交), `denied` (已拒绝) 或 `pending` (下单待核对). 取消和成交可以同时出现.

B 按实际选中的本轮报价核对订单, 拒单附带的商品事实也须与原报价一致. 下单回执不全或响应丢失时, 演示服务按任务, 买家, 报价与钱包原始请求摘要向 C 核对. C 按原报价重建请求, 核对幂等键, 摘要, 数量, 金额与成交时间. 仅唯一匹配的有效证据可将待核对更新为已成交或已拒绝, 对应证据放在 `result.reconciled`, 原步骤仍为 `UNCONFIRMED`. 查询失败, 证据冲突或缺少钱包原摘要时保持待核对. 页面不自行拼接审计记录, 不回退已确认结论, 不重发未知下单, 不复用原委托自动启动. 决策的 `blockNumber` 和登记事件的 `block` 分开呈现.

每轮授权只由页面启动一次. 只读步骤展示 B1 的动作, 证据区核对本轮结果. 单任务控制台不提供手动询价, 手动下单, 全局历史分页或活动推送.
