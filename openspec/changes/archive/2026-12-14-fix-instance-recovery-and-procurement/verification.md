# 实例恢复与采购交付核验

## 控制台边界修复后核验结论

**`fix-instance-recovery-and-procurement` 的 4 项警告均已修复并通过复测. 6 项检查全部通过, 0 项阻塞问题, 0 项警告, 0 项建议. 可归档.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)完成 19/19 项. 4 项能力新增 6 条需求, 修改 1 条, 删除和重命名均为 0 条. 全部 7 条需求有实现. |
| 正确性 | 7/7 条需求和 17/17 个场景有通过证据. 本次复测[控制台](specs/embedded-demo-console/spec.md)的 5 个场景, 其余 12 个场景按下方需求与验证证据复核并重跑离线测试. |
| 一致性 | [设计](design.md)的 5 项决策与实现一致. 金额范围限制集中在控制台, 协议和采购场景保留原有整数范围. 包依赖和代码组织符合仓库约定, 未增加依赖. |

### 控制台场景与证据

下表路径相对 `internal/web/`. 控制台接口与响应检查见[实现契约](../../../../docs/IMPLEMENTATION.md).

| 场景 | 实现位置 | 通过证据 |
| --- | --- | --- |
| 决策发生后撤权 | `static/app.js:701-733` | `demo.test.mjs:137-150` 分别显示决策观测区块 10 和撤销事件区块 11. |
| 响应中断或回执不全 | `static/app.js:537-614`, `:808-813` | `demo.test.mjs:152-180`, `:382-491` 覆盖响应中断, 错误操作, 代理, 商品, 数量和金额不符, 混入其他操作的回执. 异常询价不会发起下单, 重试失败保留旧报价, 拒绝决策仍可查. |
| 活动或委托记录不完整 | `static/app.js:800-851`, `:901-923` | `demo.test.mjs:181-227`, `:276-303` 验证活动缺少时间, 摘要混入委托, 深度和修订号越界, 权限重复或含通配符时保留可用数据. 后续合法响应更新缓存. |
| 翻页失败后重试 | `static/app.js:925-957` | `demo.test.mjs:305-380` 覆盖双向失败, 重复, 递增, 非整数和溢出游标. 三页重试可一次返回. 相邻的两个最大正 `int64` 游标可正确区分. |
| 超限金额读写 | `server.go:53-86`, `:122`, `:157-182`, `static/app.js:483-493`, `:860-883`, `:1045-1078` | `server_test.go:200-259`, `demo.test.mjs:208-274` 覆盖创建, 改派, 历史摘要, 两种详情接口和元分换算. 超限写入不调用采购场景, 不发布活动. 旧任务保留告警且禁用改派, 同页其他任务正常刷新. |

### 本次验证范围

- `openspec validate --all --strict` 通过 10/10 项. `node --test internal/web/demo.test.mjs` 通过 20/20 项. `GOFLAGS=-count=1 mise run test`, `go vet ./...`, 指定本机 macOS SDK 的 `CGO_ENABLED=1 go test -race -count=1 ./...`, 主程序和链码构建, Go 格式, JavaScript 和 Shell 语法及 `git diff --check` 均通过.
- 通过临时 Go `-overlay` 接入模拟账本, 真实采购处理器和控制台 HTTP 服务, 使用 Node 模拟 DOM 回放. 两种模式各完成一笔 80000 分订单. 删除询价操作字段后下单请求数不再增加. 5 组异常委托均保留原树, 正常响应恢复刷新.
- 创建和改派均拒绝 9007199254740992 分, 沿用对应 ID 改为 9007199254740991 分后成功. 45 条任务分为 20, 20, 5 条. 首页保留超限旧任务的告警并显示新任务. 第二页返回重复游标时仍在首页, 重试后一次返回首页.
- 本次未启动真实浏览器或 Fabric 实例. 真实 Fabric 的验证范围见下方修复前记录. 本次临时构建和联测文件已清理.

<details>
<summary>控制台边界修复前的核验记录, 保留原始复现条件与结论</summary>

## 本次核验结论

**`fix-instance-recovery-and-procurement` 有 0 项阻塞问题, 4 项警告, 0 项建议. 按 OpenSpec 核验规则可归档. 建议优先修复无效询价仍触发下单及金额范围不一致的问题.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 汇总[任务](tasks.md)完成 15/15 项. 4 项能力共新增 6 条需求, 修改 1 条, 删除和重命名均为 0 条. 7/7 条需求均有实现. |
| 正确性 | 已核对 7/7 条需求和 16/16 个场景. 6 条需求符合预期. 13 个场景通过, [控制台](specs/embedded-demo-console/spec.md)的回执, 委托记录及翻页共 3 个场景各有失败分支. 另发现控制台写入与读取的金额范围不一致. |
| 一致性 | 已核对[设计](design.md)中的 5 项决策及代码组织. 控制台在确认回执, 缓存委托和更新游标前仍有校验遗漏. 其余 4 项决策符合实现. 未发现包依赖或代码模式偏差. |

六项检查均已执行. 上次报告中的 3 组回归用例仍通过. 下列警告来自新增边界检查.

### 警告 (WARNING)

控制台测试使用 Go 的 `web.Handler`, 模拟账本和真实采购处理器生成响应, 再用 `internal/web/demo.test.mjs:39-116` 的模拟 DOM 回放. 故障回放中的下单请求由测试替身接收. 未使用真实浏览器.

1. **无效询价仍会触发一键下单.** `internal/web/static/app.js:525-556`, `:577-579`, `:780-785` 校验任务和商品, 但缺少操作类型和业务字段的一致性检查. 分别删除 `decision.action`, 将其换成 `order.create`, 删除 `quote.quantity`, 或将 `quote.totalCents` 从 80000 改为 -1. 每次都缓存了报价并请求 `/api/demo/order`. 负数用例中决策的 `business.total` 仍为 80000. 对照组将披露字段换成字符串或耗时换成字符串时, 均停在询价且未写入回执.

   在 `validExecution` 按步骤核对 `quote.read` 或 `order.create`, 确认询价数量与请求一致, 金额为正安全整数且与决策中的成交或报价总额一致. 对照 `internal/procurement/commerce_sql.go:58-99` 给 `internal/web/demo.test.mjs:98-104` 补齐正常回执字段. 在 `:307-341` 增加上述单字段异常, 断言旧回执不变且不会发出下单请求.

2. **控制台可创建自身无法读取的任务.** `internal/web/server.go:129-139` 未检查 `int64` 金额是否在 JavaScript 安全整数范围内. `internal/web/static/app.js:787-789`, `:807-808`, `:900-905` 按[实现契约](../../../../docs/IMPLEMENTATION.md)要求安全整数. 经模拟账本的控制台接口依次创建限额为 `9007199254740991`, `9007199254740992`, `100000` 分的任务, 均返回 `ALLOW`. 直接回放未修改的快照, 后两次均报 "状态分区无效 tasks", 仍显示首个任务. 同页中只要有这条超限记录, 其他正常更新也无法显示.

   在控制台创建及改派入口共用金额范围校验, 超过 `9007199254740991` 分时在绑定前返回 `INVALID_SCHEMA`. 对已登记的超限任务, 在控制台投影中明确报告该任务金额不可用, 避免影响同页其他记录或舍入显示. 补测两个相邻边界及后续正常任务的刷新.

3. **非法委托覆盖有效缓存.** `internal/web/static/app.js:791-800`, `:868-874` 接受了剩余深度 -1 或 8, 修订号 -1, 动作为 `["*"]` 或含重复动作的委托. 各组只修改三跳路径的叶委托一处. 详情刷新均返回零错误并替换原树. 随后的合法响应可恢复. 上限为 0 的对照组正确保留了原树.

   依据 `internal/protocol/rights.go:39-47`, `:111-117` 和 `internal/chaincode/identity.go:408`, 在 `validGrant` 检查剩余深度为 0 至 7, 修订号为正安全整数, 权限集合无重复且不含通配符. 在 `internal/web/demo.test.mjs:223-243` 补测拒绝后缓存不变及后续刷新.

4. **损坏的字符串游标会重复写入翻页历史.** `internal/web/static/app.js:900-907`, `:948-955` 仅检查游标为非空字符串. 43 条任务正常分页为 20, 20, 3 条. 以 `before=23` 请求第二页, 仅将响应中的 `tasksBefore` 从 `"3"` 改为 `"23"`. 页面未报错. 恢复正常响应并重试后历史为 `["", "23", "23"]`, 返回一次仍在第二页. `"0"` 和非数字字符串同样会被接受, 而服务端会拒绝这些游标.

   参照 `internal/framework/node.go:64-74` 和 `internal/store/store.go:204-220`, 在发布快照前检查非空游标是正的十进制 int64, 且在已有请求游标时严格递减. 用无损整数比较. 在 `internal/web/demo.test.mjs:245-286` 增加三页用例, 断言损坏响应保留原页, 重试成功后能一次返回.

### 需求与验证证据

下表路径相对 `internal/`, Fabric 脚本路径相对仓库根目录.

| 需求 | 实现位置 | 场景与证据 |
| --- | --- | --- |
| [实例分配丢失与复用保护](specs/multi-instance-demo-cli/spec.md) | `lifecycle/manager.go:504-574`, `:612-725`, `lifecycle/app.go:81-102`, `:574-595` | 2/2 通过. `lifecycle/manager_test.go:623-706` 覆盖无资源, 锁内恢复与多分配. `lifecycle/tokens_test.go:17-49` 验证旧客户端无法取得新令牌及会话地址. |
| 核对底座和首次部署状态 | `lifecycle/manager.go:398-467`, `lifecycle/app.go:173-262`, `store/store.go:54-66`, `infra/fabric/network.sh:74-80` | 4/4 通过. `lifecycle/recovery_test.go:19-202` 与 `store/store_test.go:17` 覆盖根缺失, 密钥不匹配, 容器缺项, 身份生成中断和只读钱包. 另复测真实实例. |
| 未完成引导的路径恢复 | `procurement/peers.go:672-722` | 1/1 通过. `procurement/recovery_test.go:116-184` 在两种模式分别中断 G0, G1, G2 或完成确认, 续签后旧路径保留, 新路径可询价. 另验证断链会报错. |
| [已提交材料交付与改派结果确认](specs/agent-tool-runtime/spec.md) | `procurement/peers.go:101-140`, `procurement/delegation.go:396-441`, `:590-594` | 2/2 通过. `procurement/recovery_test.go:54-114` 与 `procurement/http_test.go:16-46` 覆盖查账失败后原操作 ID 重试, 延迟同步, 重试上限, 取消和摘要不符. 另复测凭证锚点延迟. |
| 多跳出示包容量校验 | `procurement/budget.go:12-33`, `procurement/delegation.go:49-99` | 1/1 通过. `procurement/budget_test.go:12-66` 及临时补测覆盖续签后 1 至 8 跳, 236 字节任务 ID. 约束字符串比预算允许的最大长度多 1 字节时均未绑定 ID 或登记, 缩短 1 字节后同 ID 可询价并下单. |
| [历史区块与控制台回执](specs/embedded-demo-console/spec.md) | `web/static/app.js:525-564`, `:673-704`, `:780-824`, `:862-955` | 4 个场景均已检查. `web/demo.test.mjs:132-145` 验证决策区块 10 与撤销区块 11 分开显示. 其余 3 个场景的失败分支见上文. |
| [撤权异常轮次可追溯](specs/reproducible-procurement-experiments/spec.md) | `exp/dynamic.go:17-26`, `:125-215` | 2/2 通过. `exp/report_test.go:84-147` 与临时补测覆盖放行, 预期拒绝, 其他拒绝和无回执. 第二轮审计查到本轮成交时, 四组均保留原结果和前一轮, 明细及四项汇总仅计一次异常, 实验返回失败. 额外 80 毫秒审计延迟未计入下单耗时. |

### 执行范围

- `openspec validate --all --strict` 通过 10/10 项. `GOFLAGS=-count=1 mise run test`, `go vet ./...`, 指定本机 macOS SDK 的 `CGO_ENABLED=1 go test -race -count=1 ./...`, Go 格式, Shell 与 JavaScript 语法及 `git diff --check` 均通过. `node --test internal/web/demo.test.mjs` 通过 16/16 项. 额外用例通过仓库外的 Go `-overlay` 和 Node 回放执行.
- 从当前源码构建主程序与链码到独立临时工作区. 在首个临时实例停止两个排序节点, 四域仍返回 HTTP 200. 重新启动后 8 个容器运行, 应用 PID 不变, 两种采购模式演练均通过. 修改根记录的管理证书摘要后, 冷热启动均拒绝. 同时移走 T 钱包与根文件时未生成替代材料. 移走实例元数据后, 定向销毁被拒绝, 保留 8 个容器, 1 个网络和 7 个卷.
- 第二个临时实例执行 `grad exp --suite all --samples 1 --revocation-rounds 3`. Exp-1 的 4 组与 Exp-2 的 36 例通过. Exp-3 三轮均为 `ANCESTOR_INACTIVE`, 放行数为 0. Exp-4 的 1, 2, 4, 8 跳均放行. 仅作冒烟验证. 已核对两个实例目录, 实例专属锁及临时工作区所属 Docker 资源均已清理.

</details>

<details>
<summary>上次控制台修复后的核验记录, 保留当时的结论</summary>

## 控制台修复后核验结论

**`fix-instance-recovery-and-procurement` 的 3 项警告均已修复并通过复测. 当前有 0 项阻塞问题, 0 项警告, 0 项建议. 可归档.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)完成 15/15 项. 4 项能力共新增 6 条需求, 修改 1 条, 无删除或重命名. 7/7 条需求均有实现. |
| 正确性 | 16/16 个场景有通过记录. 本轮复测[控制台](specs/embedded-demo-console/spec.md)全部 4 个场景, 其余 12 个场景沿用下方核验记录, 并重跑 Go 离线测试. |
| 一致性 | [设计](design.md)中的 5 项决策均有对应实现. 控制台在写入缓存前校验回执及任务数据, 目标任务页可用后才更新分页位置, 与[实现契约](../../../../docs/IMPLEMENTATION.md)一致. |

### 警告复测

下表路径相对 `internal/web/`. 3 个问题均在修复前用回归测试复现.

| 问题 | 实现和测试 | 复测结果 |
| --- | --- | --- |
| 询价决策损坏后仍下单 | `static/app.js:525-564`, `:780-785`, `demo.test.mjs:307-361` | 演练和审计共用决策校验. `verifiedDisclosures` 为字符串时, 一键演练停在询价, 无新报价或回执入缓存. 保留证据渲染逻辑后, 刷新, 重新询价和下单均成功. |
| 委托数据破坏缓存 | `static/app.js:787-809`, `:862-882`, `demo.test.mjs:203-244` | 任务摘要混入委托列表或金额上限无效时保留旧快照. 详情中金额为字符串, 空值, 小数, 零或超出安全整数范围时保留旧委托树. 后续合法响应能更新缓存. |
| 翻页失败后游标前移 | `static/app.js:885-955`, `demo.test.mjs:245-287` | 双向翻页均覆盖正文中断, 任务列表为 `null`, 列表元素无效, 游标类型错误及服务报告任务页不可用. 失败后自动刷新仍读取原页, 重试成功后可一次返回. |

### 验证范围

- `mise run build`, `mise run test -- -count=1`, `go vet ./...` 和指定本机 macOS SDK 的 `CGO_ENABLED=1 go test -race -count=1 ./...` 均通过. JavaScript 语法检查和 `git diff --check` 通过. `node --test internal/web/demo.test.mjs` 通过 16/16 项, `openspec validate --all --strict` 通过 10/10 项.
- 另用临时 Go `-overlay` 测试启动控制台 HTTP 服务, 由 Node 在模拟 DOM 中执行服务返回的脚本并访问实际接口. P1 成交 80000 分, 详情含 3 跳委托. P2 返回 `POLICY_DENIED`, 订单总数保持 1 笔. 任务从首页 20 条翻至余下 4 条, 一次返回原首页. 本轮使用模拟账本, 未运行真实浏览器或重跑真实 Fabric. 下方保留前次隔离实例验证记录.

</details>

<details>
<summary>控制台修复前的核验记录, 3 项警告已在上文复测</summary>

## 本次核验结论

**`fix-instance-recovery-and-procurement` 有 0 项阻塞问题, 3 项警告, 0 项建议. 按 OpenSpec 核验规则可归档.** 建议优先修复询价回执校验. 在模拟一键演练中, 控制台收到无法渲染的询价回执后仍发出了下单请求.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 汇总 12/12 项完成. 4 项能力共新增 6 条需求, 修改 1 条, 删除和重命名均为 0 条. 7/7 条均有实现. |
| 正确性 | 核对 7/7 条需求和 15/15 个场景. 6 条需求符合预期. 13 个场景通过, 控制台的"响应中断或回执不全"和"活动或委托记录不完整"各有失败分支. 没有跳过的检查. |
| 一致性 | [设计](design.md)中的 5 项决策均已核对. 控制台仍有先更新状态后发现数据无效的路径. 其余决策符合实现, 包依赖, 目录和代码风格未发现明显偏差. |

### 警告 (WARNING)

1. **损坏的询价决策仍可触发下单.** `internal/web/static/app.js:527-559` 只检查部分决策和业务字段. 用 Node 模拟 HTTP 200, 保持任务, 商品, 报价和金额正确, 将 `decision.verifiedDisclosures` 从字符串数组改为字符串 `"role"`. 分步询价写入了报价和回执, 启用了下单, 随后在 `:746` 调用 `join` 出错. 下一次有效状态刷新没有新决策时仍报错. 一键演练在 `:577-579` 继续请求了 `/api/demo/order`. 此处仅观察模拟请求, 未产生真实订单.

   在 `validExecution` 写入状态前复用 `:789-791` 的决策校验, 核对披露字段为字符串数组或空值, 耗时为有限数值, 再检查业务回执. `internal/web/demo.test.mjs:90` 替换了证据渲染函数. 补测时保留真实渲染, 断言无效回执不写入缓存, 一键演练不下单, 下次有效刷新能完成.
2. **委托数据仍可覆盖有效缓存.** `internal/web/static/app.js:775-788` 未校验金额上限. 任务详情中仅把 `rights.constraints["business.amount"].max` 从 `80000` 改为 `"oops"`, `:851-855` 返回零错误并替换旧树, 金额从 `80,000 分` 变为 `NaN 分`. 另在没有详情缓存时, 给当前任务摘要附加 `grants: [null]`, `:884` 先替换快照, `:606-607` 再读取空元素的 ID 并报错.

   在 `validGrant` 校验存在的金额上限. 按 `internal/procurement/observation.go:43-56` 区分摘要和详情, 拒绝摘要中的委托列表或在使用前逐项校验. 在 `internal/web/demo.test.mjs:185` 附近补测两条入口均保留旧值及后续刷新.
3. **翻页失败后任务游标仍前移.** `internal/web/static/app.js:925-934` 在请求前修改游标和历史栈, `:906-917` 失败时未还原. 从首页以 `tasksBefore="20"` 翻到较早任务, 注入正文中断, 快照保留但游标已变为 `"20"`. 重试成功后历史栈为 `["", "20"]`, 点击一次返回仍停在同一页. 这与 [实现契约](../../../../docs/IMPLEMENTATION.md)中保留分页位置的约定不符.

   参照 `internal/web/static/app.js:441-456` 的审计翻页逻辑, 使用候选游标发起读取, 仅在目标任务页通过校验且可用后更新游标和历史栈. 补测向前和向后翻页失败, 重试成功后一次返回原页.

### 需求与证据

下表路径相对 `internal/`, 脚本路径相对仓库根目录.

| 需求 | 实现位置 | 复核结果 |
| --- | --- | --- |
| 实例分配丢失与复用保护 | `lifecycle/manager.go:504-574`, `:612-725`, `lifecycle/app.go:81-102`, `:574-595` | 2 个场景通过. `lifecycle/manager_test.go:623` 和 `lifecycle/tokens_test.go:17` 覆盖空盘点, 锁内复查及同名重建. 实例缺失元数据时定向销毁报错, 8 个容器, 1 个网络, 7 个卷全部保留. |
| 核对底座和首次部署状态 | `lifecycle/manager.go:398-467`, `lifecycle/app.go:173-262`, `store/store.go:54-66`, `infra/fabric/network.sh:74-80` | 4 个场景通过. `lifecycle/recovery_test.go:19`, `:45`, `:119`, `:148` 覆盖根材料丢失, 公私钥不匹配, 运行服务缺项及身份生成失败. 真实实例另核对了排序节点恢复及冷热启动对错误管理身份的拒绝. |
| 未完成引导的路径恢复 | `procurement/peers.go:672-722` | 1 个场景通过. `procurement/recovery_test.go:116-184` 覆盖两种模式下逐跳交付和最终确认中断, 旧路径保留, 新路径询价及断链拒绝. |
| 已提交材料交付与改派结果确认 | `procurement/peers.go:101-140`, `procurement/delegation.go:396-441`, `:590-594` | 2 个场景通过. `procurement/recovery_test.go:54-114`, `procurement/http_test.go:16-46` 验证延迟同步, 重试上限, 取消, 摘要异常及原操作 ID 恢复交付. |
| 多跳出示包容量校验 | `procurement/budget.go:12-33`, `procurement/delegation.go:49-99` | 1 个场景通过. `procurement/budget_test.go:12-66` 及仓库外的 Go 补测验证超限不占用 ID 和合规路径可用. |
| 历史区块与控制台回执 | `web/static/app.js:57-99`, `:527-587`, `:673-704`, `:761-917`, `:925-934` | `web/demo.test.mjs:113-253` 的既有测试通过. 决策区块 10 与撤销事件区块 11 分开显示. 另外 2 个场景的补测偏差见上文. |
| 撤权异常轮次可追溯 | `exp/dynamic.go:17-26`, `:125-215` | 2 个场景通过. `exp/report_test.go:84-147` 验证放行, 拒绝或无回执时审计发现本轮订单, 原结果及计时保留, 明细和四行汇总各计一次. |

### 执行范围

- `openspec validate --all --strict` 通过 10/10 项. `mise run test -- -count=1`, `go vet ./...`, 指定本机 macOS SDK 的 `CGO_ENABLED=1 go test -race -count=1 ./...`, Go 格式, Shell 和 JavaScript 语法, `git diff --check` 及 13 项 Node 测试均通过.
- 仓库外另用 Go `-overlay` 在续签凭证后测试 1 至 8 跳, 任务 ID 均为 236 字节. 超出预算 1 个约束字符被拒, 同 ID 缩短 1 个 ASCII 字节后均可创建, 询价和下单. 控制台补测使用 Node 模拟 DOM 和 HTTP, 保留证据渲染函数.
- 在独立临时工作区构建主程序与链码. 首个临时实例停掉两个排序节点后四域健康检查仍为 200, 重启后 8 个容器运行且应用 PID 不变, 双模式采购演练通过. 修改根记录的管理证书摘要后, 冷热启动均返回 `STATE_CONFLICT: T`. 同时移走钱包和根记录时启动失败, 未创建替代文件.
- 第二个临时实例运行 `grad exp --suite all --samples 1 --revocation-rounds 3`. Exp-1 的 4 组和 Exp-2 的 36 例结果符合预期. Exp-3 三轮均为 `ANCESTOR_INACTIVE`, 事件后放行数均为 0. Exp-4 的 1, 2, 4, 8 跳均放行. 采样仅用于冒烟验证. 已确认两个实例目录, 实例专属锁及该工作区的 Docker 容器, 网络和卷均已清理.

</details>

<details>
<summary>上次修复后核验记录, 保留当时的结论</summary>

## 修复后核验结论

**核验通过, 可以归档.** `fix-instance-recovery-and-procurement` 上次复核的 1 项阻塞问题和 4 项警告均已修复. 原故障用例均通过复测.

| 维度 | 本次结果 |
| --- | --- |
| 完整性 | 12/12 项任务完成. 4 个能力共新增 6 条需求, 修改 1 条, 删除 0 条, 重命名 0 条. OpenSpec 严格校验通过 10/10 项. |
| 正确性 | 7/7 条需求有对应实现, 15/15 个场景有测试或隔离实例验证. 本次核验无跳过项. |
| 一致性 | 实例归属和根身份核对由生命周期模块负责, SQLite 提供只读钱包入口. 引导恢复和报文预算留在采购场景. 未改变协议编码, CSV 格式或依赖边界. |

### 问题分级

- 阻塞问题 (CRITICAL) 0 项. 两种授权模式均能从逐跳交付中断和凭证过期中恢复.
- 警告 (WARNING) 0 项. 已复核根密钥不匹配, 元数据丢失, 控制台嵌套数据损坏和非预期拒绝后的成交统计.
- 建议 (SUGGESTION) 0 项. 未发现需要单列的设计或代码模式偏差.

### 需求与场景

以下路径相对 `internal/`, 另标仓库根目录下的入口和脚本.

| 需求 | 实现 | 场景与核验依据 |
| --- | --- | --- |
| 实例分配丢失与复用保护 | `lifecycle/manager.go:504-569`, `:612-668`, `:714-725`, `lifecycle/app.go:81-102` | `lifecycle/manager_test.go:623` 验证元数据丢失时保留目录和同名资源, 空盘点仍报错, 扫描后恢复的分配不被删除. `lifecycle/tokens_test.go:17` 验证旧客户端无法读取同名新分配的令牌. |
| 核对底座和首次部署状态 | `lifecycle/manager.go:398-470`, `lifecycle/app.go:173-265`, `store/store.go:54-66`, 仓库根下的 `infra/fabric/network.sh:74-80` | `lifecycle/recovery_test.go:19`, `:45`, `:119`, `:148` 分别覆盖根材料同时丢失, 根公钥或钱包私钥不匹配, 底座服务缺项和身份生成中断. `store/store_test.go:17` 验证只读访问可见已提交数据且拒绝写入. |
| 未完成引导的路径恢复 | `procurement/peers.go:672-722` | `procurement/recovery_test.go:116` 在两种模式下分别中断 G0, G1, G2 交付或完成确认. 8 组重试均保留过期路径, 新路径可询价. `:165` 验证断链不会被当作尚未签发的委托. |
| 已提交材料交付与改派结果确认 | `procurement/peers.go:101-138`, `procurement/delegation.go:396-440` | `procurement/recovery_test.go:54`, `:92` 覆盖提交冲突且查账失败后复用原操作 ID, 接收方延迟同步后完成交付. `procurement/http_test.go:16` 核对重试上限, 取消和摘要不符. |
| 多跳出示包容量校验 | `procurement/budget.go:12-33`, `procurement/delegation.go:49-99` | `procurement/budget_test.go:12` 验证超限在绑定前拒绝且同 ID 可重试. 另对 1 至 8 跳逐一复测, 约束多 1 字节时拒绝, 缩短后可询价和下单. |
| 历史区块与控制台回执 | `web/static/app.js:57-100`, `:441-462`, `:527-565`, `:673-705`, `:761-806`, `:844-906`, `:1016-1026` | `web/demo.test.mjs:113-253` 覆盖决策和撤销区块分离, 响应中断, 回执缺项, 活动时间异常, 任务委托损坏和有效响应恢复. 活动流与历史分页拒绝损坏记录. |
| 撤权异常轮次可追溯 | `exp/dynamic.go:16-26`, `:125-210` | `exp/report_test.go:84`, `:115` 验证放行, 拒绝码与订单冲突, 缺少网关回执及无关订单. 另模拟 4 种下单结果且审计查到本轮订单, 均保留原结果, 明细与四项汇总均计 1, 实验返回失败. |

### 验证范围

- `mise run test -- -count=1`, `go vet ./...`, 指定本机 macOS SDK 的 `CGO_ENABLED=1 go test -race -count=1 ./...`, Go 格式, Shell 和 JavaScript 语法, 13 项 Node 测试和 `git diff --check` 均通过. 外部 Go 测试通过 `-overlay` 复跑前次故障用例和容量边界.
- 在独立临时工作区构建主程序和链码. 四域健康时停掉两个排序节点, 重新启动恢复全部 8 个容器并保留服务 PID. 两种授权模式的采购演练均通过. 换入另一把格式有效的根公钥后, 热启动和冷启动均返回 `STATE_CONFLICT: T`. 同时移走钱包和根记录时拒绝重建. 移走实例元数据时定向销毁失败并保留 8 个容器, 恢复元数据后定向清理成功.
- 空 Docker 盘点由隔离命令替身模拟. 仓库根下的 `cmd/grad/main.go:100-107` 将损坏目录显示为 `missing-metadata`, 临时属性显示为 `-`. 两种批量清理命令均报错并保留测试文件.
- 控制台使用 Node 模拟浏览器. 另用真实实例的观测数据核对字段, 包括 47 条登记事件和 12 条委托. 根事件按链码约定允许空 ID. 中断, 异常成交和超限报文采用离线注入.
- 第二个隔离实例运行 `grad exp --suite all --samples 1 --revocation-rounds 3`. Exp-1 的 4 组结果符合预期, Exp-2 完成 36 例, Exp-3 的 3 轮均返回 `ANCESTOR_INACTIVE` 且事件后放行数为 0, Exp-4 的 1, 2, 4, 8 跳均放行. 冒烟采样不用于论文性能统计. 两个临时实例的目录, 实例锁及工作区所属的 Docker 容器, 网络和卷均已清理.

</details>

<details>
<summary>修复前的复核记录, 下列问题已在上文逐项复测</summary>

## 修复前的复核结论

**暂缓归档.** `fix-instance-recovery-and-procurement` 有 1 项阻塞问题和 4 项警告. 两种授权模式在部分委托已登记后中断, 再遇凭证到期时均无法完成引导. 修复后应覆盖各跳中断并重新核验.

| 维度 | 本次结果 |
| --- | --- |
| 完整性 | OpenSpec 汇总为 6/6 项任务已勾选. 4 个能力共新增 6 条需求, 修改 1 条, 无删除或重命名. 7/7 条均能定位实现. |
| 正确性 | 核对 13/13 个场景. 10 个场景符合预期, 3 个场景存在失败分支, 分别涉及中断引导, 不完整响应和批量清理. 另有 2 个超出场景示例的需求偏差, 涉及热启动和撤权审计. |
| 一致性 | 设计与代码模式均已检查. 生命周期, 采购, 控制台和实验的职责划分符合设计, 未新增依赖. 状态更新前校验, 过期路径恢复及订单核对存在下述偏差. |

### 阻塞问题 (CRITICAL)

1. **部分委托已登记时, 缺少按过期绑定恢复引导的处理.** [未完成引导的路径恢复](specs/multi-instance-demo-cli/spec.md) 要求任务仍有效时也能在续签后派生新任务. 参照 `internal/procurement/recovery_test.go:116-154`, 将中断点从 `/bootstrap/complete` 提前至 `/materials/grants/<任务 ID>-G0` 或 `-G1`. 在第 23 小时中断, 再推进 2 小时. 原任务剩余 4 小时, 原路径查询已明确返回 `GRANT_EXPIRED`. 两种模式各重试两次, 均在下一跳返回 `PATH_INVALID`. 在 G2 中断的两组对照均可恢复.

   `internal/procurement/delegation.go:179-215` 复用旧父委托, 新子委托使用续签后的签发者凭证. `internal/protocol/snapshot.go:80-84` 先调用 `internal/protocol/rights.go:120-125` 核对父子凭证 ID, 早于绑定凭证的过期检查. `internal/procurement/peers.go:666-697` 只处理 `GRANT_EXPIRED`, 因此不能派生新任务. 建议在续签后继续签发下一跳前, 核对已登记前缀绑定的原凭证. 确认过期才沿用原到期时间派生新 ID, 保留旧记录. 查询失败或一般的 `PATH_INVALID` 仍应返回错误. 补测两种模式下 G0, G1, G2 分别中断后的重试与询价.

### 警告 (WARNING)

1. **热启动接受与 T 钱包不匹配的根公钥.** 在隔离实例的 `registry/root.json` 中换入另一把格式有效的公钥后, 四域健康时 `grad up` 返回成功. 对同一份材料停机再启动则返回 `STATE_CONFLICT: T`. `internal/lifecycle/manager.go:398-410` 调用的 `internal/lifecycle/app.go:173-190` 只检查根记录格式和钱包文件是否存在. 建议在复用前执行与 `internal/lifecycle/app.go:239-250` 一致的只读核对, 测试错误公钥和错误钱包在冷启动与热启动时均被拒绝.
2. **不完整的嵌套响应会替换有效快照.** `internal/web/static/app.js:827-846` 在检查数组元素前写入快照. 注入缺少 `time` 的活动项后, `recordActivity` 已缓存该项, 渲染报错 `Invalid time value`, 下一次正常刷新仍失败. `internal/web/static/app.js:803-813` 也会缓存 `grants: [null]`, 随后读取委托 ID 报错. 建议先校验活动时间, 委托对象及渲染必需字段, 通过后再更新快照和缓存. 在 `internal/web/demo.test.mjs:126` 附近补测坏响应后保留旧值且下一次刷新成功.
3. **Exp-3 遇到其他拒绝码时可能漏计成交.** `internal/exp/dynamic.go:125-143` 对预期拒绝码 `ANCESTOR_INACTIVE` 执行订单审计. 模拟本轮已有订单且下单返回 `POLICY_DENIED` 或 `STATE_UNAVAILABLE` 时, 实验提前失败, 没有查询订单, 两份 CSV 的 `allowed_after_event` 均为 0. 建议保持收到下单响应时的计时终点, 在异常返回前核对尚不能确定是否成交的轮次, 保留原响应码和实验失败结果. 用上述两组输入检查明细及四行汇总均计 1.
4. **没有 Docker 资源时, 批量清理漏报元数据丢失.** 在模拟 Docker 空盘点中保留实例目录并移走 `instance.json`, `Clean(ctx, true)` 返回成功, 目录仍在. `internal/lifecycle/manager.go:501-520` 跳过加载失败的目录, `internal/lifecycle/manager.go:704-714` 因而没有机会执行锁内核对. 建议将有效实例名下缺失元数据的目录作为待复核项, 在实例锁内重新确认, 仍缺失则保留并汇总错误. 补测首次部署创建 Docker 资源前中断的情况.

### 建议 (SUGGESTION)

未发现需要单列的代码模式或目录组织问题.

### 复核范围与证据

- `openspec validate --all --strict` 通过 10/10 项. `mise run test -- -count=1`, `go vet ./...`, `git diff --check`, Shell 与 JavaScript 语法检查和 11 项 Node 测试通过. 竞态测试首次因找不到 `libresolv` 链接失败, 指定本机 macOS SDK 后 `CGO_ENABLED=1 go test -race -count=1 ./...` 通过.
- 从当前工作区构建主程序和链码到独立临时目录. 首个临时实例停掉两个排序节点后, 四域均返回 HTTP 200. 再次启动恢复 8 个容器并保留原 PID, 两种授权模式的采购演练通过. 冷启动同时缺少钱包与根记录时拒绝创建替代文件. 元数据丢失时定向销毁报错, 8 个容器, 1 个网络和 7 个卷均保留. 恢复元数据后定向清理成功.
- 另一临时实例运行 Exp-3 共 3 轮, 均返回 `ANCESTOR_INACTIVE`, 事件后放行数为 0. 本次两个实例的目录, 实例锁和所属 Docker 资源均已清理. 未重跑其他实验套件.
- 补测使用仓库外的 Go `-overlay` 测试及 Node 模拟环境. 1 至 8 跳逐一验证预算边界, 每组约束字符串比可接受的最大长度多 1 字节时均被拒绝, 同 ID 缩短 1 字节后可询价和下单. 模拟撤权后直接放行, 或返回预期拒绝码但审计有订单, 两种情况均保留原结果, 明细和汇总计 1, 实验返回失败. 其余补测发现的问题见上文.
- 已提交材料的有界重试见 `internal/procurement/peers.go:103-137`, 改派结果确认见 `internal/procurement/delegation.go:396-435`. 预算在 `internal/procurement/delegation.go:49-94` 绑定前检查. `internal/lifecycle/app.go:81-102` 在令牌锁内复核分配. `infra/fabric/network.sh:74-80` 成功后发布身份目录. `internal/web/static/app.js:687-704` 分别展示决策和事件区块. 下方保留前次核验的逐项测试索引.

</details>

<details>
<summary>最初核验记录, 保留当时的任务和结论</summary>

| 维度 | 结果 |
| --- | --- |
| 完整性 | 6/6 项任务完成, 4 个能力的 7 条需求均有实现. |
| 正确性 | 13/13 个场景有测试或隔离实例验证, 覆盖 12 条审查意见. |
| 一致性 | 实例归属与部署检查由生命周期模块负责, 采购预算和交付重试留在场景层. 保留协议与 CSV 格式, 无新增依赖. |

## 需求与证据

下表的 Go 与前端路径相对 `internal/`.

| 需求 | 实现 | 核验 |
| --- | --- | --- |
| 实例分配丢失与复用保护 | `lifecycle/manager.go:602`, `lifecycle/app.go:81` | `lifecycle/manager_test.go:623` 核对前台锁, 损坏目录和多个孤立分配. `lifecycle/tokens_test.go:17` 拒绝旧客户端读取新凭据, 同分配轮换仍可读取. |
| 底座与首次部署 | `lifecycle/manager.go:398`, `lifecycle/app.go:173`, 仓库根下的 `infra/fabric/network.sh:75` | `lifecycle/recovery_test.go:12` 起覆盖根材料丢失, 服务缺项和部分生成失败. 真实实例验证排序节点恢复和根备份恢复. |
| 引导中断恢复 | `procurement/peers.go:666` | `procurement/recovery_test.go:116` 在任务窗口内推进到旧凭证过期, 保留旧记录并验证新路径可询价. |
| 交付与改派确认 | `procurement/peers.go:103`, `procurement/delegation.go:396` | `procurement/recovery_test.go:54` 和 `:92` 模拟并发提交冲突后查账失败和接收域同步延迟. `procurement/http_test.go:16` 核对次数, 取消和摘要不符. |
| 多跳出示包容量 | `procurement/budget.go:12`, `procurement/delegation.go:69` | `procurement/budget_test.go:12` 验证超限不占 ID, 同 ID 减少跳数后可用, 合规的 8 跳约束可询价下单. |
| 控制台历史与回执 | `web/static/app.js:57`, `:527`, `:700`, `:819` | `web/demo.test.mjs:112` 起验证历史观测与后续登记事件, 传输中断, 回执字段缺失, 快照保留和操作 ID 复用. |
| 撤权异常轮次 | `exp/dynamic.go:127` | `exp/report_test.go:84` 和 `:114` 验证响应放行与审计发现异常订单的明细和汇总. |

## 验证范围

- `mise run build`, `mise run test`, `CGO_ENABLED=1 go test -race -count=1 ./...`, `go vet ./...`, Shell 与 JavaScript 语法检查, 11 项 Node 测试和 `openspec validate --all --strict` 通过.
- 隔离实例在四个域健康时停掉两个排序节点. 重跑启动命令后 8 个容器均运行, 服务 PID 不变, 双模式演练通过, 相同操作改派两次返回相同 ID. 停机移走 T 钱包和锚点后拒绝启动, 未生成替代文件. 恢复原文件后可读回同一改派.
- 真实 Fabric 独立运行 Exp-3 一轮, 另以 `--suite all --samples 1 --revocation-rounds 1` 完成四套冒烟测试. Exp-2 共 36 例, Exp-4 的 1/2/4/8 跳均放行. 本次 3 个临时实例的目录, 锁, 容器, 网络和卷均已清理.
- 前端使用 Node 模拟浏览器环境. 异常成交, 故障交付与超限报文由离线测试注入. 容量预算面向内置钱包, 自定义材料仍按实际编码检查. 冒烟数据不作为论文性能统计样本.

## 结论

核验通过, 未发现阻塞问题或警告. 变更可归档.

</details>
