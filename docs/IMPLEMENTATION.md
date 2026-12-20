# 系统实现契约

[系统设计](DESIGN.md)定义身份信任, 两种根授权与安全目标. 本文给出单模块原型的接口与编码契约.

## 1 技术栈与模块边界

仓库使用单一 `go.mod` 和 Go 1.27. `cmd/grad` 解析命令行并调用 `internal/lifecycle`. 后者选择域拓扑, 采购场景, 策略, 存储与账本实现并装配 HTTP 服务. `cmd/chaincode` 启动 Linux arm64 CCaaS 服务. `cmd/grad-clean` 独立重置演示, 只依赖 Go 标准库和 `internal/workspace`.

| 模块 (位于 `internal/`) | 职责和依赖边界 |
| --- | --- |
| `protocol` | 签名, 凭证和委托规则. 只依赖标准库与 go-jose. |
| `framework` | 域钱包与通用准入. 仅依赖标准库与协议, 节点只用登记端口的 `Read`, 网关依赖 `VerificationState`, `Store`, `PolicyEvaluator` 和 `BusinessHandler`. `framework.Ledger` 是装配单个签名身份的端口. |
| `accesshttp` | 通用挑战与准入 HTTP, 只依赖标准库与协议. |
| `procurement` | 商品, 报价, 订单和采购委托路径. 通过场景的 `Ledger` 支持多身份提交, 不依赖 Fabric 或 OPA 实现. 采购 SQL 采用 `database/sql` 事务和 SQLite 的 `rowid`, 不直接导入驱动. |
| `demoagent`, `web` | B 域模型调用和演示控制台. 通过采购场景访问业务. |
| `fabric`, `store`, `policy` | 分别对接 Fabric Gateway, SQLite 和 OPA. 不引用采购业务. |
| `workspace` | 工作区标识, 实例目录与锁, 进程和 Docker 资源归属及回收. 仅依赖标准库. |
| `chaincode` | 登记与核验合约, 只依赖标准库, 协议以及 Fabric 链码 SDK 和接口所需的消息类型. |

依赖检查解析全部生产 Go 源文件的导入, 包括当前平台和构建标签未选中的文件.

许可通道 `authchannel` 由 `AMsp`, `BMsp`, `CMsp` 各运行一个 Peer. `TMsp` 提供 T 的客户端身份. `OrdererAMsp` 至 `OrdererDMsp` 构成 4 节点 SmartBFT. 三 Peer 安装相同 CCaaS 包并连接 `chaincode:9999`, 普通事务按 `OutOf(2)` 业务组织背书. Peer 与 Orderer 启用 TLS, 共享 CCaaS 位于实例私有网络.

## 2 部署与链上登记

`Initialize` 读取部署预置 T 根, 仅接受绑定的 TMsp 和证书 DER 哈希, 按 `protocol.RootModes()` 的固定顺序写入根记录及两种授权模式. 签发场景按 `Task.RootIssuer` 返回的 DID 选择签名钱包. 登记任务和核验路径通过 `Root.AuthorizedIssuer` 同时检查模式许可, 资源所有者与签发规则. 未知模式, 未启用模式及空签发者均拒绝. 所有调用先经 Fabric 通道身份校验. 合约查阅 MSP 与证书指纹确定实际调用角色.

| 操作 | 资格与状态 |
| --- | --- |
| `RegisterDomain`, `CertifyDomain`, `RevokeCertification`, `SetDomainStatus` | T 提交 `{domain, registrarIdentity}` 原子登记域与初始注册机构, 后续身份登记核验该机构及所属域的活跃态. T 管理当前域认证及域状态. 认证内的签发者及版本须已登记. |
| `SetDomainAuthority` | 本域管理员为采购作用域绑定已登记且有效的本域主体. |
| `RegisterIdentity`, `SetIdentityStatus`, `RotateKey` | 本域注册机构登记与更新身份状态, 自暂停返回 `STATE_CONFLICT`, 绑定的管理证书发起换钥, 应用密钥版本递增 1. |
| `ProposeIdentityLink`, `ApproveIdentityLink`, `RevokeIdentityLink` | 源域和目标域注册机构分别批准同一关联摘要. 读取时再检查两端版本, 状态, 域认证及期限. 任一端的活跃管理员或注册机构可撤销关联. 关联重试仅对有效的 `ACTIVE` 幂等成功, `PENDING` 继续审批, 窗口内已撤销返回 `STATE_CONFLICT`, 超出窗口返回 `GRANT_EXPIRED`. 引导恢复保留已过期的历史关联, 不自动续期. 关联到期不影响独立的采购授权. |
| `RegisterCredential`, `RevokeCredential` | 域身份签发机构登记签发 JWT 的摘要, 主体及签发者版本与期限. |
| `RegisterTask`, `CancelTask` | 发起域管理员登记或取消任务. 多跳由 A 登记, 单跳资源预授权由 B 登记. C 的资源所有者来自当前作用域配置. 根签发者与首跳受托者相同返回 `PATH_INVALID`. |
| `RegisterGrant` | 签发者提交 ES256 签名, 账本核对根规则, 祖先约束及状态. |
| `SuspendGrant`, `ResumeGrant`, `ReplaceGrant` | 原签发者按修订号更新. 改派在一个交易中撤销原记录并登记新记录. |
| `RevokeGrant` | 签发者, 受托者, 根签发者或资源所有者. |

变更用 `expectedRevision` 校验竞争覆盖, 提交时还由 Fabric MVCC 校验读集版本. 公开读取 `Read(key)` 允许 `root`, `domain/`, `certification/`, `identity/`, `credential/`, `task/`, `grant/`, `link/`. 仅根记录可省略 ID, 非根登记空 ID 返回 `INVALID_SCHEMA`. 账本读故障返回 `STATE_UNAVAILABLE`. `GetHistoryForKey(key[, before])` 返回不超过 256 KiB 的 `entries` 页, 含交易 ID, 秒级时间, 原记录 JSON 和删除标志. 首次取最近一页, 页内按提交先后排序. 以响应的 `before` 交易 ID 取严格更早的一页并前置到已读记录, 末页省略游标. 未找到该交易时返回 `INVALID_SCHEMA`. 所有变更事务发送 `RegistryChanged` 及变更对象列表. Gateway 同步提交写事务并等待提交确认.

登记值最多为 256 KiB 减 256 字节, 为历史条目, 游标和钱包页保留空间. 任务登记前按取消后的状态与修订号检查大小. 委托登记与替换在写入前试读完整快照并按域, 身份和委托的最大修订号校验返回预算. 活跃路径上任务取消与委托过期同时成立时返回 `TASK_CANCELLED`. 委托已失效或路径读取失败时保留各自错误.

### 2.1 本地实例管理

公开任务为 `mise run build`, `mise run test`, `mise run demo`, `mise run clean` 和 `mise run exp`. 构建使用 Go 1.27.5, 链码使用 `-trimpath -buildvcs=false` 去除构建路径和 Git 版本戳. 真实演示和实验需要 arm64 主机及 Docker Compose. 启动时准备 Fabric 3.1.5 工具与镜像. `cryptogen` 成功后才将同级临时目录改名为 `crypto`.

| 操作 | 行为 |
| --- | --- |
| `mise run demo` | 构建后执行 `./build/grad up --open`. 仅启动或恢复本工作区的持久演示 `demo`. `./build/grad up` 不打开浏览器. |
| `./build/grad down` | 停止演示的托管进程和 Fabric 服务, 保留卷和本地数据. 再次启动复用原钱包, 订单和审计历史. |
| `mise run clean` | 直接执行 `go run ./cmd/grad-clean`, 永久删除演示钱包, 账本, 订单和审计历史. 需要 Go, 系统 `ps`, Docker CLI 和可用的 Docker 服务, 不构建应用与链码, 不读取模型配置. |
| `./build/grad up --ephemeral` | 生成唯一临时名. 可追加 `--name <临时实例>` 指定或恢复临时分配, 名称不能为 `demo`. 不监听控制台, 不接受 `--open`. |
| `./build/grad scenario fault --name <临时实例>` | 在同一实例锁内运行容错探针并恢复排序节点. 探针使用资源预授权, 以 A1 为受托者. 停机前核对 A 和 C 域活跃, A1 的登记 DID, 所属域和活跃状态, 以及 C 域的采购权威. 探针不依赖 A 域采购权威, 只写入账本. |
| `./build/grad destroy --name <临时实例>` | 仅回收指定的临时分配. 必须能用原始元数据核实归属, 即使只剩 Docker 资源也不能仅凭名称删除. |

工作区标识为仓库真实根路径的 SHA-256 小写十六进制摘要前 20 位. 路径按实际目录名解析, 包含所有父目录. 指向同一目录的大小写别名共享标识, 大小写敏感卷上不同的目录保持独立. 分配 ID 为 `<工作区标识>/<实例名>/<创建时间>` 的完整 SHA-256 小写十六进制摘要, 创建时间取 `instance.json` 的 `createdAt` 并按 UTC 的 RFC3339Nano 格式编码. 演示独占 `.local/demo/<工作区标识>/`, 临时实例位于 `.local/instances/<临时实例>/`. 每次分配独立保存身份, 部署文件, 钱包, 数据库和操作凭据.

端口分配在分配锁内排除已有实例的有效预留, 再逐个尝试监听 `127.0.0.1` 的连续端口段. 每次预留 8 个 Fabric 端口和 5 个 HTTP 端口. 首选端口被占用时改选空闲段. 无关目录的元数据缺失或损坏时跳过该条记录, 不修改原目录. 启动只复用同一工作区和类型的有效分配. 若已部署的链码副本缺失, 无执行权限或与当前产物字节不同, 或原根材料无法核对, 启动失败并保留原分配. 不就地升级链码, 不自动重置.

`grad ps` 按实例名和分配 ID 盘点, 分列 HTTP 状态, 临时属性, 运行中和全部容器数. 缺少 `instance.json` 时合并显示同名资源为 `missing-metadata`. 解析失败或端口越界显示 `invalid-metadata`. 两种情况下临时属性均为 `-`. 标签可辨认但无对应本地分配的资源显示 `orphaned`. 盘点不改动实例. 命令输出失败返回非零, 已启动的实例和已提交的交易应通过盘点或审计核对. `grad inspect` 列举 A 域钱包中的业务任务, 容错探针通过 `Read(task/<id>)` 核对.

### 2.2 停机与重置边界

启动, 停机, 重置和容错演练共用 `.local/locks/` 下的实例管理锁. 等待者取得锁后重新核对锁文件身份和目标分配. 自动回收仅处理本次创建且仍由该次分配持有的临时实例. 手动 `grad serve --domain <T|A|B|C>` 在钱包与监听器存续期间持有共享锁, 停机, 销毁或重置前须先退出这些前台进程.

已有分配在冷启动, 复用健康服务, 前台分域启动, 停机或定向销毁前, 在实例锁内核对原 `network.env` 的工作区, 名称, 临时属性, 分配标识与端口. 普通启动与前台分域启动在实例锁内检查运行目录, 发现符号链接时报告路径并拒绝启动, 不沿链接打开钱包或写入运行材料. 前台启动通过核对并取得共享锁后才释放实例锁并打开钱包. 同一临时分配的任一 Docker 资源标记为持久时, 在改写部署文件, 停服务或删除前拒绝操作. 销毁在停服务后重新盘点, 只删除该分配的临时资源. 若默认演示目录丢失, `grad up` 在预留前先检查目录外的前台共享锁, 再检查带有当前工作区标记的同名托管进程, 不限定分配 ID. 前台进程未退出时提示退出方式, 存在托管进程时报告 PID. 两种情况均保留进程且不创建新预留. 若实例目录已丢失, `grad down` 只读检查本工作区同名托管进程, 容器, 网络和卷. 发现残留或查询失败时返回非零, 确认无残留时可重复成功.

仅未部署的预留可缺少 `network.env`. 重新使用或回收预留前, 先排除已发布的链码包, 服务凭据和日志, 排序节点的通道记录, 排序节点与 Peer 的入网日志, A/B/C 业务库及其 `-wal`, `-shm`, `-journal` 旁文件等部署痕迹, 并确认同一分配没有托管进程和 Docker 资源. 证据冲突或查询失败时保留现场. 只有 `grad up` 可继续首次部署. 若已写入根记录但尚未清除预留标记, 重试时核对原 T 钱包并沿用原根.

托管服务以工作区内的 `build/grad` 启动. 进程盘点核对可执行路径与完整的 `serve --name <实例名> --workspace <工作区标识> --allocation <分配 ID>` 参数. 临时实例名可以是 `serve`, 可执行路径可以包含中文和空格. 进程盘点和可执行路径复查均以 `LC_ALL=C.UTF-8` 调用 `ps`, 避免 C 语言环境转义路径. `serve.pid` 仅作线索. 发出终止信号前再次核对归属. B 先停止模型调用并等待已提交的订单返回或达到截止时间. B 退出后, A, C 和 T 并行关停. 管理进程最多等待每个服务进程 30 秒, 覆盖订单收尾 15 秒, 两阶段 HTTP 关停各 5 秒和退出检查余量 5 秒. 确认退出后才处理 Fabric.

显式重置按 `io.grad.managed=true`, 当前 `io.grad.workspace`, `io.grad.instance=demo`, `io.grad.ephemeral=false` 和有效的 `io.grad.allocation` 识别历次演示分配. 直接查询 Docker, 按容器, 网络, 卷的顺序删除, 包括无容器引用的网络和卷. 资源标识只取自成功查询的标准输出. 清除本地演示目录后, 在锁内复查进程, Docker 资源和本地材料, 确认无残留后移除锁文件. 查询失败, 操作受阻或仍有残留时返回非零. 中断后可重新执行 `mise run clean`, 成功后用 `mise run demo` 建立新分配, 新根密钥和新会话.

重置在停服务前检查当前演示目录, 已确认可回收的旧持久演示目录和回收暂存区, 包含目录自身和子路径. Linux 读取 `/proc/self/mountinfo` 识别挂载点, 包括同设备绑定挂载. macOS 从父目录开始比较目录的设备号, 不沿符号链接遍历. 发现挂载时报告路径, 无法检查时也返回失败. 在移动旧目录前及递归删除前再次检查待处理目录. 重置不代为卸载卷.

演示目录由工作区路径确定, 不跟随外部链接, 重置不依赖其中的 `instance.json` 和 `network.env`. 启动不复用旧目录 `.local/instances/demo/`. 显式重置仅在旧目录及归属记录无链接, 且两个文件能相互印证工作区, 实例名, 非临时属性及分配 ID 时回收该旧目录. 两份记录一致标明旧临时分配时, 重置保留该目录及其前台锁, 在停机与复查时跳过分配 ID 匹配的旧版托管服务. 若本工作区同一旧临时分配的容器, 网络或卷带有 `io.grad.ephemeral=false`, 重置在删除任何 Docker 资源或本地目录前报告资源与分配 ID 并退出. 其他旧目录中的活跃前台锁仍阻止重置.

两份记录均指向本工作区的 `demo` 但临时属性或分配 ID 冲突时, 记录中的 ID 只能用于报告冲突. 从其他路径启动的旧服务匹配其中任一 ID 时, 重置也须在访问 Docker 前报告 PID 并退出. 本工作区旧服务的分配不符或旧持久服务的可执行路径无法核实时同样中止. 旧目录丢失或损坏时, 若从其他路径启动的旧服务与本工作区持久演示的容器, 网络或卷具有相同分配 ID, 重置在删除前报告 PID 并退出. Docker 标签本身不能授权终止进程. 无法归属的旧目录原样保留. 重置保留 `.env`, 共享工具与镜像, 其他历史命名实例, 临时实例和独立实验报告.

旧持久演示在原父目录内原子改名到 `.local/instances/.demo-reset-<工作区标识>/` 下, 允许 `.local/instances` 单独挂载. 暂存子目录名为 UTC 创建时间 (`20060102T150405.000000000Z` 布局), 下划线和分配 ID. 重试时先用时间重新计算分配 ID, 再核对仍存在的归属记录. 仅在暂存区内允许部分删除导致的记录缺失. 暂存区或分配目录为链接, 名称无法核实或记录冲突时, 重置在停服务前失败. 清理后须确认暂存区已不存在.

实验在创建批次和分配实例前解析输出路径及已有父目录链接. 绝对和相对路径均先解析已有链接, 再从链接目标处理后续的 `..`. 新旧演示目录, 回收暂存区和 `.local/locks/` 下的 `instance-demo`, `foreground-demo`, `tokens-demo`, `allocation`, `fabric-tools` 均为保留路径. 后两者是实例分配与 Fabric 工具安装的共享锁, 重置不删除它们. 即使锁文件尚未创建, `--out` 也不能占用这些路径或其子路径.

输出检查按文件身份匹配已有祖先, 对其余完整路径段按 Unicode 简单大小写折叠比较, 包括长 s (U+017F) 与 s. Linux 还须读取 `/proc/self/mountinfo`, 用设备号与文件系统内路径识别单独绑定挂载的演示子目录, 包括演示目录内另挂的卷. 无法核对挂载时停止创建. 若演示父目录为普通文件, 缺少搜索权限或存在符号链接循环, 继续核对可访问的祖先, 允许独立输出. 输出路径本身受阻时返回错误.

## 3 协议材料与测试向量

启动时将钱包私钥对应的公钥, DID 文档摘要和管理身份与已登记身份核对. T 在链码启动前和复用就绪服务前, 均用实例保存的根记录核对钱包密钥, DID 文档和 Fabric 管理身份. 复用检查以 SQLite 只读模式打开 T 钱包, 读取已提交的 WAL 内容, 不初始化表或创建新密钥. 只有新分配的 `instance.json` 带有 `rootPending=true`. 首次部署先写入 `registry/root.json`, 再原子更新实例元数据以清除该标记, 然后才启动 Fabric. 已部署实例缺失根记录或 T 钱包时, 保留原账本需要恢复同一分配的备份. 已登记业务主体还需用本地原盐核对钱包与链上账号承诺. 盐缺失, 不足 16 字节或承诺不一致时返回 `STATE_CONFLICT`, `failedObject` 为主体名. 恢复过程不生成替代盐, 其他读取错误原样返回. 钱包备份与登记不匹配时拒绝启动.

域钱包先在同一条本地记录中保存当前密钥和候选密钥, 再提交 `RotateKey`. 提交结果未知时重读登记身份. 启动或读取待切换的钱包时也会核对登记的版本, 公钥和 DID 文档摘要. 登记仍对应当前密钥时继续使用它, 后续重试复用候选密钥. 登记与候选记录完全匹配后以条件更新启用该密钥. 健康检查只读核对, 不提交这次本地切换. 两者均不匹配时返回 `STATE_CONFLICT`.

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

通过凭证与持有者绑定验证后才记录 `actor`. 未验证的拒绝仅供管理端查看, 旧拒绝缺少 `requestHash` 时也不归入买家审计. 决策保存主体, 任务, 动作, 规范码与失败对象, 委托 ID, 请求和路径摘要, 风险及插件提供的 `business` 事实, 缓存命中与阶段耗时. `verifiedDisclosures` 记录验签和持有者绑定通过后的披露字段名. 早期拒绝和已有历史记录可能没有该字段的值. `blockNumber` 为缓存监听器在读取时最近观测到的登记事件区块, 直查路径可能没有该字段. 采购审计中的 `business.total` 记录报价总额, 单位为分. 审计省略超长标识与原因. `stateRead` 表示是否进入状态核验, 为假时不将 `cacheHit=false` 解释为缓存未命中. 旧记录可能没有该字段. `transactionMillis` 截至写入决策前, Exp-4 的 `committed_transaction_ms` 还包括审计写入和提交. 决策列表至多返回 128 KiB 的记录, 历史页超出体积预算时保留下一页游标. 单条历史记录的可选业务事实或披露字段超出整页预算时, 只省略可选字段, 存储原文仍保留. 订单历史以独立的只读查询读取.

钱包在申请挑战前确认采购路径存在. 远端出示仍由持有者域从本地钱包重新加载路径, 挑战由执行本次请求的网关签发. 采购挑战凭据仅由可信域服务使用. 密钥为 `SHA-256("grad-challenge" || 0x00 || ADMIN)`, 凭据为该密钥对 actor DID 的 HMAC-SHA256, 采用无填充 base64url. 挑战申请时凭据不匹配返回 `UNAUTHORIZED`. 每主体最多保留 64 个未消费挑战, 全局上限为 1024, 超限返回 `STATE_CONFLICT`. 消费后立即释放配额, 保留 ID 和消费标记至过期以识别重放.

## 5 HTTP 接口

`internal/accesshttp.Register` 将同一对挑战和准入路由挂到场景的 HTTP 服务. 通用网关返回 `decision` 和成功时的 `receipt`. 采购适配器把回执编码为 `quote` 或 `order`. 两种端点均用协议错误码确定 HTTP 状态并返回已提交的拒绝决策.

| 接口 | 入参与响应 |
| --- | --- |
| `POST /auth/challenges` | `actor`, `taskId`, `aud`, `requestHash`. 采购场景要求主体专用 Bearer 凭据. 生成 30 秒有效的 `challengeId` 和 32 字节 nonce. |
| `POST /access/execute` | 请求, 任务, 挑战 ID, 叶子出示, 祖先凭证, 签名授权路径及域认证. 成功时返回决策和报价或订单. 已放行但原始订单回执无法核对时返回 HTTP 503, 保留 `decision` 的 `ALLOW`, 省略 `order`. |
| `GET /risk/{task}`, `PUT /risk/{task}` | 通过实例管理令牌读取或提交 `{"risk":"ELEVATED"}` 等等级. 读取只查 C 本地记录, 缺省为 `NORMAL`, 不证明任务存在. 写入须核对账本任务. |
| `GET /decisions`, `GET /orders` | 通过实例管理令牌读取决策与订单. 只读令牌 `AUDIT_B` 仅可携 `actor` 查询该主体决策. |
| `GET /events` | C 域只读接口. 使用实例 `ADMIN` Bearer 令牌, 返回按观测顺序排列的最近 256 条登记变更 JSON 数组. 无观测时返回 `[]`. 令牌缺失或无效时返回 HTTP 403 和 `UNAUTHORIZED`. |
| `GET /.well-known/did.json`, `GET /subjects/{actor}/did.json` | 公开 DID 文档. |
| `PUT /materials/grants/{grant}` | 实例管理令牌保护的委托材料交付. 接收域核对签名原文与账本摘要后写入本地钱包. |
| `POST /materials/path` | 实例管理令牌保护的路径交付. 携带目标账号, 任务, 新叶委托及预期的现有叶委托 ID. |
| `GET /scene/tasks?before=<cursor>` | 实例管理令牌保护的 A 域任务索引. 按钱包游标从账本读取当前任务, 每项返回 `id`, `mode` 和 `status` (`ACTIVE` 或 `CANCELLED`). 每页最多 20 项, 完整任务记录受响应字节上限约束, `before` 指向下一页. |
| `POST /scene/task-reservations` | B 在登记直达任务前向 A 提交完整创建参数, 由 A 原子绑定任务 ID. 需要实例管理令牌. |
| `GET /scene/task?taskId=<id>` | 实例管理令牌保护的 C 域任务及风险, 查询参数保留已有任务的字面标识. |
| `GET /scene/grants?task=<id>&after=<id>` | A 按委托 ID 升序返回 `grants`, 每页最多 64 条且限制总字节. 有后续页时将 `next` 作为下次的 `after`. 终端与控制台汇总各页. |

访问请求使用 `aud` 表示受众. 以下为协议字段往返样例, 未知字段如 `audience` 返回 `INVALID_SCHEMA`.

```json
{"action":"read","attributes":{"quantity":1},"aud":"C","idempotencyKey":"k","resource":"record","taskId":"t"}
```

域间只读的 `GET /events`, `GET /orders` 和 `GET /scene/observation` 使用 1 MiB 响应上限, 覆盖最近 256 条事件, 最近 200 笔订单或含降级原因的概览. 保留严格字段检查. 任务页最多 20 条, 决策和订单历史每页最多 40 条. 单次概览在 5 秒内并发执行最多 4 个账本读取, 按清单和钱包顺序汇总结果及局部错误, 本地风险和审计独立读取.

B 在进程内为一轮模型采购绑定任务和 B1 钱包. 启动时通过 `BuyerAssignment` 读取有效持有者和额度. 模型只能提交下表中的 JSON 对象, 不传主体, 任务, 数量或权限.

| 函数 | 全部参数 | 约束 |
| --- | --- | --- |
| `list_catalog` | `{}` | 返回第 4.2 节的商品数组. |
| `request_quote` | `{"productId":"P1"}` | 商品必须在目录内, 数量固定为 1. |
| `create_order` | `{"quoteId":"<本轮报价 ID>"}` | 只接受本轮核实过的报价. 以原报价提交, 由 C 独立判定是否超额. |

参数越界或报价不属于本轮时返回 `TOOL_REJECTED`, 不产生 C 的拒绝审计. 首次提交锁定报价, 仅已成交的相同报价可复用回执. 受控实验只开放后两个函数, 限定商品和一次成功询价.

B 在交付精简结果前按任务, 操作及钱包签署的请求摘要核对 C 的决策. 通过持有者验证时还核对钱包 DID, 成功时核对商品, 数量, 金额和回执标识. 早期拒绝按本次响应关联, 未验证的主体, 披露和决策摘要保持为空. 模型只接收目录或报价要点. 下单或拒绝后结束调用, 控制台显示经核对的结果. 运行步骤的 `requestHash` 来自 B 发出的请求, 可在 C 响应中断时与订单历史核对. 无法确认已发订单则标记 `UNCONFIRMED`, 本轮停止询价和下单, 不自动重试.

`GET /events` 中每个元素包含交易 ID `txId`, Fabric 区块号 `block`, 对象类型 `kind`, 对象 ID `id`, 状态 `status` 和 C 网关完成缓存失效时的 Unix 纳秒时间 `observedUnixNs`. 缓冲保存在 C 进程内, 事件流重连时可能再次观测到同一交易.

采购策略拒绝使用 `code=POLICY_DENIED`, 并在 `reason` 提供 `AMOUNT_LIMIT_EXCEEDED`, `QUOTE_EXPIRED`, `TASK_RISK_ELEVATED` 或 `TASK_RISK_BLOCKED` 等原因. 委托状态拦截使用 `ANCESTOR_INACTIVE`, 失败对象为对应委托, 原因是其链上状态. Fabric 链码错误文本以 `CODE: OBJECT: REASON` 传递带原因的拒绝.

### 5.1 本地演示控制台

`Instance.Ports()` 仅包含 T/A/B/C 四个协议域. 演示由 C 在 `127.0.0.1:<HTTPBase+4>` 托管控制台, 临时实例跳过控制台探活和监听. `grad up` 核对 `GET /health` 返回的 `X-Grad-Allocation` 与分配 ID 一致. 盘点和启动的单轮探测预算分别为 500 毫秒和 3 秒. 仅在四域就绪且当前分配的 3 个 Peer, 4 个排序节点和链码容器均运行时才跳过底座恢复. 操作端每次读取令牌时, 都在同一令牌锁内核对工作区, 分配和端口.

分域前台服务仅打开本域 SQLite, 本组织管理身份及本地监听端口. 控制台通过受控 HTTP 读取域观测和审计, 将任务请求送往签发域. 功能, 安全及动态实验通过场景方法和受控 HTTP 访问服务. 性能实验使用未登记为业务主体的 C 组织 User4 读取账本, 使用独立磁盘 WAL SQLite 数据库提交测量请求.

首次引导时, 受实例管理令牌保护的 `GET /bootstrap/live` 表示端口已监听. 此时 `GET /health` 返回 503. T 从各域 `GET /bootstrap/registrar` 获取注册机构公开身份, 原子登记域并提交认证. 域节点使用本域钱包完成身份登记与凭证签发. 接收方通过 `POST /materials/identity` 校验认证摘要或最小披露出示. T 协调 A1 与 B1 关联后, 用空对象 `{}` 请求各域 `POST /bootstrap/complete`. A/B/C 核对三域认证, 按实例主体清单查询已发布的当前凭证, 将本地最小披露出示与登记摘要核对. 所属域另用本地凭证还原出示并比对. 核对通过后各域持久化就绪标记. T 收齐三个确认并核对认证后记录就绪. 此时四域 `GET /health` 返回 200, 首次启动的任务列表为空.

持久标记允许重启时复用已签发材料. A/B/C 的健康检查只读核对本域钱包与本域 Peer 的登记, 包括本域活跃主体的身份密钥, 活跃域的认证摘要及当前凭证出示. 例如 B1 的凭证仍有效但本地身份丢失时, B 返回 503, 不补建密钥.

本域凭证按发布指针读取. 其他域的凭证按签发者与持有者密钥版本定位, 到期后沿已登记的续签记录查找. 重复探活从上次核对的续签 ID 重新读取当前登记, 仍须核对出示. 换钥或该 ID 缺失时从基础凭证查找. 已过期的前驱随后被撤销时, 仍须核对现有后继的出示. 查询本身不签发凭证, 不改变撤销状态. 就绪检查和当前凭证选择均核对登记中的凭证 ID, 持有者与签发者的 DID 和密钥版本. 对跨域出示还要核验签名和披露内容. 必需材料缺失或不匹配时 `GET /health` 返回 503, 恢复后可重新就绪. 若指针错指换钥前的凭证, 或钱包中的持有者或签发者身份回退到旧版本, 即使旧凭证未过期, `GET /scene/credential/<主体>` 也返回 422 和 `KEY_VERSION_STALE`. 错指时错误对象为凭证 ID, 身份回退时为相应主体的 DID. 新委托使用选取凭证时核对通过的同一把密钥签名. 读取旧身份后即使钱包立即恢复, 本次请求仍须在写入草稿前失败, 可用原任务重试.

签发者换钥待重签时, `GET /health` 返回 200 和 `reissueRequired` 主体名以保留管理入口, 采购仍需有效认证. 钱包用 `reissued/<签发者 KeyID>` 保存重签批次的随机标识, 完成时按批次条件改为空字符串. 非法批次值会阻止该域就绪, 不会被当成已完成或被新批次覆盖. 到期续签沿用扫描时的签发者和持有者密钥版本. 域认证续签经 T 核对签发者版本和前一认证 ID. 扫描后发生换钥则拒绝沿用旧请求为新密钥签发, 须显式重签. 仅对当前活跃且凭证未撤销的持有者维护, 重试跳过已发布且有效的材料. 读取引导标记失败会中止恢复, 保留原标记. T 协调域节点续签到期材料, 保留现有声明范围和撤销状态. 基础凭证与续签凭证均在各域交付完成后才条件发布到 `current-credential/<基础凭证 ID>`. 若续签登记后交付中断, 即使旧指针所指的过期前驱随后被撤销, 自动维护和签发者重签也会查找已登记的有效后继, 补交出示并条件更新指针. 末项已撤销且无后继时停止. 新委托读取发布完成的当前凭证 ID, 既有委托继续绑定原凭证. 任务有效期为 6 小时. 已完成引导的实例重启不会延长既有任务, 过期后需要创建新任务. 控制台按任务详情的 `exp` 显示到期时间, 不改变链上登记状态.

首次引导未完成时, 各域先核对并按需续签域认证, 再交付身份材料. 对已发布且仍有效的凭证, 本域出示丢失时从原凭证还原并重新交付, 保留登记和发布指针. 原凭证丢失时拒绝为同一登记生成替代签名. 日常维护和健康检查不会补写这类出示.

引导重试也会续签已到期的域认证与凭证. 未登记的过期签名草稿可在确认账本缺少记录后替换. 若未提交委托所引用的凭证已过期, 仅在确认缺少对应委托且主体与密钥版本不变时, 使用续签凭证重签原操作. 保存原签名供迟到提交按登记摘要核对. 同一认证 ID 重试必须匹配原域, 签发者, 密钥版本和声明集合, 否则返回 `STATE_CONFLICT`. 如果旧域认证草稿随后提交成功, 交付使用账本摘要对应的原签名. 启动与引导重试均不登记采购任务, 不补签中断的路径, 也不为过期任务派生新任务.

用户发起采购或实验准备任务时, 注册域与接收域的钱包均保存账本确认后的任务状态与修订号. 接收方通过 `PUT /materials/grants/{id}` 校验委托锚点. 已提交的任务, 委托, 域认证和凭证出示交付时, 仅在接收域 Peer 返回 `PATH_INVALID` 且失败对象等于目标登记键时重试. 每域最多重试 4 次, 依次等待 50, 100, 200, 400 毫秒, 可取消. 摘要不符直接拒绝.

绑定任务 ID 前按 256 KiB 上限检查内置采购钱包的完整出示包预算. 计入任务 ID 和权限的 JSON 字节, 以及各跳签名中重复字段的 base64url 编码开销. 为各跳的其他签名字段预留 1280 字节, 为请求, 任务元数据, 认证, 凭证和持有者绑定共预留 12 KiB. 超出预算返回 `INVALID_SCHEMA`, 不占用任务 ID. 实际报文仍受协议上限约束.

登记前由 A 钱包按任务 ID 原子保存创建请求, 包含模式, 金额, 跳数, 买家和附加约束. 单跳任务由 B 登记, 其余由 A 登记. 同一 ID 异参重试返回 `STATE_CONFLICT`. 出示仅加载委托链涉及的主体域, 任务发起域和资源域的认证. 单跳 C0 到 B1 只需 B 与 C 的认证.

`instance.json` 的 `buyers` 固定买家数量. 普通实例为 1, 包含 Exp-2 或 Exp-3 的套件为 2. 仅双买家实例登记 B2. 域启动与恢复按同一清单分配钱包和签名身份. 无此字段的实例不复用.

改派仅用于实验和测试. A 钱包按任务和改派操作 ID 固定首次请求参数及源委托修订号. 异参重试返回 `STATE_CONFLICT`. 签发节点在提交委托或改派前, 按待签发的叶委托 ID 保存目标钱包的预期路径. 委托 ID 由任务 ID, 主体名和 `operationId` 的 SHA-256 十六进制摘要前 16 位组成, 以 `-` 连接. 新签发使用 A1, 改派使用目标买家. 各操作独立保存签名和路径预期. 接收节点从账本验证完整路径, 从本地材料重建签名链. 钱包在预期叶委托仍匹配时原子写入新路径. 相同路径重复交付幂等, 不同的当前路径返回 `STATE_CONFLICT`. 改派签名因旧密钥被拒且确认链上尚无该委托时, 返回 `STATE_CONFLICT`, `failedObject` 为操作 ID, 新改派需另取 ID. 提交报错后若查询新委托也失败, 返回 `STATE_UNAVAILABLE`, `failedObject` 为原操作 ID, 重试沿用该 ID. 已取得的报价仍绑定原买家. 改派提交后暂时交付失败返回 `DELIVERY_PENDING`, `failedObject` 为新委托 ID, `reason` 为交付错误码. 重发相同改派可以恢复交付. 委托, 绑定凭证, 身份或域被永久撤销, 任务取消, 永久过期或密钥版本过旧时返回 `STATE_CONFLICT`, 携带原错误码和已提交 ID. 任务取消优先于到期, 即使委托暂停也按任务终态报告. 暂停可能掩盖原路径上已过期或撤销的凭证. 重试按原签名中的凭证 ID 核对终态, 不使用当前续签指针. 仅暂停或尚未生效时允许恢复后重试. 钱包已安装其他路径时返回 `STATE_CONFLICT`, 原因为 `WALLET_PATH_CHANGED`, 并携带已提交的委托 ID.

| 接口 | 入参与响应 |
| --- | --- |
| `GET /`, `GET /static/app.css`, `GET /static/app.js` | Go 二进制内嵌的原生页面和静态资源. 同源静态白名单还包含 `ibm-plex-sans.woff2` 和 `ibm-plex-sans-LICENSE.txt`. |
| `GET /api/state?before=<cursor>` | 实例连接信息, 商品目录 (单价为分), 域与主体, 最多 20 条任务摘要 (ID, 模式, 状态, 修订号, 风控和 `maxCents`), 最近各最多 40 条决策和订单, Fabric 事件及活动. 用 `tasksBefore` 翻任务页. 有更早审计记录时附带 `decisionsBefore` 或 `ordersBefore`. 决策含 `verifiedDisclosures` 与公开证据. 完整约束按任务详情读取. 读取失败的分区由 `issues` 标明, 事件失败时标记 `events` 并保留上次事件. 信任根读取失败时同时标记 `domain` 和 `actor` 的 `T` 记录, 页面保留两者上次的有效值. |
| `GET /api/tasks?taskId=<id>`, `GET /api/tasks/{id}` | 读取单个任务的账本状态, 风控和委托树. 查询参数支持读取已有的点路径标识. |
| `GET /api/history/{section}?before=<cursor>` | `section` 为 `decisions` 或 `orders`. 传入快照或上一响应提供的游标, 返回最多 40 条对应记录. 响应的 `before` 指向下一页, 无更早记录时省略. |
| `GET /api/stream` | SSE `activity` 事件, 最近 64 条活动及后续广播. 每 20 秒发送心跳. 服务退出时主动断流. |
| `POST /api/grants/{id}/status` | `status` 取 `ACTIVE`, `SUSPENDED` 或 `REVOKED`. |
| `POST /api/tasks` | `id`, `mode` 和 `maxCents`. 路径固定为根签发者到 A1, B0, B1 三跳. 任务 ID 最多 236 个 UTF-8 字节, 超长以及 `.` 或 `..` 返回 `INVALID_SCHEMA`. 同 ID 的不同额度或模式返回 `STATE_CONFLICT`. |
| `POST /api/tasks/{id}/risk` | `risk` 取 `NORMAL`, `ELEVATED` 或 `BLOCKED`. |
| `POST /api/domains/{id}/status` | 设置已登记业务域的 `status`. |
| `POST /api/actors/{id}/rotate` | 请求体为 `{}`, 使用登记主体的管理身份轮换应用密钥. T 使用预置根密钥. |
| `POST /api/actors/{id}/reissue` | 请求体为 `{}`. 持有者由所属域重签. 对域签发者, T 按原有披露范围认证当前签发密钥, 所属域重签各持有者凭证. 凭证 ID 保留持有者密钥版本, 签发者版本大于 1 时追加 `-issuer-<版本>`. 同密钥版本下对过期凭证续签时, 新 ID 追加原凭证到期时间. |
| `GET /api/demo/agent` | 返回 `available`, 模型名 `model`, 缺项 `missing` 或问题 `issue`, 下次运行标识 `nextRunId` 及当前或最近一轮 `run`. 无模型或 B 不可用不影响 `/api/state`. |
| `POST /api/demo/runs` | 用 `runId`, `taskId`, `goal` (1 至 300 个字符) 申请运行. B 从有效委托读取单笔额度, 不从目标解析权限. 受理后返回运行状态. |
| `POST /api/demo/runs/{id}/cancel` | 请求体为 `{}`. 仅停止对应运行, 重复取消返回其状态. 本页发起采购后, 启动回执或后续状态查询确认 `taskId`, `runId` 和 B1 均匹配且仍在运行时, 操作者可取消. 整页刷新后恢复的运行只供查看. 取消不撤销已经发出的订单. |
| `POST /api/demo/quote` | `taskId`, `productId`. 成功返回 `decision` 与 `quote`, 其中 `expiresAt` 为报价到期的 Unix 秒. |
| `POST /api/demo/order` | `taskId`, `quoteId`. 成功返回 `decision` 与 `order`. 询价或下单被网关拒绝时, 已写入审计的拒绝随 HTTP 错误返回 `decision`. 若网关已放行但订单回执无法核对, 保留 HTTP 503 和放行决策, 页面显示"订单待核对". |

写操作要求 `application/json` 和控制台专用 Bearer 凭据. 通过 `./build/grad console` 获得会话地址, 浏览器读取并移除地址片段后在会话内提交凭据. 若请求带有 `Origin` 或 `Sec-Fetch-Site`, 其值须分别为当前回环服务源和 `same-origin`. 凭据缺失, 无效和跨站来源均返回 HTTP 403 和 `UNAUTHORIZED`. 管控成功返回 `code: ALLOW`, 新建任务返回对应 `grantId`. 创建和采购接口拒绝额外参数, 如 `actor`, `target`, `depth` 或 `quantity`, 返回 HTTP 400 和 `INVALID_SCHEMA`. 例如, 以 `{"id":"demo-one","mode":"DOMAIN_AUTHORITY","maxCents":100000}` 建立任务, 用 `{"taskId":"demo-one","productId":"P1"}` 询价, 下单时用返回的 `quoteId` 替换 `productId` 字段及其值.

C 以本次分配的管理凭据和 `X-Grad-Allocation` 访问 B 的 `/internal/demo/agent`, `/internal/demo/runs` 与 `/internal/demo/runs/{id}/cancel`, 核对响应归属. 读写使用相同的运行状态格式. B 受理时原子消费运行标识, 仅当前或最近一轮同标识同参数可重发. 异参和旧标识返回 409 与 `RUN_CONFLICT`, 即使实例繁忙也先检查冲突. 仅持下一有效标识且实例忙时返回 409 与 `RUN_BUSY`. 未配置或服务中断返回 503. 运行标识不能代替操作者凭据.

`run` 返回 `runId`, `taskId`, `actor`, 运行状态 `status` (`running`, `completed`, `failed`, `timeout`, `cancelled`), 可选失败阶段 `stage` 及 `steps`. 每步记录工具名 `tool`, 结果 `code` 和已确认的 `productId`, `quoteId`, `requestHash` 或 `execution`. 仅 `execution` 携带网关决策和回执. 运行状态与订单是否成交分别记录. 每轮最多 2 分钟和 12 次函数调用, 单次模型响应上限 1 MiB. 按调用 ID 回传结果, 模型可无订单结束. 模型故障不触发预设. 取消后不再发起新调用, 已提交的下单请求自提交起最多等待 15 秒且不超过本轮截止时间. 先固定订单步骤和终态再上报活动, 取消回执无需等待活动上报. 保留已确认的事实, 未确认时须按摘要查账. 重启服务不恢复对话. `B-AGENT` 活动不含密钥, 目标或对话.

控制台分别记录本页的采购步骤和 B 当前的运行状态. 启动回执与状态查询交错时, 只要 `taskId`, `runId` 和 B1 均匹配, 终态优先于 `running`, 相同步骤只记录一次. 若另一运行的状态先到, 本页收到原运行的取消终态后仍补全下单步骤, 同时显示取消和已确认的成交. 当 B 的当前运行和 `nextRunId` 都已变更, 迟到的查询, 启动或取消回执不改变实例占用状态或 `nextRunId`. 旧的 `running` 响应也不能恢复取消入口.

模型同轮多次询价时, 控制台按下单步骤的 `quoteId` 查找本轮报价. 下单步骤已有 `requestHash` 但缺少有效回执时, 即使 `code` 缺失或为空也按待核对处理. 控制台按原任务, 买家与请求摘要匹配 C 的下单决策, 放行时还需核对匹配该报价的订单.

本页登记模型采购委托后, 若因实例忙尚未发送启动请求, 页面保留任务并提示尚未启动. 实例空闲后可在原授权模式和额度下手动启动, 仅发送一次 `POST /api/demo/runs`, 不再登记委托. 预设任务和整页恢复的运行不提供此入口.

发送启动请求后, 控制台仅在明确未受理, 运行结束且未提交订单, 或本轮下单已确认被拒时允许按原授权设置手动重试. 启动回执中断时可继续查询同一运行. B 重启或另一运行接替时, 原运行从状态响应中消失不能证明未下单. 只要无法排除已下单或已确认成交, 页面和启动逻辑均禁止复用当前委托. 操作者仍可查看审计或新建任务.

控制台按十进制文本校验到分, 采购目标去除首尾空白后按 Unicode 码点计数, 上限为 300. 请求处理中锁定关联控件, 完成后恢复焦点. 同一实例的局部读取失败保留上次成功值并注明过期. 分配标识变更后清除原操作会话和历史选择, 重新加载当前分配. 历史决策与订单同时显示本地日期和时间.

重新演练时, 控制台在发送 `POST /api/tasks` 前停止原预设的逐步执行并停用原报价. 新任务登记未确认时保留原时间线供回看. 再次逐步执行从创建任务开始.

控制台只在成功响应可解析且必要字段完整时确认操作或更新快照. 演练, 快照和审计历史共用决策校验. 创建时间必须有效, 三项耗时必须为非负有限数值, `verifiedDisclosures` 存在且非 `null` 时必须是由非空字段名组成的数组.

成功演练的决策与回执须对应请求的任务和代理, 每次只返回当前操作的业务回执. `decision.business` 中的 `product`, `quantity` 和 `total` 须与报价一致, `totalCents` 为正安全整数. 询价要求 `quote.read`, 非空决策请求摘要, `business.amount` 为 0, 商品和数量匹配请求, 报价到期时间晚于决策时间. 下单要求 `order.create`, 报价 ID, 代理和金额匹配原报价, `business.amount` 等于成交金额. 确认成交还要求 `decision.requestHash` 和 `order.requestHash` 均非空且相同. 模型采购和预设收到摘要缺失或冲突的订单时显示待核对, 不自动重下. 无效回执不覆盖已有有效回执, 一键演练遇到无效询价回执时停止下单.

控制台创建任务的 `maxCents` 限于 1 至 9007199254740991 分, 超出范围在调用采购场景前返回 HTTP 400 和 `INVALID_SCHEMA`. 任务摘要不含 `grants`. 已登记的金额上限超出范围时, 摘要省略 `maxCents`, 在 `issues` 中以 `section=maxCents`, 任务 ID 和 `INVALID_SCHEMA` 标明, 同页其他任务仍可刷新. 若任务或委托中的 `rights.constraints["business.amount"].max` 超出范围, 详情接口返回 HTTP 400 和 `INVALID_SCHEMA`. 控制台保留上次有效详情.

快照和历史页在写入前逐项检查, 活动流与快照共用活动时间校验. 任务详情逐项核对委托所属任务, 签发者, 接收者, 状态和金额上限. 剩余深度为 0 至 7 的整数, 修订号为正安全整数, 资源, 动作和受众分别为非空集合, 元素非空且不重复, 不含 `*`. 任务页有更早记录时返回十进制正整数串 `tasksBefore`, 最大为 `9223372036854775807`, 有请求游标时须严格小于该游标. 末页省略此字段. 仅当目标页通过校验且 `issues` 未报告 `tasks` 不可用时更新分页位置. 无效响应保留上次可用数据和分页位置, 后续合法响应可正常刷新.

根登记事件采用空 ID. 历史决策单独标注 `blockNumber`, 最近登记事件显示自身的 `block`, 缺少观测值时不以事件块替代. 活动流使用公开日志字段.
