# 系统实现契约

[系统设计](DESIGN.md)定义身份信任, 两种根授权与安全目标. 本文给出单模块原型的接口与编码契约.

## 1 技术栈与模块边界

根 `go.mod` 使用 Go 1.27. `cmd/grad` 装配 Fabric Gateway, SQLite 存储, OPA 策略和 HTTP/MCP. `cmd/chaincode` 为 Linux arm64 CCaaS 服务入口. `internal/protocol` 只依赖标准库和 go-jose, 定义规则及线协议. `internal/chaincode` 消费协议类型与 Fabric shim. `internal/service` 通过窄接口访问持久化, 账本及策略, 适配器向内引用领域类型. `internal/web` 仅依赖标准库, `internal/protocol` 和 `internal/service`.

许可通道 `authchannel` 由 `AMsp`, `BMsp`, `CMsp` 各运行一个 Peer. `TMsp` 提供 T 的客户端身份. `OrdererAMsp` 至 `OrdererDMsp` 构成 4 节点 SmartBFT. 三 Peer 安装相同 CCaaS 包并连接 `chaincode:9999`, 普通事务按 `OutOf(2)` 业务组织背书. Peer 与 Orderer 启用 TLS, 共享 CCaaS 位于实例私有网络.

## 2 部署与链上登记

`Initialize` 读取部署预置 T 根, 仅接受绑定的 TMsp 和证书 DER 哈希, 写入根记录和两种授权模式. 所有调用先经 Fabric 通道身份校验. 合约查阅 MSP 与证书指纹确定实际调用角色.

| 操作 | 资格与状态 |
| --- | --- |
| `RegisterDomain`, `CertifyDomain`, `RevokeCertification`, `SetDomainStatus` | T 登记域, 管理当前域认证及域状态. 认证内的签发者及版本须已登记. |
| `SetDomainAuthority` | 本域管理员为采购作用域绑定已登记且有效的本域主体. |
| `RegisterIdentity`, `SetIdentityStatus`, `RotateKey` | 本域注册机构登记与更新身份状态, 绑定的管理证书发起换钥, 应用密钥版本递增 1. |
| `ProposeIdentityLink`, `ApproveIdentityLink` | 源域和目标域注册机构分别批准同一关联摘要. 读取时再检查两端版本, 状态与期限. |
| `RegisterCredential`, `RevokeCredential` | 域身份签发机构登记签发 JWT 的摘要, 主体及签发者版本与期限. |
| `RegisterTask`, `CancelTask` | A 域管理员登记任务, C 的资源所有者来自当前作用域配置. |
| `RegisterGrant` | 签发者提交 ES256 签名, 账本核对根规则, 祖先约束及状态. |
| `SuspendGrant`, `ResumeGrant`, `ReplaceGrant` | 原签发者按修订号更新. 改派在一个交易中撤销原记录并登记新记录. |
| `RevokeGrant` | 签发者, 受托者, 根签发者或资源所有者. |

变更用 `expectedRevision` 校验竞争覆盖, 提交时还由 Fabric MVCC 校验读集版本. 公开读取 `Read(key)` 允许 `root`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`. `GetHistoryForKey(key)` 输出交易 ID, 时间, 值与删除标志. 所有变更事务发送 `RegistryChanged` 及变更对象列表. Gateway 同步提交写事务并等待提交确认.

## 3 协议材料与测试向量

协议载荷上限 256 KiB. JSON 摘要使用去除空白, 顺序固定且保留整数精度的规范字节, SHA-256 输出 64 个小写十六进制字符. 应用公钥为 P-256 SEC 1 未压缩点小写十六进制, DID 文档可公开其 EC JWK. 私钥以 P-256 定宽标量保存于域内. 账号承诺对 `purpose=account-commitment`, `domainId`, `localAccountId`, `salt` 的规范 JSON 求摘要, 盐至少 16 字节, 只有承诺上链.

did:web 验证解析结果的摘要, 文档 ID, 应用密钥 ID, P-256 公钥及对应的 `assertionMethod` 或 `authentication` 用途. 本机端点以 `127.0.0.1%3A<port>` 表示带端口的 DID 主机. T 根从预置副本加载. 其余域和主体使用 `/.well-known/did.json` 或 `/subjects/<actor>/did.json`.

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

### 4.1 原生协同核验

C 使用 `EvaluateTransaction("VerifyChainState", leafGrantID, nowUnix)` 读取一次交易模拟快照. 合约由叶子沿父路径读取并返回按根到叶排序的委托, 关联任务, 身份/凭证, 域资格和 T 根. 区间采用 `[nbf, exp)`. 父路径无效返回 `ANCESTOR_INACTIVE` 和失败对象 ID, 旧密钥版本返回 `KEY_VERSION_STALE`.

后台监听 C Peer 的 `ChaincodeEvents`. 收到有效提交的登记事件后清空状态和验签缓存. 断流清空并直查, 重连从最后观察到的区块重读. 验签缓存只跳过已核对 ES256 的静态计算, 实际披露, 路径和时点仍重新核验.

### 4.2 最终事务与审计

SQLite 文件按域分开, 启用 WAL, busy timeout 和 `BEGIN IMMEDIATE`. 锁内读取可信时钟和任务风险, 核对未消费挑战, 评估证据有效期与原报价, 用嵌入式 Rego 定案. 锁定报价来自 P1 80000 分, P2 120000 分, 有效期 30 秒. `ELEVATED` 只询价, `BLOCKED` 禁止询价和下单. 同次事务记录挑战消费, 订单或报价和决策. 唯一键 `(actor, task_id, action, idempotency_key)` 令相同摘要复用订单, 同键异摘要返回 `IDEMPOTENCY_CONFLICT`.

决策保存主体, 任务, 动作, 放行码与失败对象, 委托 ID, 请求和路径摘要, 风险及授权金额, 缓存命中与阶段耗时. `blockNumber` 为缓存监听器在读取时最近观测到的登记事件区块, 直查路径可能没有该字段. 订单详情和报价凭证可经各自授权边界复核.

## 5 HTTP 接口

| 接口 | 入参与响应 |
| --- | --- |
| `POST /auth/challenges` | `actor`, `taskId`, `aud`, `requestHash`. 生成 30 秒有效的 `challengeId` 和 32 字节 nonce. |
| `POST /access/execute` | 请求, 任务, 挑战 ID, 叶子出示, 祖先凭证, 签名授权路径及域认证. 返回决策, 允许时附报价或订单. |
| `GET /risk/{task}`, `PUT /risk/{task}` | 通过实例管理令牌读取或提交 `{"risk":"ELEVATED"}` 等等级. |
| `GET /decisions`, `GET /orders` | 通过实例管理令牌读取决策与订单. |
| `GET /events` | C 域只读接口. 使用实例 `ADMIN` Bearer 令牌, 返回按观测顺序排列的最近 256 条登记变更 JSON 数组. 无观测时返回 `[]`. 令牌缺失或无效时返回 HTTP 403 和 `UNAUTHORIZED`. |
| `GET /.well-known/did.json`, `GET /subjects/{actor}/did.json` | 公开 DID 文档. |
| `PUT /materials/grants/{grant}` | 实例管理令牌保护的委托材料交付. 接收域核对签名原文与账本摘要后写入本地钱包. |
| `POST /mcp` | A/B 标准 Streamable HTTP 入口和角色 Bearer 鉴权. |

`GET /events` 中每个元素包含交易 ID `txId`, Fabric 区块号 `block`, 对象类型 `kind`, 对象 ID `id`, 状态 `status` 和 C 网关完成缓存失效时的 Unix 纳秒时间 `observedUnixNs`. 缓冲保存在 C 进程内, 事件流重连时可能再次观测到同一交易.

拒绝响应只返回规范码及可公开的失败对象标识. 工具调用流程和角色详见 [MCP 接入](AGENT.md).

### 5.1 本地演示控制台

实例预留 5 个连续 HTTP 端口. `Instance.Ports()` 仅包含 T/A/B/C 四个协议域. 持久化实例使用 `127.0.0.1:<HTTPBase+4>` 提供控制台, `grad up` 核对 `GET /health` 返回的 `X-Grad-Instance` 并输出可访问地址. 临时实例跳过控制台探活和监听.

| 接口 | 入参与响应 |
| --- | --- |
| `GET /`, `GET /static/app.css`, `GET /static/app.js` | Go 二进制内嵌的原生页面和静态资源. |
| `GET /api/state` | 实例连接信息, 域与主体, 任务与委托树, 近期决策和订单, Fabric 事件及活动. 读取失败的分区通过 `issues` 标明, 可用分区仍返回. |
| `GET /api/stream` | SSE `activity` 事件, 最近 64 条活动及后续广播. 每 20 秒发送心跳. 服务退出时主动断流. |
| `POST /api/grants/{id}/status` | `status` 取 `ACTIVE`, `SUSPENDED` 或 `REVOKED`. |
| `POST /api/tasks` | `id`, `mode`, `maxCents`, `depth` 和 `target`. |
| `POST /api/tasks/{id}/replace` | A1 原子改派, 入参为 `oldActor`, `target` 和 `maxCents`. |
| `POST /api/tasks/{id}/risk` | `risk` 取 `NORMAL`, `ELEVATED` 或 `BLOCKED`. |
| `POST /api/domains/{id}/status` | 设置已登记业务域的 `status`. |
| `POST /api/actors/{id}/rotate` | 请求体为 `{}`, 使用登记主体的管理身份轮换应用密钥. T 使用预置根密钥. |

写操作要求 `application/json`. 若请求带有 `Origin` 或 `Sec-Fetch-Site`, 其值须分别为当前回环服务源和 `same-origin`. 跨站来源返回 HTTP 403 和 `UNAUTHORIZED`. 管控成功返回 `code: ALLOW`, 新建或改派返回对应 `grantId`. 活动流使用公开日志字段, MCP 接入信息限于 `mcp.json` 路径和 A1/B1/B2 端点.
