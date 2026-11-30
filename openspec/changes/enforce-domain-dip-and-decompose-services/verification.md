# enforce-domain-dip-and-decompose-services 核验报告

## 修复复核

初次核验记录的 9 项警告和 1 项建议均已处理. 当前任务 21/21 完成. 三域工作台同时运行并使用外部模型的场景仍缺少本轮端到端证据.

| 初次发现 | 修复与复核 |
| --- | --- |
| 1. 策略根绑定 | 自定义包与默认包共用部署, 服务和实际根的验证. 错根包在栈装配被拒绝. 直接构造网关的错根回归确认就绪和执行均拒绝, 原挑战保持未消费. [栈回归](../../../platform/bootstrap/stack_db_test.go#L53), [网关回归](../../../platform/core/domain/gateway/gateway_db_test.go#L723). |
| 2. Fabric 公开观测 | 公开接口按部署检查点枚举应用区块, 导出带校验码的提议写集, 按高度读回有效版本和删除标记. E1/E6 相应读取切换到平台接口. [外部调用回归](../../../platform/core/ledger/fabric/observation_db_test.go#L48), [E1 区块证据](../../../experiments/e1/driver/evidence.go), [E6 版本读取](../../../experiments/e6/driver/main.go). |
| 3. 根材料发布错误 | 未编码发布故障返回 HTTP 500 和统一信封. 对端通过 `X-Original-Operation-Id` 保留原操作关联, 原请求重试可取得交付. [域间回归](../../../platform/service/api/interdomain/server_test.go#L518). |
| 4. 后台结构化故障日志 | A/B 日志保留运行 ID, 阶段及安全错误码, C 的 Fabric 观察器未绑定时也记录运行故障. 状态写入和重试继续沿原路径. [工作台日志回归](../../../platform/bootstrap/workbench_failure_test.go#L16), [Fabric 日志回归](../../../platform/core/ledger/fabric/failures_test.go#L14). |
| 5. 进程信号与排空 | `ledgerctl mcp` 真实子进程在 stdout 填满时仍能响应 `SIGTERM`, CLI 对受阻输出设置 250 毫秒排空窗口. 工作台向在途 HTTP 和后台工作传播取消, DAO 回滚有独立 2 秒预算, Compose 后端宽限 30 秒. C 域真实进程连 Fabric 并启动, 隔离 PostgreSQL 暂停期间在途请求于 0.004 秒返回 503, 进程于 15.007 秒以状态码 0 退出. [CLI 回归](../../../platform/cmd/ledgerctl/main_test.go#L114), [工作台进程回归](../../../platform/cmd/workbench/signal_test.go#L20), [C 域实机日志](../../../.local/openspec-workbench-sigterm.MCQqbe/sigterm-final.log). |
| 6. 控制请求预算 | 运行租约冲突明确返回 `409 STATE_CHANGED`, 允许相同幂等键重试. 已取得租约的控制请求使用 15 秒受理上限. PostgreSQL 回归覆盖忙时暂停及恢复, 保留现有成功路径. [控制实现](../../../platform/core/domain/procurement/service.go#L265), [浏览器回归](../../../platform/service/api/workbench/server_db_test.go). |
| 7. MCP 错误归类 | 完整与阶段受限入口均将非正额度报告为 `INVALID_SCHEMA`, 意图仓储读取失败报告 `STATE_UNAVAILABLE`. 真实 stdio 同时校验六工具 Schema 和 `inspect_wallet` 输出. [MCP 故障回归](../../../platform/service/mcp/mcp_test.go#L1067), [stdio 回归](../../../platform/cmd/ledgerctl/main_test.go#L114). |
| 8. 改派原交易续交付 | 在线改派先持久化签名, 提交后认证材料缺失时返回 `MATERIAL_NOT_SYNCED`. 实机测试验证首次交易已确认但未写 B2 回执, 变更额度的重试被拒, 精确重试复用 txID 并完成 B2 交付. [签名留存](../../../platform/core/domain/registry/grant_anchor.go#L259), [实机回归](../../../platform/bootstrap/stack_live_test.go#L322). |
| 9. 依赖反转与守卫 | L2 领域仅经抽象账本值与端口使用登记和原交易证据. 固定 peer 的读取移到出站适配器, L4 防直接导入服务实现和出站适配器的负向测试通过. [授权端口回归](../../../platform/core/domain/procurement/authority_test.go#L43), [静态守卫](../../../platform/arch_test.go#L301). |
| 建议. 探针证书读取 | 探针租约复用启动时验证的发送方身份. PostgreSQL 测试验证租约读取无需再读取证书文件. [探针回归](../../../platform/core/ledger/fabric/view_db_test.go#L570). |

OpenSpec 严格校验, 架构守卫, `go vet`, 项目三模块无缓存竞态测试, 平台 PostgreSQL 普通及竞态测试, 实验测试, Fabric 实机测试编译, 两个入口构建和 24 项演示离线测试均通过. 独立 Fabric 实例通过 `TestFabricLiveFullStackAcceptance` 并在运行后停止服务. [Fabric 实机日志](../../../.local/openspec-verify-dip-fixes.34v0gz/fabric-live.log).

## 初次核验

核验以 `43ea33c` 为准, 实现范围包括 `c695263` 和 `43ea33c`. 发现 0 项严重问题, 9 项警告和 1 项建议. 场景覆盖部分未核实, 本轮无法确认归档就绪.

| 维度 | 结果 |
| --- | --- |
| 完整性 | 15/15 项任务已勾选, 两份增量规范通过严格校验. 3 项新增要求和 3 项修改要求均找到实现. |
| 正确性 | 已映射 6/6 项要求并检查 14 个场景. 下列警告列明实现偏差. 场景覆盖部分未核实, 缺少三域工作台实际进程联跑和 `workbench` 在途请求期间的进程信号回归. |
| 一致性 | 已检查 6 项设计决策和变更代码的组织方式. 领域仓储, 短事务租约, 共享协议工具循环和工作台装配均有对应实现. 公开观测面与依赖边界仍有偏差. |

## 警告 (WARNING)

1. **自定义策略包可绕过部署根校验.** `WithPolicyBundle` 注入后跳过与部署 `RootRecord` 的比较, 就绪检查也未执行该比较. 临时 PostgreSQL 集成验证将同一部署和 C 服务的策略包绑定到另一个根 DID, 注入后仍返回 `200 READY`, 后续询价也通过. 在装配时复用策略包的部署, 服务和根绑定校验, 并增加错根注入的启动回归. [策略加载](../../../platform/core/domain/policy/bundle.go#L284), [策略注入](../../../platform/bootstrap/stack.go#L308), [就绪检查](../../../platform/core/domain/gateway/service.go#L268).
2. **公开观测接口缺少已应用 Fabric 区块枚举和按高度的版本查询.** 网关业务观测和上下文更新已实现. `DecodeBlock` 可解码单块, 但交易写集仍为私有, `AppliedVersionValue` 要求调用方已知块号, 块哈希和交易位置. E1 仍自行读表和解码写集. 补齐按部署和高度读取区块, 写集和版本的强类型接口, 并从平台外部测试. [设计](design.md#L87), [区块模型](../../../platform/core/ledger/fabric/stream.go#L55), [版本读取](../../../platform/core/ledger/fabric/view.go#L369), [E1 读取](../../../experiments/e1/driver/evidence.go#L143).
3. **域间根材料发布故障可返回 `200`.** 已有登记操作时, C 的根签发处理器绕过统一错误映射, 将发布失败写入成功响应. 临时测试注入登记确认后的未编码数据库错误, 实际返回 `200` 和 `STATE_UNAVAILABLE`. 通过全局映射返回 `5xx`, 保留原操作查询和按原键续交付的能力, 并覆盖提交后发布失败. [域间 HTTP 入口](../../../platform/service/api/interdomain/domain_c.go#L63), [登记确认后的发布](../../../platform/core/domain/registry/grant_delivery.go#L46).
4. **部分后台失败无法进入结构化日志.** C 的 Fabric 跟随和探针错误只发给可空观察器, 默认装配不提供该观察器. A/B 的部分阶段, 模型和轨迹错误被转成业务状态, 保存成功后返回 `nil`, 因此工作台循环也无法记录原故障. 保留业务状态投影, 同时将脱敏后的瞬时错误送到 `slog`, 并注入故障核对日志和重试. [Fabric 观察器](../../../platform/core/ledger/fabric/view.go#L406), [默认装配](../../../platform/core/ledger/fabric/view.go#L654), [采购阶段](../../../platform/core/domain/procurement/service.go#L405), [派单执行](../../../platform/core/domain/dispatch/service.go#L284), [工作台循环](../../../platform/bootstrap/workbench.go#L380).
5. **`ledgerctl mcp` 输出受阻时无法及时退出.** 实际进程完成握手后, 在 stdout 管道写满期间等待 `tools/list` 回包. 发出 `SIGTERM` 后进程持续等待, 消费端恢复读取后才以状态码 0 退出. 为 CLI 所有的输出流提供有时限的排空和中断, 补充反压下的信号回归. 工作台也应补充真实进程在途 HTTP 请求和 worker 的停机回归. [CLI 信号](../../../platform/cmd/ledgerctl/main.go#L27), [MCP 输出传输](../../../platform/service/mcp/server.go#L125), [现有工作台停机测试](../../../platform/cmd/workbench/main_test.go#L271).
6. **工作台控制请求的租约等待可超过浏览器写时限.** 暂停和恢复同步等待同一运行的租约, 后台阶段可持有租约执行最长 4 分钟, 浏览器监听写时限为 60 秒. 写时限本身不取消处理器, 因此可能在调用方已失去响应后才提交控制操作. 将等待限制在请求预算内, 或持久化受理后立即返回, 并测试租约竞争时的响应. [控制入口](../../../platform/core/domain/procurement/service.go#L261), [等待租约](../../../platform/core/domain/procurement/service.go#L333), [阶段预算](../../../platform/core/domain/procurement/service.go#L518), [HTTP 写时限](../../../platform/cmd/workbench/main.go#L78).
7. **MCP 输入错误和仓储故障的归类仍有偏差.** 实际 stdio 进程对 `delegate_grant` 的零额度返回 `STATE_UNAVAILABLE`, 阶段受限入口返回 `INVALID_SCHEMA`. `inspect_wallet` 读取意图仓储失败时仍返回成功, 调用方无法区分读失败与空列表. 在钱包层为输入错误赋规范码并传播仓储故障, 用完整和阶段受限 MCP 入口分别断言. [完整委托输入](../../../platform/core/domain/wallet/operations.go#L234), [阶段受限委托输入](../../../platform/core/domain/wallet/bound.go#L168), [意图读取](../../../platform/core/domain/wallet/operations.go#L224), [MCP 错误映射](../../../platform/service/mcp/server.go#L49).
8. **域认证尚未同步时, 在线改派可报告已锚定而未完成 B2 交付.** `HasSyncedCertification` 返回 `false, nil` 时交付步骤返回 `nil`, 上层仍报告成功. 实机验收已证实同步后的正常改派会产生 B2 回执. 为未同步路径返回 `MATERIAL_NOT_SYNCED`, 验证重试沿用原操作键并补齐材料交付. [改派结果](../../../platform/core/domain/registry/grant_anchor.go#L214), [域认证门槛](../../../platform/core/domain/registry/grant_anchor.go#L242), [正常改派回执断言](../../../platform/bootstrap/stack_live_test.go#L333).
9. **依赖反转和 L4 隔离仍有可绕过的边界.** `procurement.FabricAuthority` 仍在领域包内直接持有 `fabric.Instance` 并创建 Peer 客户端, `dispatch` 的配置也使用具体 `fabric.Deployment`. 同时 L4 的导入守卫禁止 `service/api` 但允许直接导入 `service/mcp` 或出站适配器, 当前 L4 通过标准会话通信. 将具体 Fabric 传输移至外围适配器, 领域配置仅接收所需值和端口, 为 L4 新增直接导入 L3 实现及出站适配器的拒绝用例. [采购授权](../../../platform/core/domain/procurement/authority.go#L16), [派单配置](../../../platform/core/domain/dispatch/service.go#L17), [架构守卫](../../../platform/arch_test.go#L301).

## 建议 (SUGGESTION)

- Fabric 在线快照在 `REPEATABLE READ` 事务内重新从磁盘加载探针证书. 可复用启动探针时已经读取的部署角色身份, 缩短事务占用时间, 并通过现有在线视图用例验证探针绑定. [快照事务](../../../platform/core/ledger/fabric/view.go#L243), [启动探针](../../../platform/core/ledger/fabric/probe.go#L60), [事务内读取角色](../../../platform/core/ledger/fabric/probe.go#L180), [证书加载](../../../platform/core/ledger/fabric/instance.go#L339).

## 规范与场景证据

| 要求 | 场景数 | 核验依据 |
| --- | --- | --- |
| 平台全局 HTTP 异常处理与严格 mTLS 鉴权 | 2 | 四服务接入共享错误映射, 严格解码和 JSON 路由包装器. 共享层和各端点回归覆盖规范错误和非法请求, 真实 TLS 握手拒绝缺失字段和重复 SAN. 域间签发的部分成功路径有上述偏差. [映射测试](../../../platform/internal/httpx/httpx_test.go#L190), [真实 TLS 测试](../../../platform/internal/mtls/mtls_test.go#L172), [工作台回归](../../../platform/service/api/workbench/server_test.go#L19), [域间回归](../../../platform/service/api/interdomain/server_test.go#L465). |
| 锁外异步任务生命周期与进程优雅停机 | 1 | 登记提交和登录复核有隔离 PostgreSQL 回归, A/B 由持久化令牌拒绝过期工作者的写入. `ledgerctl` 真进程在空闲和输出反压时均验证过信号行为, 工作台验证到双监听的上下文取消. 在途工作台请求的进程信号行为未核实. [登记锁释放](../../../platform/core/domain/registry/identity_db_test.go#L164), [登录重检](../../../platform/core/domain/auth/session_db_test.go#L28), [租约回归](../../../platform/core/dao/procurement_leases_db_test.go#L17), [CLI 信号回归](../../../platform/cmd/ledgerctl/main_test.go#L196), [工作台双监听](../../../platform/cmd/workbench/main_test.go#L240). |
| 基于官方 MCP SDK 的确定性钱包与协议工具服务 | 3 | 六工具及阶段限制有回归, 数据库测试验证发送前意图和核账停发. 临时真实 stdio 用例对比了六工具 Schema 及 `inspect_wallet` 输出. 在线正常改派和 B2 回执已实机验证, 未同步域认证分支有上述偏差. [六工具测试](../../../platform/service/mcp/mcp_test.go#L809), [阶段限制](../../../platform/service/mcp/mcp_test.go#L859), [钱包数据库测试](../../../platform/core/domain/wallet/wallet_db_test.go#L278), [Fabric 全栈测试](../../../platform/bootstrap/stack_live_test.go#L37). |
| 五层单向依赖与智能体协议隔离边界 | 2 | AST 架构守卫和工作区依赖图通过. 支持注入 MCP 会话, 双提供方的 A1/B1 流程通过绑定工具测试, 草稿持久化经 L2 校验. 实际三域工作台进程联跑未核实. [架构扫描](../../../platform/arch_test.go#L700), [导入反向测试](../../../platform/arch_test.go#L657), [草稿校验](../../../platform/core/domain/procurement/service.go#L107), [双协议工具测试](../../../platform/bootstrap/workbench_test.go#L398). |
| 网关锁外回执投递与平台只读观测契约 | 3 | 回执认领, 锁外发送, 短事务确认, 过期接管, 原序号重投以及接收端幂等均有数据库证据. 业务观测按部署, 任务限定且挑战去除 nonce. 已应用区块与版本公开接口有上述缺口. [短租约](../../../platform/core/dao/gateway_receipts.go#L26), [锁外发送](../../../platform/core/domain/gateway/gateway_db_test.go#L1419), [原回执租约接管](../../../platform/core/dao/gateway_receipts_db_test.go#L17), [接收端幂等](../../../platform/core/dao/wallet_db_test.go#L28), [只读观测](../../../platform/core/domain/gateway/gateway_db_test.go#L1307). |
| 策略包完整性校验与确定性 OPA 求值 | 3 | 已核对包文件摘要, 输入 Schema, 角色配置, 篡改和换根拒绝, 风险矩阵, 独立准入和锁后风险变化. 自定义策略包注入的启动路径有上述偏差. [完整性测试](../../../platform/core/domain/policy/policy_test.go#L99), [Schema 测试](../../../platform/core/domain/policy/policy_test.go#L247), [确定性求值](../../../platform/core/domain/policy/policy_test.go#L315), [风险与 C 独立准入](../../../platform/core/domain/policy/policy_test.go#L424), [锁后风险回归](../../../platform/core/domain/gateway/gateway_db_test.go#L942). |

## 执行结果

- `openspec validate enforce-domain-dip-and-decompose-services --strict --json`, `mise run test:arch`, `mise run test:vet`, `mise run test:db`, `mise run experiment:test`, `mise run test:fabric:compile`, `mise run ledger:build` 和 `mise run workbench:build` 均通过.
- 项目三模块的无缓存竞态测试和平台全量 `-tags=db -race -count=1` 均通过. macOS 链接器首次找不到 `libresolv`, 设置 `SDKROOT` 为 `xcrun --sdk macosx --show-sdk-path` 的输出后复跑成功.
- 新建隔离 Fabric 实例并运行 `TestFabricLiveFullStackAcceptance`, 部署, 播种, 网关, 钱包, 改派与 MCP 全栈验收通过. 测试结束后已停止该实例的容器. [实机日志](../../../.local/openspec-verify-dip.uWe2VF/fabric-live.log).
