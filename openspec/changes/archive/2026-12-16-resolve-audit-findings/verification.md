# 审查修复逐项复核

## 结论

以原报告去重后的 71 项为准, 逐一核对原触发条件, 当前调用链和回归证据. 补修后没有发现仍能按原条件触发的确认项. 表中列的是修复后的行为, 测试名可直接在仓库内查找. [任务与运行结果](tasks.md)另列构建与集成验证范围.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | 11/11 项任务完成. 71 个编号与原登记表一一对应, P1 为 1 项, P2 为 14 项, P3 为 38 项, P4 为 18 项. |
| 正确性 | 7 份变更规范中的 9 条需求和 25 个场景均有实现与验证依据. 具体证据按下表编号追溯. |
| 一致性 | 保持单一 Go 模块. 受控域间 HTTP, 钱包条件更新, SQLite 事务与登记验证仍由相应模块负责. 7 份现行规范已同步. |

## 本轮补修

- 实例管理在复用服务等待期间复查进程是否退出. 处理包装脚本非零退出且后代仍占输出管道的情形. 拒绝含重复键的实例元数据和部署查询, 在发布部署文件前再检查取消信号.
- 到期续签固定选定的密钥版本. 若签名前恰逢换钥, 不会自动认可新密钥. 非法批次标记不能被当作已完成. 改派的临时暂停不能掩盖原绑定凭证的永久过期.
- 回执为空时也检查完整响应. 业务事实过大, 无法编码或幂等记录损坏时, 保留拒绝审计, 不重复执行业务. 域权威按任务范围返回, 无关配置增长不挤占已有路径的快照预算.
- 控制台忽略风控写入前的旧响应, 重查被重连中断的任务页, 防止迟到的工具步骤抢回旧选择. 实验核对钱包摘要, 任务和操作, 不再把空响应计作明确放行.

## 契约与实现对应

代码路径相对仓库根目录. 每个编号可在后文查到对应的用例或现场验证.

| 需求 | 场景数 | 实现位置与对应编号 |
| --- | ---: | --- |
| 证据包逐跳收缩与持有者绑定 | 2 | `internal/protocol/snapshot.go:65`, `internal/protocol/rights.go:62`. A08, B09, R07, R11. |
| 紧凑材料大小和时间错误 | 1 | `internal/protocol/signature.go:44`, `internal/protocol/credential.go:171`. R07, R10. |
| 登记与历史预算 | 3 | `internal/chaincode/registry.go:260`, `internal/chaincode/registry.go:315`, `internal/chaincode/grant.go:54`, `internal/protocol/snapshot.go:28`. R09, R17. |
| 回执与提交结果 | 4 | `internal/framework/gateway.go:78`, `internal/store/transaction.go:24`. A10, B12, W13. |
| 材料交付与恢复 | 5 | `internal/procurement/scene.go:497`, `internal/procurement/peers.go:643`, `internal/procurement/delegation.go:184` 和 `517`, `internal/demoagent/runner.go:104`. B01, B02, B04, B05, B11, B16, B17. |
| 实例切换与部分观测 | 3 | `internal/procurement/observation.go:73`, `internal/web/static/app.js:1081` 和 `1682`. A01, B03, W04-W07, W12, W19, W22-W24. |
| 演示日志与场景命令 | 2 | `cmd/grad/main.go:223`, `internal/exp/demo.go:20`. A07, A09, R18, 两种模式真链演练. |
| 命令结果与实例证据 | 3 | `internal/lifecycle/manager.go:111` 和 `280`, `internal/lifecycle/deploy.go:109`, `internal/lifecycle/process.go:182`. R01-R06, R12, R15, R16, R21-R24. |
| 撤权查账与回执确认 | 2 | `internal/exp/functional.go:135`, `internal/exp/dynamic.go:170`. W08, W09, W20, W21. |

## 逐项结果

### 主审 (9 项)

| 原编号 | 级别 | 原触发条件 | 修复结果与核验依据 |
| --- | --- | --- | --- |
| A01 | P3 | 概览和多买家就绪串行查询超时 | 单次并发上限为 4, 保持输入顺序并保留本地审计. `TestBoundedObservationReads` 覆盖 0, 1, 20 条及取消, `TestReadinessChecksEachRosterInParallel` 验证单买家与双买家. |
| A02 | P4 | 登记规范仍引用 RP 夹具 | 逐句核对 authorization-registry 的 Purpose 与 Root.AuthorizedIssuer, VerifyChainState, RegistryChanged 及历史接口. 历史归档未变. |
| A03 | P4 | 装配位置和采购 SQL 依赖表述不准确 | 对照 cmd/grad, lifecycle/app.go 和 procurement/commerce_sql.go. AGENTS.md 与实现契约已写明实际装配及 SQLite 依赖, `TestArchitecture` 与 `TestIndependentGateway` 通过. |
| A04 | P3 | 单独执行非管理员事件子测试时父断言失败 | `TestHTTPEventsRequiresGatewayAdmin` 按每行的调用增量断言, 独立进程复跑所有子项均通过. |
| A05 | P4 | 仅给出 shell 环境变量示例 | README.md 已提供独立裸键 .env 示例. 对照 readLocal 与 `TestLocalModelConfiguration` 核实引用符, 进程值优先和显式空值. |
| A07 | P3 | 拼错场景或风控操作返回成功 | 三个业务命令组统一拒绝多余参数, 保留无参数帮助. `TestScenarioAndGrantCommands` 与 `TestOutputFailureAndGroupHelp` 通过. |
| A08 | P4 | 受众键 audience 与实现 aud 不一致 | 规范及样例统一用 aud, `TestAccessRequestWireAudience` 验证字节往返及拒绝未知键. |
| A09 | P3 | 盘点或演练输出失败仍成功 | 结果写入失败上报, 已有副作用时提示核对. `TestInventoryReportsBrokenOutput` 和 `TestOutputFailureAndGroupHelp` 覆盖管道错误及短写. 核对 faultTolerance 的延迟恢复路径. |
| A10 | P3 | 无法编码的回执仍提交并返回空成功 | 提交前验证完整响应, 无效回执及超限业务事实回滚并保留拒绝审计. `TestOnlyCommittedReceiptsAreReturned`, `TestInvalidStoredReceiptCannotAuthorizeOrRepeatBusiness` 和 `TestWriteJSONEncodesBeforeSendingStatus` 通过. |

### 采购与存储 (18 项)

| 原编号 | 级别 | 原触发条件 | 修复结果与核验依据 |
| --- | --- | --- | --- |
| B01 | P2 | 已登记但未交付的凭证被新任务引用 | 发布指针后置. `TestCredentialPublicationRecovery` 覆盖 A1 或 IA 换钥, 单人或整域重签, A/B/C 任一接收方中断, 共 9 种组合. 恢复后原任务可询价. |
| B02 | P2 | 凭证过期使未提交委托长期卡住 | `TestNewTaskStraddlesCredentialExpiry` 和 `TestRenewUncommittedGrantOnlyAfterConfirmingAbsence` 验证先查登记, 同版本换签和保留旧草稿. 读取失败不换签. |
| B03 | P3 | 满页事件, 订单和降级汇总无法解码 | `TestFullReadOnlyProjections` 以转义长标识, 256 个事件, 200 笔订单及双重故障核对收发. 仅三条只读路径使用 1 MiB 预算. |
| B04 | P3 | 取消回复被订单日志阻塞 | 在终态及收据固定后唤醒取消方, 关闭时再等活动上报. `TestCancelReturnsWhileOrderActivityIsPending` 与 `TestAcceptedCancelKeepsReceiptAfterNextStart` 验证两轮交错. |
| B05 | P4 | 旧运行标识误报暂时忙碌 | `TestAtomicStartAndCancel` 和 `TestAcceptedCancelKeepsReceiptAfterNextStart` 对照当前请求幂等, 旧 ID 冲突和下一 ID 忙碌. |
| B06 | P3 | 到期测试依赖前一个测试创建任务 | 续期用例自行创建 prior-to-renewal. `TestProcurementAndSecurityBoundaries` 下 expiry_renews 子测试独立通过. |
| B07 | P3 | 每次委托解码同任务全部签名 | 钱包按任务及受托者筛选并按 ID 分页. `TestDelegateReadsOnlyMatchingParent` 与 `TestTaskPagesAndGrantIndex` 核对读取和排序. |
| B08 | P3 | 近期订单需要整表排序 | `TestRecentOrdersUseCreationIndexes` 通过 EXPLAIN QUERY PLAN 核对全局和单人查询, 均使用索引且无临时排序. |
| B09 | P3 | 大枚举子集逐值重复扫描父集合 | 大集合按映射查找, `TestLargeEnumerationSubset` 验证逆序及末项扩权, `BenchmarkEnumerationSubset` 比较 1 至 8192 个值. |
| B10 | P2 | 退出主体使全域续期失败 | 就绪和维护共用活跃主体筛选. `TestInactiveHoldersDoNotBlockRenewal` 覆盖暂停后恢复, 永久撤销和单凭证撤销. |
| B11 | P2 | 迟到重签覆盖新指针 | 首次发布只写一次, 同 ID 补发不改指针, 后续更新比较旧值. `TestLateCredentialPointerCannotUndoRenewal` 与 `TestReplaceWalletMaterialRejectsStaleWriter` 验证. |
| B12 | P3 | 无幂等键的拒绝携带已回滚回执 | 拒绝统一移除回执, 仅在拒绝无法编码时省略业务事实. `TestOnlyCommittedReceiptsAreReturned` 验证有键和无键挑战重放及审计, `TestProcurementAndSecurityBoundaries`/gateway_contract 复核 HTTP. |
| B13 | P4 | 读取超限配置只接受了前半段 | `TestLocalConfigRejectsPartialFile` 覆盖恰好 1 MiB, 赋值跨界及环境完整时无需读文件. 超限整体失败. |
| B14 | P3 | 子测试断言终止父测试 | check 显式接收当前 testing.T. 使用临时 Go overlay 只让一项断言失败, 错误归属该子测试, 下一兄弟用例仍通过. 正常源码全量通过. |
| B16 | P2 | 同密钥多轮重签复用过期完成标记 | 按批次确认, 防迟到写回. `TestLateIssuerCompletionCannotClearNewBatch`, `TestCorruptReissueProgressIsNotCompletion` 和 `TestRenewalDoesNotAdoptRotatedKeys` 覆盖换钥及损坏标记. |
| B17 | P3 | 暂停掩盖不可恢复的交付 | `TestReplacementTerminalStatesOverrideSuspension` 和 `TestSuspensionCannotExtendPinnedCredential` 核对尚未生效, 暂停, 任务取消及原凭证先于委托到期时的错误和已提交 ID. |
| B18 | P3 | 引导标记读取失败被当成首次初始化 | `TestBootstrapMarkerFailureIsNotFirstUse` 覆盖钱包错误, 损坏值和 null. 对照 lifecycle/app.go 维护循环, 读失败不执行引导. |
| B19 | P4 | 订单和回执唯一键列名混淆 | `TestPurchaseIdempotencyColumns` 用 SQLite 的 pragma_index_list 和 pragma_index_info 实查唯一键. 订单用 task_id, 回执用 task, 两者均用 idem. |

### 运行环境与协议 (21 项)

| 原编号 | 级别 | 原触发条件 | 修复结果与核验依据 |
| --- | --- | --- | --- |
| R01 | P1 | 命令警告混入清理参数 | 分离标准输出和诊断, `TestListAndCleanEphemeralResources` 验证警告不进入删除命令. |
| R02 | P2 | 等锁时取消仍写入分配 | 实例, 分配及令牌锁响应取消并复核 inode, `TestCancelledOperationsDoNotClaimOrPublish`. |
| R03 | P2 | 子服务启动即退仍等就绪 | 跟踪子进程退出并复查复用进程的 PID, `TestServiceStartupTracksExit` 和 `TestReusedServiceExitsBeforeReadiness`. |
| R04 | P2 | 损坏的元数据让实例从盘点消失 | 保留异常行并阻止占用未知端口, `TestStopReservedAndDamagedAllocations` 覆盖截断, 重复键和越界. |
| R05 | P3 | 仅预留的实例缺少 network.env | 首次预留可幂等停机, 已部署后丢配置仍报错, `TestStopReservedAndDamagedAllocations`. |
| R06 | P3 | 仅有摘要标记即复用工具 | 持锁核验可执行文件和配置并按需重装, `TestFabricToolsInstalledOnceAndRepaired`. |
| R07 | P2 | 已取消任务到期后误报委托过期 | 先核验有效路径和任务取消状态, `TestSnapshotAndEvidence` 覆盖到期前后, 读取失败和暂停, `TestIndependentGateway` 验证拒绝. |
| R09 | P3 | 同一键 350 条历史超出 256 KiB | 以交易 ID 续读更早记录, `TestHistoryPagesPreserveSameSecondCommits` 和 `TestHistoryAtRecordLimit` 覆盖同秒并发新增及最大记录. |
| R10 | P3 | 委托签发成功后同库无法解码 | 紧凑材料生成后检查最终长度, `TestCompactGrantRoundTrip` 验证最大可签载荷往返及再增一字节拒绝, `TestCompactBudgets` 覆盖披露和绑定. |
| R11 | P3 | 替代账本以签发者充当资源所有者 | 分设签发者和所有者, `TestRegistryTransitionsAndSnapshot` 在合约桩完成同域档案授权及快照验证, `TestIndependentGateway` 复核准入. |
| R12 | P2 | 取消脚本后子进程仍在运行 | 取消及失败时终止本次进程组, `TestCommandStreamsAndCancellation` 覆盖父进程非零退出且子进程持有输出管道. |
| R15 | P2 | 批准或提交查询失败仍写入 | 所有列表先读后写, `TestDeploymentRequiresSuccessfulProbes` 覆盖超时, 版本冲突和重复键. |
| R16 | P3 | 仅用 HTTP 状态推断 Fabric 停机 | 分列 HTTP 就绪与容器运行数和总数, `TestHTTPInventorySeparatesSlowAndPartialServices` 和 `TestListAndCleanEphemeralResources`. |
| R17 | P3 | 单条合规的多跳快照及任务取消时超限 | 登记前校验完整快照, 预留状态及修订空间, 仅返回任务所用权威映射. `TestRegistryTransitionsAndSnapshot` 覆盖 90000 字节约束, 无关新增范围及临界取消. |
| R18 | P4 | 检视承诺列出全部任务却只读取钱包 | 规范和 CLI 限定 A 钱包业务任务. `TestInspectTrustChainGrantTreeAndDecisions` 与真链演练核对业务任务存在, 容错探针单列且不进入 inspect. |
| R19 | P3 | 第 20 次加入成功却报错 | 最后一次加入后再查成员状态, `TestJoinChecksLastAttempt` 覆盖两类节点. |
| R20 | P4 | 忽略 65535 结尾端口段 | 搜索接受排他上界 65536, `TestFreeRangeIncludesLastPort`. |
| R21 | P3 | 实例目录尚在但元数据丢失仍报停机成功 | 区分目录和文件缺失, 保留现场并返回错误, `TestStopReservedAndDamagedAllocations`. |
| R22 | P4 | 回收孤立分配后残留令牌锁 | 持锁退役两类锁文件, `TestCleanupReportsVanishedAllocationAndRetiresLocks`. |
| R23 | P3 | 自动清理遇目录消失或同名重建静默跳过 | 按原分配复查并报告残留, 保留新实例, `TestCleanupReportsVanishedAllocationAndRetiresLocks`. |
| R24 | P3 | 同字节副本丢执行位后升级无效 | `TestChaincodeChangeRequiresExplicitUpdate` 验证普通启动拒绝并由显式升级恢复 0755, RD1 的已部署副本缺失同样处理. |

### 控制台, 实验与论文 (23 项)

| 原编号 | 级别 | 原触发条件 | 修复结果与核验依据 |
| --- | --- | --- | --- |
| W01 | P4 | 论文第 5 章已填实测, 入口仍标待填 | 对照 paper/README.md 和 thesis.md 第 5 章, 区分已有实测和待展开的讨论. |
| W02 | P4 | 参考资料混用旧实验配置编号 | 对照正式样本 comparison.csv 和本轮 Exp-4, 配置均为 C0/B0/B1/B2. references.md 保留文献 B3, 另说明买家名. |
| W03 | P3 | 将应用换钥写成管理账户恢复 | 论文第 1 章和第 3.3 节与 rotation.go 对齐, 明确依赖原管理身份及钱包. `TestRejectRestoredStaleKey` 检查恢复限制. |
| W04 | P2 | 取消回执与新运行查询交错丢失占用 | 合并补查, 失败后继续轮询. Node 用例 a superseded occupancy poll 覆盖旧轮取消, 新轮占用及页面关闭. |
| W05 | P3 | 订单翻页后已打开的证据仍缺回执 | 按任务和请求摘要重新匹配, 翻页失败保留原证据. Node 用例 audit evidence tracks independently paged order receipts. |
| W06 | P2 | 后台刷新移除键盘焦点 | 相同数据复用节点, 替换后恢复同一动作或所在区域. Node 用例 identical updates preserve controls. |
| W07 | P3 | 799.99999999999999 元被进位 | 按十进制文本精确换算, 非整数分拒绝提交. Node 用例 precision beyond cents 覆盖小数, 指数及上界. |
| W08 | P3 | 撤销后查账失败记为零漏放 | 明细标 ERROR, 未知留空, 汇总单列 unconfirmed, 保留明确放行. `TestRevocationAuditFailureKeepsUncertaintyAndPositiveEvidence` 和 `TestRevocationRequiresCurrentOrderDecision`. |
| W09 | P3 | 实验将空回执或错配回执当成功 | 解引用前核对主体, 任务, 商品, 金额和请求摘要, 拒绝矛盾回执. `TestAllowedReceiptsMatchCurrentPurchase` 和 `TestFunctionalRejectsIncompletePurchaseEvidence`. |
| W10 | P3 | Go 成功样例无法被前端消费 | Go 用 checkBrowserResponse 核对 testdata/console.json, Node 用例 the browser accepts the Go handler 读取同一组状态, 历史, 回执及运行响应. |
| W11 | P4 | 事务计时未注明截止点 | 审计明细标明事务至审计写入前, Node 用例 audit shows execution 核对文字. |
| W12 | P2 | 概览与详情显示不同当前风控 | 成功读取共享状态, 失败标为上次观测, 写入确认后忽略旧读. Node 用例 the latest successful risk 和 delayed task and overview reads. |
| W13 | P3 | 未读取状态被当成缓存未命中 | 利用 stateRead 区分未执行, 未记录及命中情况. Node 用例 audit shows execution 覆盖四种显示. |
| W14 | P3 | Hub 在首次发布前关闭 | 12 个订阅者收到首次发布再并发关闭, `TestHubConcurrentPublishSubscribeAndClose` 在竞态检测下连续通过 10 次. |
| W15 | P4 | 非 BMP 采购目标计数不一致 | 前端按 Unicode 码点计数, Node 用例 precision beyond cents and oversized Unicode goals 覆盖 299, 300 和 301 个字符. |
| W16 | P3 | 已过期或取消任务仍能重试 | 保留失效状态, 禁止复用原委托. Node 用例 cancelled or expired tasks 覆盖计时及翻页. |
| W17 | P4 | 行内证据样式无对应节点 | 静态检查 internal/web/static 已无 evidence-row, app.js 生成 evidence-list 供 app.css 布局. |
| W19 | P3 | 登记失败仍显示登记中并允许重试旧任务 | 显示未确认, 旧工具步骤迟到也要用户重新选择. Node 用例 failed registration 及 a late model step after a lost start reply. |
| W20 | P4 | 动态实验意外放行时输出格式错误 | 比较结果与错误原因分别构造, `TestUnexpectedStepResult` 验证无错误时文案及有错误时原因可追溯. |
| W21 | P4 | 模拟订单首页游标窄化溢出 | 先按 int64 取页尾再转 int, `TestPairedOrderAuditWalksAllPages` 覆盖 203 笔跨页数据和读取失败. |
| W22 | P3 | 忙碌时第二次确认被静默忽略 | 确认前检查忙碌状态并同步禁用刷新后的控件. Node 用例 trust writes lock existing and refreshed controls. |
| W23 | P3 | 同端口新分配显示原实例历史 | 分配标识变化时停止更新, 清会话并重载, 同分配保留历史. Node 用例 reconnection drops delayed high activity IDs 和 reconnection retries the requested task page. |
| W24 | P4 | 跨日决策和订单仅显示时刻 | 保留机器可读时间并显示本地年月日. Node 用例 audit evidence tracks independently paged order receipts 在上海和纽约时区均通过. |

## 验证边界

- R01, R12, R15 等异常路径主要由受控命令或子进程测试验证. 真链复核覆盖正常部署, 已部署定义复用, 两种授权, 排序节点故障恢复和重启. 历史分页通过合约桩验证, 续读时仍须从最新交易遍历到游标.
- W18 独立于 71 项. 已验证模拟断流, 旧响应迟到和翻页中断. 真实 C 服务正常关停时是否出现同一时序仍未证实. W21 通过宿主机测试和 Linux/386 交叉编译, 没有在 32 位目标机运行.
- 本轮未运行真链 Exp-2 或外部模型. Exp-4 是小样本核验, 不替换论文测量. 旧布尔重签标记不自动转换. 完整域信息通过单键 Read 获取, 新签发的认证仍须满足整包限制. 详见[接口契约](../../../../docs/IMPLEMENTATION.md)和[使用说明](../../../../README.md).

上述核验范围内未发现遗留的阻断项或待修复警告. 无新增建议项.
