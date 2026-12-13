# decouple-and-harden-auth-framework 核验报告

**3 项警告均已修复. 当前为 0 项阻断, 0 项警告, 1 项建议, 可以归档.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | [任务清单](tasks.md) 共 24 项, 全部完成. 5 份增量规格包含 2 项新增需求和 12 项修改需求. |
| 正确性 | 14/14 项需求均有实现. 现有 32 个场景包含本轮新增的换钥中断恢复场景. 披露约束通过正式准入事务检查业务写入和审计. |
| 一致性 | 变更设计和项目设计均记录了 A/B/C 的签发委托与材料接收职责. 构建和架构守卫通过. |

### 本轮修复与验收

1. **换钥恢复.** 提交前以条件更新持久化当前及候选密钥. 回归依次模拟提交前断连, 提交后确认丢失和钱包切换写入失败. 未提交时仍发布旧文档, 重试复用同一候选公钥. 重开文件型 SQLite 并运行节点引导后, DID 文档摘要与链上新密钥匹配. 后续钱包读取在 Peer 不可用时也能返回该文档. 存储测试验证重复切换成功, 过时写入遭拒. [换钥实现](../../../internal/procurement/rotation.go), [中断与重启回归](../../../internal/procurement/rotation_test.go), [存储回归](../../../internal/store/store_test.go).
2. **披露约束.** 两条签名委托路径分别要求采购部门和研究部门. 同一份真实采购部门凭证在两条路径上各提交一次最小披露和一次含部门的披露. 4 次调用均经过网关验签, OPA 和 SQLite 准入事务. 检查每笔持久化审计及报价数量, 仅披露值匹配的请求生成 1 张报价, 其余 3 笔均记录 `POLICY_DENIED`. [完整准入回归](../../../internal/procurement/constraints_test.go).
3. **节点能力表.** A/B/C 均开启 IssuerDelegator, A/B 另开启 WalletClient, C 另开启 AccessGateway. 已对照装配与委托交付路由同步设计. [变更设计](design.md), [场景装配](../../../internal/procurement/scene.go), [交付路由](../../../internal/procurement/http.go).

- `mise run build`, `mise run test`, 全库 `go vet ./...`, `go test -race -count=1 ./...` 和本变更的 OpenSpec 严格校验通过. 竞态测试使用系统 Clang 与 macOS SDK.
- 隔离 Fabric 实例 `verify-f93d1495eb85` 经 B 域受控接口将 B2 从 `key-1` 轮换至 `key-2`, 公开 JWK 随之改变. 停止并重新启动该实例后, B2 的完整 DID 文档与换钥后相同. 已清理该实例目录及其容器, 网络和卷.
- 本轮真链验证覆盖正常换钥和重启. 中断及确认丢失由故障注入回归覆盖. 完整实验和分域模式的既有验收记录保留在下方.

### 建议

- 非测试 Go 文件共 10064 个物理行, 比设计中的近似区间上界多 564 行. 建议记录接受该差额的理由和统计口径. [设计目标](design.md).

### 本轮修复前的执行证据

- `openspec validate decouple-and-harden-auth-framework --strict`, `mise run build`, `mise run test` 和 `go vet ./...` 通过. 使用本机系统 Clang 和 macOS SDK 完成全库 `go test -race -count=1 ./...`, 覆盖架构守卫和独立网关测试.
- 新建临时 Fabric 实例 `verify-4f5250473854` 运行 Exp-1. 两种授权模式各有一笔 800 元订单返回 `ALLOW`, 一笔 1200 元订单返回 `POLICY_DENIED`. 已核对 CSV 的 4 行预期和实测值, 实例目录和容器均已清理.
- 分域重启, T 离线及完整 Exp-2 至 Exp-4 使用下方既有真链记录. 本轮独立重跑的真链范围为 Exp-1.

## 上次修复与验收

上次报告的 4 项警告均已修复, 1 项建议已纳入常驻测试.

| 发现 | 变更与回归证据 |
| --- | --- |
| DID 解析权限错误 | 正式 HTTP 解析器分别保留 401 和 403 的 `UNAUTHORIZED`, 503 返回 `STATE_UNAVAILABLE`. [适配器测试](../../../internal/procurement/http_test.go) |
| DID 缓存重复解析公钥 | 同一已核验文档按密钥 ID 复用 P-256 公钥. 测试覆盖同一公钥跨合法用途复用, 登记公钥不符, 用途收窄, 同 DID 摘要变更, 淘汰和并发清空. [缓存实现](../../../internal/protocol/did.go), [缓存测试](../../../internal/protocol/did_cache_test.go) |
| HTTP 准入绑定采购 | `accesshttp.Register` 挂载挑战与准入路由, 可独立装配 `framework.Gateway`. 采购使用相同路由并保留报价和订单的响应结构. 替代业务经该入口获得自己的回执及已审计的拒绝响应. [HTTP 入口](../../../internal/accesshttp/handler.go), [网关回归](../../../internal/procurement/commerce_sql_test.go) |
| 框架端口暴露 SQL | SQLite 适配器把处理器绑定到当前事务, 框架在策略和约束通过后执行该操作. 回归的 7 次准入产生 7 条审计和 1 次已提交的业务写入, 覆盖业务部分写入后拒绝回滚及其挑战重放. 架构守卫禁止框架导入 `database/sql`. [存储端口](../../../internal/framework/store.go), [事务](../../../internal/store/transaction.go), [守卫](../../../internal/protocol/architecture_test.go) |
| 自定义企业域回归 | 常驻链码测试使用 NorthLab, PartnerCo, SupplierOrg 及对应 MSP, 通过正式链码入口登记, 认证和验证委托链. 两种根授权模式共用同一套断言. [链码回归](../../../internal/chaincode/registry_test.go) |

### 修复后的验收

- `mise run build`, `mise run test`, `go vet ./...`, 全库 `go test -race -count=1 ./...` 和 OpenSpec 严格校验通过.
- Exp-1 在独立 Fabric 实例 `verify-55366f386551` 上完成 4 行 MCP 验证. 两种模式均允许 800 元订单并拒绝 1200 元订单.
- Exp-4 在独立 Fabric 实例 `verify-5f3464585a6d` 上完成 52 行测量, 覆盖独立存储装配和 1, 2, 4, 8 跳委托. 以上两个实例均已清理.
- 本轮未重跑完整 Exp-2, Exp-3 及分域重启. 前次对应的验收记录见下文. 按非测试 Go 文件物理行统计, 当前为 9983 行.

### 修复前的核验记录

- `mise run build`, `mise run test`, `go vet ./...`, 全库 `go test -race -count=1 ./...` 及本变更的 OpenSpec 严格校验均通过. 竞态测试使用系统 Clang 和 macOS SDK. 当时的临时断言发现了 HTTP 权限错误. 修复前的非测试 Go 文件按物理行统计为 9911 行, 高于[提案](proposal.md)给出的约 8500-9500 行目标.
- 临时实例 `verify-763859545f5f` 经 Exp-1 的 MCP 客户端完成 4 笔验证. 两种模式下, 800 元均为 `ALLOW`, 1200 元均为 `POLICY_DENIED`.
- 临时实例 `verify-3b6f4880db24` 重复执行 `up` 后复用原服务 PID. 给不存在的任务设置风险返回 `PATH_INVALID`. 随后改用四个 `serve --domain` 进程, 全部通过健康检查. 在四域在线和停止 T 后分别执行 `scenario run`, 两种模式下均得到预期的 800 元允许, 1200 元拒绝, 祖先撤销后返回 `ANCESTOR_INACTIVE`. 两个实例均已按名称清理.
- Exp-2 至 Exp-4 的完整实验结果沿用下方既有验收记录. 该轮未重跑这三个完整套件.

## 首轮发现与复核结果

| 首轮发现 | 修复及验证 |
| --- | --- |
| 阻断. 插件可决定最终准入 | 网关验签后通过 `Store.CommitAccess` 消费挑战. 对新操作, 网关取得可信业务事实, 校验策略与签名约束, 再调用业务写入. 挑战, 回执与审计在同一事务中提交. 替代业务处理器回归覆盖约束拒绝, 策略拒绝, 成功和重放, 5 次请求产生 5 条审计, 仅执行 1 次写入. 见 [网关](../../../internal/framework/gateway.go), [事务](../../../internal/store/transaction.go), [回归测试](../../../internal/procurement/commerce_sql_test.go). |
| 警告. 域进程读取全部角色令牌 | 每域读取自己的令牌文件. 单测删除操作端和其他域文件后逐域加载, 并校验角色集合. 实链上暂时移走操作端令牌文件后, 四个独立进程均通过健康检查. 见 [令牌测试](../../../internal/lifecycle/tokens_test.go). |
| 警告. 实验重新打开 C 的存储与签名身份 | Exp-1 至 Exp-3 使用客户端访问域服务. Exp-4 的进程内测量使用内存数据库和专用 Fabric 读取身份, 远程风控与审计走 C 的受控接口. 四组实链实验均通过. 见 [实验入口](../../../internal/exp/run.go), [测量装配](../../../internal/lifecycle/app.go). |
| 警告. 待批准关联读取时未重验 | 链码读取 PENDING 和 ACTIVE 关联时均重验有效性. 回归在到期当秒读到 REVOKED, 并验证批准遭拒. 见 [链码测试](../../../internal/chaincode/registry_test.go). |
| 警告. 引导交付未完成即可标记就绪 | 接收域核对两项任务, 委托及其出示材料, B 另查分配路径和叶子凭证. T 在各域确认后核对链上锚点. 测试覆盖提前通知失败, 健康检查返回 503, 正常交付后各域返回 200. 见 [引导实现](../../../internal/procurement/peers.go), [集成测试](../../../internal/procurement/integration_test.go). |
| 警告. 缺少过期挑战清理断言 | 在到期当秒插入新挑战, 直接检查旧挑战已清理, 仍有效的挑战和新挑战均可读取. 同组测试覆盖委托在提交当秒到期时返回 GRANT_EXPIRED 且未执行业务写入. 见 [存储测试](../../../internal/store/store_test.go). |
| 警告. 控制台偶发关闭超时 | 用同时存在的 SSE 流和未发送请求头的 TCP 连接复现超时. 服务关闭时释放预连接并结束事件流, 让其余活动请求正常退出. 回归分别断言 SSE 到达 EOF 和服务在时限内退出, 开启竞态检测连续 20 次通过. 见 [关闭测试](../../../internal/lifecycle/console_test.go). |
| 建议. 通用审计依赖采购金额 | 决策通过 `business` 保存类型化属性. 采购插件提供金额, 策略和控制台从采购事实读取. 替代业务处理器使用同一网关与审计接口. 见 [决策类型](../../../internal/framework/store.go), [采购插件](../../../internal/procurement/commerce_sql.go), [采购策略](../../../internal/policy/procurement.rego). |

## 修复前的需求与验收范围

5 份增量规格共 14 项需求 (新增 2 项, 修改 12 项), 31 个场景. 下表列出各组证据. [设计](design.md) 与 [实现契约](../../../docs/IMPLEMENTATION.md) 已同步框架, 业务插件和实验装配的职责.

| 规格 | 需求 / 场景 | 核验证据 |
| --- | --- | --- |
| [协议](specs/verifiable-protocol/spec.md) | 3 / 5 | DID 文档与缓存, 逐跳收缩, 持有者绑定, 叶子披露和撤销拒因的协议测试, 以及架构依赖守卫. |
| [登记链码](specs/authorization-registry/spec.md) | 3 / 10 | 两种根授权模式下的登记, 身份与关联生命周期, 委托收缩, 权威撤销和版本冲突测试. |
| [网关](specs/direct-access-gateway/spec.md) | 3 / 8 | 签名证据进入正式网关后的并发幂等, 挑战重放, 过期, 风控及回执复用测试. 真实 SD-JWT 披露匹配, 隐藏与不匹配由约束测试覆盖. 同报价换键由实链实验复核. |
| [工具与钱包](specs/agent-tool-runtime/spec.md) | 2 / 4 | MCP 角色工具与调用鉴权测试, 账号承诺持久化测试, 分进程委托与采购审计. |
| [启动与隔离](specs/multi-instance-demo-cli/spec.md) | 3 / 4 | 管理器与控制台测试, 双任务引导健康检查, 临时实例冷启动, 分域重启与钱包文件检查. |

## 上轮执行结果

- 构建, 离线测试, 架构守卫, `go vet ./...`, 全库 `go test -race -count=1 ./...` 和 OpenSpec 严格校验均通过.
- 最新构建在临时 Fabric 实例 `verify-695437713341` 上跑通 Exp-1 至 Exp-4, 四组分别记录 4, 24, 13, 52 行. Exp-2 的 `quote-consumed` 使用新挑战和新幂等键重复消费同一报价, 返回 `STATE_CONFLICT`, 新增订单数为 0.
- 单进程, 四域独立进程, 停止 T 后保留 A/B/C 三种运行状态均跑通两种授权模式. 每种情况下 800 元订单获准, 1200 元订单返回 `POLICY_DENIED`, 祖先撤销后的访问返回 `ANCESTOR_INACTIVE`.
- 分域重启后核对四个进程打开的 SQLite 文件, 各进程只打开本域数据库. 验收结束后按名称删除临时实例, 核对实例目录和对应容器均已清理.
- 本次验收使用新建实例. 按项目 v1.0.0 前的数据兼容约定, 此变更未迁移旧实例的历史订单回执和审计字段.
