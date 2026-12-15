# 单智能体委托采购核验

## 本次核验结论

**`simplify-delegated-procurement` 的 3 项控制台警告均已修复. 严重问题 0 项, 警告 0 项, 建议 0 项. 可进入归档流程.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | [任务](tasks.md) 39/39 项已完成. 新增 6 项和修改 22 项均有实现. 已确认 8 项移除, 无重命名. |
| 正确性 | 28/28 项要求已映射. 98 个规范场景的依据见下方核验记录. 本轮针对[控制台](specs/embedded-demo-console/spec.md)重新回放 10 例, 通过数从 5 例增至 10 例. |
| 一致性 | 4 项[设计决策](design.md)均有实现依据. 本轮调整页面的回执核对和重试判断, 保持实例占用与本页证据分离. 未改变协议, 模块边界或依赖. |

### 修复与回归证据

1. **6.17 审计顺序与分页.** 修复前, 拒绝排在放行之前或只查到拒绝和订单时, 页面允许复用委托. 现在按原任务, B1, 报价和请求摘要核对. 两种排序均确认 800 元成交. 仅有订单或放行时保持待核对, 翻页补全后确认成交, 期间未发出重试请求. 见 `internal/web/static/app.js:707-732,1163-1195` 和 `internal/web/demo.test.mjs:1539-1587`.
2. **6.18 拒绝与请求归属.** 修复前, 删除已验证买家的决策摘要即可重试. 现在模型下单必须对应本轮报价和有效的钱包摘要, 已验证买家的决策还须带相同摘要. 缺失, 格式错误或不一致时保持待核对. 保留持有者验证前不含已验证身份与请求事实的早期拒绝. 见 `internal/web/static/app.js:734-740,958-974` 和 `internal/web/demo.test.mjs:1349-1393`.
3. **6.19 迟到终态.** 修复前, 取消终态返回同一位置的完整回执时, 成交和拒绝均仍显示待核对. 现在按原运行, 步骤位置, 报价和摘要原位补全. 已确认成交优先于先前拒绝, 只有明确拒绝且实例空闲时才可手动重试. 重复响应未新增下单步骤, 未改变选中证据, 接替运行或下一运行标识. 见 `internal/web/static/app.js:983-1078` 和 `internal/web/demo.test.mjs:768-828`.

### 验证范围

- `node --test internal/web/demo.test.mjs` 通过 78/78 项, `openspec validate --all --strict` 通过 10/10 项. 额外的 10 例回放使用内存页面和模拟响应, 同时核对显示结果, 按钮状态和发出的启动请求.
- `mise run build`, `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法及 `git diff --check` 通过. `demoagent`, `procurement`, `exp`, `web` 和 `lifecycle` 5 个包通过竞态检测.
- 本轮未重跑真实模型, 交互式浏览器或 Fabric 实验. 其他场景沿用下方实现映射和既有验收材料. 未同步主规范或归档.

<details>
<summary>修复工具名缺失与取消期间运行接替后的核验记录</summary>

## 本次核验结论

**`simplify-delegated-procurement` 的两项警告均已修复. 严重问题 0 项, 警告 0 项, 建议 0 项. 可进入归档流程.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | [任务](tasks.md) 36/36 项已完成, 6 项新增与 22 项修改均有实现. 已确认 8 项移除, 无重命名. |
| 正确性 | 28/28 项新增或修改要求已映射. 98 个场景的依据见下方核验记录. 本次补测了工具名缺失和取消回执返回前新运行接替的情况. |
| 一致性 | 4 项[设计决策](design.md)均有实现依据. 控制台按本轮订单证据判断能否重试, B 按受理时的会话返回取消结果. 实例隔离和模块依赖保持不变. |

### 警告修复与回归结果

1. **待核对的订单禁止重试.** 修复前, 缺少工具名时页面仍能发送新运行请求. 现在会保留本轮原报价和钱包请求摘要, 即便工具名为空或结果码同时缺失, 也会阻止按钮和启动逻辑复用该委托. 在先询 P1, 再询 P2 的回放中, 审计确认 P1 成交后仍不能重试. 查到匹配的下单拒绝后可手动重试. 正常询价未下单的行为不变. 见 `internal/web/static/app.js:607-615,943-990,1130-1152` 和 `internal/web/demo.test.mjs:1178-1197,1350-1400`.
2. **已受理的取消保留原运行终态.** 修复前, 新运行接替会使已受理的取消返回 `RUN_CONFLICT`. 现在取消请求先绑定原会话和当时的 `nextRunId`, 等订单收尾后返回原运行快照. 接替后新发的旧标识取消仍被拒绝, 新运行继续独立执行. 用上次的内存模型和钱包回放, 无接替和另一任务接替两组各 5/5 次返回原运行的取消终态及 800 元成交回执, 每次只下单一次. 见 `internal/demoagent/runner.go:54-62,185-204` 和 `internal/demoagent/runner_test.go:178-228`.

### 验证范围

- `mise run build`, `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法及 `git diff --check` 通过. `internal/demoagent`, `internal/web` 和 `internal/lifecycle` 通过竞态检测, 其中启动, 取消及下单中断相关的 3 个测试重复 10 次通过.
- `node --test internal/web/demo.test.mjs` 通过 70/70 项. `openspec validate --all --strict` 通过 10/10 项. 本次按既有契约修复两项偏差, 其余场景沿用下方实现映射和验收依据. 修复后未重跑真实模型, 交互式浏览器或 Fabric 实验. 未同步主规范或归档.

</details>

<details>
<summary>补测工具名缺失和取消回执返回前运行接替时的核验记录</summary>

## 本次核验结论

**`simplify-delegated-procurement` 有 0 项严重问题, 2 项警告, 0 项建议. 可进入归档流程, 建议先处理下方两项警告.** 两个问题分别影响待核对订单的手动重试和已受理取消的回执. 本次没有观测到重复成交或订单丢失.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 汇总[任务](tasks.md) 36/36 项已完成, 无不可读的跟踪文件. 5 份增量共新增 6 项, 修改 22 项, 全部找到实现. 8 项移除均已按同名基线核对, 无重命名. |
| 正确性 | 已映射 28/28 项新增或修改要求, 对照实现, 测试和验收记录核查 98 个场景. 额外回放发现 2 处偏差. |
| 一致性 | 已核对[设计](design.md)的 4 项决策及代码组织. 单模块依赖边界和按需装配买家符合设计. 第 3 和第 4 项决策涉及的订单确认和运行切换存在下述偏差. |

### 严重问题 (CRITICAL)

无. 6 项适用检查均已执行.

### 警告 (WARNING)

#### 1. 页面显示订单待核对时仍允许用同一委托重试

[控制台规范](specs/embedded-demo-console/spec.md#requirement-通过操作会话控制模型采购)要求无法排除已下单时禁止重试. 在 `internal/web/demo.test.mjs:787-809,1350-1373` 的模拟页面中, 本页发起采购并收到有效 P1 报价. 最后一步保留 `quoteId`, 64 位十六进制 `requestHash` 和 `code=UNCONFIRMED`, 没有执行回执. 保留 `tool=create_order` 时重试被禁用. 仅删除 `tool` 或将其置空后, 页面仍显示"订单待核对", 但点击重试向 `/api/demo/runs` 发出了同一任务的新运行请求. 正常 B 端会提供工具名. 此处复现的是不完整响应下的手动重试, 未实际发起第二笔采购.

`internal/web/static/app.js:943-980` 仅在识别出 `create_order` 时设置待核对状态. `internal/web/static/app.js:607-615,1004-1009` 接受了无法识别的步骤和已结束的运行. 建议对携带上述提交证据却缺失工具名的步骤保留原报价和摘要, 让按钮与启动逻辑都禁止重试. 在现有缺码用例旁补测缺名和空名, 断言核对前没有新运行请求, 核对拒绝后才可手动重试.

#### 2. 新运行接替时, 已受理的取消可能取不到原订单回执

[运行结束与订单确认](specs/agent-tool-runtime/spec.md#requirement-模型运行结束与订单确认)要求保留已确认的成交. 在临时 Go 测试中, 先让 B 受理取消, 再让模拟钱包返回 P1 成交, 暂停发送取消终态的活动通知. 此时原运行已是 `cancelled` 且含 800 元订单. 直接放行通知时, 5/5 次取消请求返回原运行和订单. 若先启动另一任务再放行, 5/5 次原取消请求返回 `STATE_CONFLICT / RUN_CONFLICT` 且无运行数据. 每次模拟钱包均只下单一次. 如果原页面没有读到短暂可见的终态, 操作者只能另查审计.

`internal/demoagent/runner.go:150-178` 在公布终态后同步发出活动, 函数返回时才关闭 `s.done`. 持久实例的活动经 HTTP 转发, 见 `internal/lifecycle/app.go:615-617` 和 `internal/lifecycle/console_log.go:61-77`. 此间新运行可在 `internal/demoagent/runner.go:109-141` 替换 `current`, 导致已经受理的取消在 `internal/demoagent/runner.go:183-202` 返回冲突.

建议在公布终态时保存该运行的步骤和当时的 `nextRunId`, 供已受理的取消返回. 继续拒绝接替后才提交的旧标识. `internal/web/demo.test.mjs:723-764` 已覆盖页面收到迟到成功回执的处理. 建议在 `internal/demoagent/runner_test.go:247` 附近补测上述两种服务端顺序, 同时断言另一任务仍独立运行.

### 建议 (SUGGESTION)

无.

### 实现与场景依据

| 增量 | 新增或修改 / 场景 | 主要实现与测试位置 |
| --- | --- | --- |
| [智能体与钱包](specs/agent-tool-runtime/spec.md) | 10 / 27 | 钱包, 签发, 恢复与分页见 `internal/procurement/access.go:12-109`, `delegation.go:249-307,358-442,562-589`, `rotation.go:36-103`, `internal/framework/node.go:82-166`. 依赖和替代业务见 `internal/protocol/architecture_test.go:17-111`, `internal/framework/gateway_test.go:94-178`. 内置调用及回执见 `internal/demoagent/model.go:79-199`, `purchase.go:57-177`, `runner.go:99-217`, `internal/procurement/gateway.go:14-34`, `commerce_sql_test.go:207`. |
| [控制台](specs/embedded-demo-console/spec.md) | 10 / 41 | 页面, 快照, 管控与事件见 `internal/web/server.go:93-257`, `hub.go:112-178`, `internal/procurement/observation.go:72-174`. 任务约束见 `internal/procurement/delegation.go:56-78`. 演练, 运行和核账见 `internal/web/static/app.js:558-655,706-859,943-1143,1397-1587`, `internal/web/demo.test.mjs:104-146,723-764,982-1073,1350-1401`. |
| [实例与命令](specs/multi-instance-demo-cli/spec.md) | 4 / 14 | 分配, 复用与停机见 `internal/lifecycle/manager.go:210-295,363-484`, `app.go:213-273,573-657,670-727`, `process.go:158-200`, `manager_test.go:184-221,843-888`. 命令与输出见 `cmd/grad/main.go:138-171,213-287`, `internal/exp/demo.go:19-52`. |
| [项目入口](specs/project-task-interface/spec.md) | 1 / 3 | `mise.toml:7-31`, `cmd/grad/main.go:53-75,172-182`, `internal/lifecycle/process.go:19-40` 和 `internal/lifecycle/console_test.go:52-223` 覆盖启动与模型隔离. |
| [实验](specs/reproducible-procurement-experiments/spec.md) | 3 / 13 | 临时实例及两种客户端见 `internal/exp/run.go:49-127`, `functional.go:33-172`, `functional_test.go:158-253`. 角色, 撤权与性能见 `internal/exp/security.go:450-495`, `dynamic.go:35-135`, `performance.go:132-199,296-353`, `report_test.go:83-200,239-282`. |

8 项移除的原文位于 `openspec/specs/agent-tool-runtime/spec.md:9,131,180`, `openspec/specs/embedded-demo-console/spec.md:9,40,135,208` 和 `openspec/specs/reproducible-procurement-experiments/spec.md:9`. 核对原行为和场景后, 在生产代码, 依赖和 CLI 中未发现旧 MCP 服务与配置, 角色令牌轮换, Pi 进程, 外部工具联动, 演示改派或旧实验调用. 隔离钱包, SSE 和实验改派按新规范保留. 三份主规范简介的更新仍按[同步说明](tasks.md#workflow-follow-up)处理.

### 本次实测范围

- `openspec validate --all --strict` 通过 10/10 项. 按 `mise.toml` 参数在临时目录构建主程序和链码, 两份产物的 SHA-256 均与工作区已有构建一致. `GOFLAGS=-count=1 mise run test`, 8 个包的 Go 竞态检测, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法和 `git diff --check` 通过. `node --test internal/web/demo.test.mjs` 通过 69/69 项. 两项警告来自额外的内存回放和临时 Go 覆盖测试.
- 在独立临时 Fabric 实例 `verify-5f526e4c767a` 重跑确定性 Exp-1. `summary.json` 和 `functional.csv` 共有 4 例. 两种根授权下 P1 均成交 800 元, P2 均因 1200 元超额被拒且查无订单. 该实例目录及对应标签的容器, 网络和卷均已清理.
- 复核[实验索引](../../../../experiments/README.md#正式证据索引)的 6 项正式材料, 4 项历史材料及上次全套核验批次, 11 项摘要均匹配. 论文和核验批次的撤权与性能统计复算一致. 深度文件只有汇总, 无法从中独立复算分位数. 本次未重跑真实模型, 交互式浏览器或 Exp-2 至 Exp-4, 相关场景依据现有测试和验收材料核查. 未修改实现, 同步主规范或归档.

</details>

<details>
<summary>完成任务 6.14 至 6.16 后的核验记录</summary>

## 本次核验结论

**`simplify-delegated-procurement` 上次的 1 项警告和 2 项建议均已解决. 本次复核为 0 项严重问题, 0 项警告, 0 项建议. 可进入归档流程.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 的[任务](tasks.md)已完成 36/36 项, 跟踪文件齐全. 5 份增量的 6 项新增和 22 项修改均有实现. 8 项移除均匹配同名主规范及原场景, 未发现旧行为残留. 无重命名. |
| 正确性 | 映射 28/28 项新增或修改要求. 对照代码, 自动化测试和已有验收材料核查 98 个场景, 其中智能体与钱包 27 个, 控制台 41 个, 实例与命令 14 个, 项目入口 3 个, 论文实验 13 个. 本次新增 4 个场景. |
| 一致性 | [设计](design.md)的 4 项决策均有实现依据. 页面沿用运行归属和步骤合并规则, 实验复用采购场景的订单历史. 网关计时范围, 输出格式和框架依赖边界保持不变. |

### 修复和回归证据

| 任务 | 复核结果 | 实现与回归测试 |
| --- | --- | --- |
| 6.14 启动回执与终态交错 | 修复前, 启动回执先到的两例停在 `running`. 修复后两种到达顺序均正确显示 800 元成交或模型未下单. 成交只记一次并禁止重试, 明确未下单时可等实例空闲后手动重试. 不恢复取消入口, 其他任务或运行的迟到查询不能覆盖本轮. | `internal/web/static/app.js:589-615,988-1078`, `internal/web/demo.test.mjs:689-765,982-1073` |
| 6.15 重新演练登记中断 | 修复前仍出现原报价的"B1 下单". 修复后发起登记时即清除续跑步骤和倒计时. 响应中断时显示"委托未确认", 原询价可回看. 再次逐步执行会创建新任务, 未向下单端点提交旧报价. | `internal/web/static/app.js:558-563,814-859,1197-1226`, `internal/web/demo.test.mjs:104-146` |
| 6.16 P2 拒绝后查账 | 修复前两个客户端均会漏掉意外成交和读取失败. 现在 Exp-1 分页读取 C 的订单历史. Exp-4 汇集每种配置预热和采样的 P2 报价, 计时结束后核对各自订单库. 任务与报价同时匹配, 查询失败或游标循环时实验失败. 超过 200 条订单仍能发现较早的匹配记录, 其他任务或报价不误报. | `internal/exp/functional.go:24-87,151-172`, `performance.go:152-164,296-353`, `functional_test.go:68-94,158-207`, `report_test.go:169-200`, `internal/procurement/observation.go:217-241` |

新增场景见[控制台](specs/embedded-demo-console/spec.md)和[论文实验](specs/reproducible-procurement-experiments/spec.md). 其余要求的实现位置与移除基线见下方上次核验记录. 复查生产代码及依赖未发现外部 MCP 服务, 角色令牌, Pi 进程或控制台改派入口. Exp-3 保留独立双买家对照.

### 实测范围

- `openspec validate --all --strict` 通过 10/10 项. `mise run build`, `GOFLAGS=-count=1 mise run test`, 8 个相关包的 Go 竞态检查, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法和 `git diff --check` 均通过. `node --test internal/web/demo.test.mjs` 通过 69/69 项.
- 用新构建执行 `./build/grad exp --suite all --out .local/exp-check-delegated`. 结果位于 `.local/exp-check-delegated/run-4204407779/`. 按[实验手册](../../../../experiments/README.md#正式证据索引)算法, 8 份 CSV 和 `summary.json` 的批次 SHA-256 为 `6c4ea1e1fd914b32fbaf920db8a19a4d3aaebf4d802b1595ad4f6a49bdc1dc3c`. 本批次只用于核验, 保留原论文采样和摘要.
- Exp-1 确定性客户端 4/4 例符合预期, 两种根授权下 P1 均成交 800 元, P2 均因超额被拒且查无订单. Exp-2 的 36 例均匹配预期, 意外订单为 0. Exp-3 的 10 步动态操作符合预期, 10 轮撤权均返回 `ANCESTOR_INACTIVE`, 观测事件后漏放 0 轮. Exp-4 的四种配置各有 20 条放行和 20 条拒绝, 预热和采样的 P2 查账通过. 1/2/4/8 跳各汇总 20 次成功询价. 复算 32 行性能和 4 行撤权统计, 与汇总在舍入精度内一致. 深度文件只有汇总, 无法独立复算其分位数.
- 已确认本次临时实例 `verify-454a6946506e` 的目录和带该标签的容器, 网络, 卷均无残留. 本次受控模型使用本地 HTTP 测试替身, 页面使用 Node 测试夹具. 未重跑真实模型或交互式浏览器验收. 相关场景结合既有验收材料核查. 六项适用检查均已执行. 未同步主规范或归档.

</details>

<details>
<summary>修复启动响应顺序, 重新演练和 P2 查账前的核验记录</summary>

## 本次核验结论

**`simplify-delegated-procurement` 可进入归档流程. 0 项严重问题, 1 项警告, 2 项建议. 建议先修复控制台丢弃已收到的采购终态的问题.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 的[任务](tasks.md)已勾选 33/33 项, 无缺失的跟踪文件. 5 份增量的 6 项新增和 22 项修改均找到实现. 8 项移除均找到同名主规范及原场景, 未发现旧行为残留. 无重命名. |
| 正确性 | 已映射 28/28 项新增或修改要求, 对照代码, 测试和验收材料核查 94 个场景. 额外回放发现一处响应顺序会影响模型采购结果展示和重试. |
| 一致性 | 已核对[设计](design.md)的 4 项决策与代码组织. 主体清单, 框架依赖, B1 本地函数和采购判据符合模块分工. 第 4 项决策要求区分本页证据和实例占用, 一处轮询处理仍把两者一起丢弃. |

### 严重问题 (CRITICAL)

无. 六项检查均已执行, 未跳过适用检查.

### 警告 (WARNING)

**1. 启动回执可能使页面丢弃同一轮的成交或未下单结论.** 见[模型采购控制](specs/embedded-demo-console/spec.md#requirement-通过操作会话控制模型采购)和 `design.md:79-83`.

用 `internal/web/demo.test.mjs:43-102,762-784` 的页面和模型夹具在内存中回放. 本页启动 r1, 在启动请求尚未返回时查询状态. 启动响应为 `running`, 状态响应为同一任务, r1 和 B1 的 `completed`. 随后 B 只返回另一任务的 r2. 对照组只交换前两个响应到达的顺序.

| r1 的状态响应 | 启动响应先到 | 状态响应先到 |
| --- | --- | --- |
| P1 报价及匹配的成交回执 | 终态未知, 本轮缺少下单步骤 | 已结束, 800 元成交 |
| 仅有成功询价, 明确未下单 | 终态未知, 禁止重试 | 模型未下单, 可以手动重试 |

`internal/web/static/app.js:1423-1429,1553-1563` 允许活动通知在启动期间触发查询. `:1059,1068-1070` 在发送启动请求和收到成功响应时分别递增 `agentSequence`. 第二次递增使 `:1040-1043` 跳过已发出的查询结果. 下一次查到 r2 时, `:1024-1026` 只能将 r1 标为未知. 回放中未发生重复下单, 也没有证据表明 C 的订单丢失.

建议将实例占用的时序判断与本页证据合并分开. 迟到查询中的任务, 运行标识和 B1 均匹配时, 允许 `mergeRun` 补入有效终态和下单步骤, 不回退其他运行的占用或 `nextRunId`. 在 `internal/web/demo.test.mjs:957-988` 附近覆盖表中两种顺序, 同时断言不恢复旧取消入口, 已成交不可重试, 明确未下单可手动重试.

### 建议 (SUGGESTION)

1. **重新演练时停用上一轮暂停的报价.** 逐步创建任务 t1 并取得 q1, 点击"重新演练", 让 t2 的创建响应在解析时中断. 额外回放中页面同时显示"委托未确认"和可点击的"B1 下单". 手动点击后仍向 `/api/demo/order` 提交 t1 和 q1. 未发生自动下单. `internal/web/static/app.js:692-703,814-833` 仅在新建成功后替换 `demo`. 建议在开始新一轮登记前调用 `stopPreset()`, 保留旧时间线供回看. 在 `internal/web/demo.test.mjs:104-121` 旁补测创建响应中断后不能继续提交 q1.
2. **增强 P2 无订单的实验依据.** `internal/exp/functional.go:112-120` 和 `internal/exp/performance.go:320-325` 核对超额拒因及没有返回订单. `internal/procurement/gateway.go:17-30` 在拒绝时不会解析订单回执, 因此单从响应无法独立确认未写入. 当前集成测试另有订单总数断言, 未发现实际误下单. 建议参考 `internal/exp/dynamic.go:128-133`, 在 Exp-1 通过 C 的订单查询, 在 Exp-4 通过各配置独立的订单存储, 于计时外按任务和报价核对. 补测返回拒绝但订单已存在时实验应失败.

### 规范与实现依据

下表中的数量按新增, 修改, 移除和新增或修改要求下的场景分别统计. 文件位置相对仓库根目录.

| 增量 | 新增 / 修改 / 移除 | 场景 | 主要实现与测试位置 |
| --- | --- | --- | --- |
| [智能体与钱包](specs/agent-tool-runtime/spec.md) | 2 / 8 / 3 | 27 | 钱包及换钥见 `internal/procurement/access.go:12-109,218-223`, `rotation.go:36-103`. 签发, 草稿, 交付和分页见 `delegation.go:183-299,358-442,562-588`, `scene.go:478-551`, `internal/framework/node.go:81-117`. 架构与业务替换见 `internal/protocol/architecture_test.go:17-111`, `internal/framework/gateway_test.go:94-178`. 模型与本轮工具见 `internal/demoagent/runner.go:99-217`, `model.go:79-199`, `purchase.go:57-177`. 目录与订单见 `internal/procurement/request.go:42-63`, `commerce_sql.go:91-100`, `gateway.go:14-34`, `round_test.go:18-243`, `commerce_sql_test.go:207-282`. |
| [控制台](specs/embedded-demo-console/spec.md) | 3 / 7 / 4 | 39 | 快照, 任务和操作见 `internal/procurement/observation.go:72-241`, `delegation.go:56-73`, `internal/web/server.go:93-258`. 首页, 预设, 回执, 模型和实时刷新见 `internal/web/static/index.html:35-72`, `app.js:558-858,942-1187,1228-1317,1423-1580`, `internal/web/hub.go:112-178`. 测试见 `internal/web/server_test.go:115-243`, `demo.test.mjs:104-121,449-535,663-740,921-1022` 及上述回放. |
| [实例与命令](specs/multi-instance-demo-cli/spec.md) | 0 / 4 / 0 | 14 | 分配, 启动, 停机见 `internal/lifecycle/manager.go:210-270,363-482,608-628`, `app.go:213-273,571-596,700-777`, `process.go:19-64,158-201`. 检视与演练见 `cmd/grad/main.go:138-171,213-287`, `internal/exp/demo.go:19-51`. 回归见 `internal/lifecycle/manager_test.go:184-237,394-472,843-914`, `console_test.go:52-223`. |
| [项目入口](specs/project-task-interface/spec.md) | 0 / 1 / 0 | 3 | `mise.toml:7-31`, `cmd/grad/main.go:53-75,172-182`, `internal/web/demo.test.mjs:742-760,990-995`, `internal/exp/run.go:49-127`. 持久实例复用另有此前验收记录. |
| [论文实验](specs/reproducible-procurement-experiments/spec.md) | 1 / 2 / 1 | 11 | 套件, 两类客户端及判据见 `internal/exp/run.go:49-127`, `functional.go:24-133`, `security.go:62-79,450-496`, `dynamic.go:17-135`, `performance.go:91-199,234-283,296-339`. 回归见 `internal/exp/functional_test.go:129-212`, `security_test.go:56-120`. 批次来源见[实验手册](../../../../experiments/README.md#正式证据索引). |

已逐条读取 `openspec/specs/agent-tool-runtime/spec.md:9,131,180`, `openspec/specs/embedded-demo-console/spec.md:9,40,135,208` 和 `openspec/specs/reproducible-procurement-experiments/spec.md:9` 的同名基线. 生产代码及依赖中未发现外部 MCP 服务, 角色令牌轮换, Pi 进程或旧实验驱动. 控制台已移除外部配置和活动联动, 改派与第四预设. 域内钱包, 本地 SSE 和 Exp-3 的双买家改派按迁移说明保留.

### 实测范围

- `openspec validate --all --strict` 通过 10/10 项. 按 `mise.toml` 的参数在临时目录构建主程序和链码, SHA-256 分别与工作区已有产物相同. `GOFLAGS=-count=1 mise run test`, 8 个 Go 包的竞态检查, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法和 `git diff --check` 均通过. `node --test internal/web/demo.test.mjs` 通过 63/63 项. 额外回放未计入这 63 项.
- 用当前构建执行 `./build/grad exp --suite all --out .local/exp-check-delegated`. 真实 Fabric 的结果在 `.local/exp-check-delegated/run-1198056668/`. 按实验手册算法, 8 份 CSV 和 `summary.json` 的批次 SHA-256 为 `6e0babb7f57a0f6ac2c4c838bc9d4ccb3876a41c2ec38ca300eae17bd3bcee83`. 该批次仅供核验, 保留原论文采样及索引.
- Exp-1 确定性客户端 4/4 项符合预期, 两种根授权下均为 P1 成交 800 元, P2 超额拒绝. Exp-2 的 36 个用例均匹配预期且意外订单为 0, `delegate-cross-role` 为 `UNAUTHORIZED`. Exp-3 动态操作 10/10 步符合预期, 10 轮撤权均为 `ANCESTOR_INACTIVE`, 观测后漏放 0 轮. Exp-4 四种配置各有 20 条放行和 20 条拒绝, 1/2/4/8 跳各汇总 20 次成功询价. 复算 32 行性能和 4 行撤权统计, 均与汇总在舍入精度内一致. 深度文件只含汇总, 无法独立复算其分位数.
- 实验正常退出. 已确认 `verify-505a5a366462` 的目录和带该实例标签的容器, 网络, 卷均无残留. 本次未重跑真实模型, 持久实例交互式浏览器或分域独立进程验收. 这些场景结合已有验收记录及本轮自动化测试核查. 正式及历史索引的 10 项摘要均匹配. 没有修改实现, 同步主规范或归档变更.

</details>

<details>
<summary>补充启动响应顺序和重新演练失败回放前的核验记录</summary>

## 本次核验结论

**`simplify-delegated-procurement` 上次的 1 项警告和 2 项建议已解决. 本次复核为 0 项严重问题, 0 项警告, 0 项建议. 可进入归档流程.**

| 维度 | 复核结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)已完成 33/33 项. 5 份增量中 6 项新增和 22 项修改均有实现. 8 项移除逐一匹配主规范原条款, 未发现残留的原行为. 无重命名. |
| 正确性 | 28/28 项新增或修改要求均有实现映射. 对照实现, 自动化测试与验收材料核查 94 个场景, 含智能体与钱包 27 个, 控制台 39 个, 实例与命令 14 个, 项目入口 3 个, 论文实验 11 个. |
| 一致性 | [设计](design.md)的 4 项决策均有实现依据. 订单回执核对留在采购适配器, 本页证据与实例占用分别处理. 框架和协议核没有引入采购或存储依赖, 架构守卫通过. |

### 修复和回归证据

| 任务 | 实测结果 | 实现与回归测试 |
| --- | --- | --- |
| 6.11 迟到的成交回执 | 取消先到, 另一轮运行中先到, 另一轮已结束先到三种顺序下, 原运行均显示"已取消"和"800 元成交", 只有一个下单步骤. 重复终态和旧的运行中状态不覆盖另一轮及其 `nextRunId`, 不能取消另一轮或重试原委托. 迟到的启动回执也不能恢复旧运行, 仍待受理时读到上轮状态不妨碍正常启动. | `internal/web/static/app.js:987-1102`, `internal/web/demo.test.mjs:698-740,957-988`, `internal/demoagent/runner.go:99-143,180-201`. |
| 6.12 已登记但未发启动请求 | 登记期间实例被占用, 本页提示尚未启动, 空闲后等待手动操作. 按原模式和额度启动只复用原任务, 全程一次登记和一次启动. 预设, 整页恢复, 授权参数不符, 受理未知或无法排除成交时均禁止启动或重试. | `internal/web/static/app.js:600-655,692-704,837-858,1054-1102`, `internal/web/demo.test.mjs:786-818,921-955,997-1129`. |
| 6.13 原始回执的请求摘要 | SQLite 中的原始回执, 订单表, 钱包提交和决策摘要相同. 同报价重放返回原订单. 只改回执使摘要缺失, 非法或与决策冲突, 回环 HTTP 均返回 503, 保留 `ALLOW` 决策并省略订单, 最终只有一笔订单. B 工具收到异常重放时保留提交摘要并标为 `UNCONFIRMED`. 预设提示核对审计. | `internal/procurement/commerce_sql.go:91-100`, `gateway.go:14-34`, `http.go:281-291`, `commerce_sql_test.go:207-282`, `internal/web/static/app.js:92-116,755-767`, `internal/web/demo.test.mjs:509-525`. |

新增场景见[控制台](specs/embedded-demo-console/spec.md#requirement-通过操作会话控制模型采购)与[智能体运行](specs/agent-tool-runtime/spec.md#requirement-模型运行结束与订单确认). 其他要求沿用下方前次记录的实现映射与基线. 复核 `internal/procurement/peers.go:404` 的域间改派仅供独立场景使用, 控制台未恢复改派路由. 实验继续使用 `internal/exp/functional.go:72-92` 的三方摘要断言和 `performance.go:292-339` 的网关计时范围.

### 验证范围

- `openspec validate --all --strict` 通过 10/10 项. `mise run build` 构建主程序和链码. `GOFLAGS=-count=1 mise run test`, 8 个相关 Go 包的竞态检测, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法与 `git diff --check` 均通过. `node --test internal/web/demo.test.mjs` 通过 63/63 项.
- 真实 Fabric 使用两个独立临时实例, 输出保存在本机 `.local/exp-verify-receipts/`. Exp-1 的 `run-3945625315` 使用确定性客户端, 两种根授权下 P1 各成交 800 元, P2 各因超额被拒, 4/4 项通过. Exp-4 的 `run-2322801144` 使用 `--samples 2`, 核对四种配置的 16 条下单样本, 32 行分组统计和 4 行深度结果, 均标为 `smoke`. 两次命令均正常退出, 本次实例目录均已清理.
- 未启动真实模型或交互式浏览器, 未重跑 Exp-2, Exp-3 或正式性能采样. 页面交错顺序由 Node.js 测试控制, 其余场景结合既有验收材料核查. [正式证据索引](../../../../experiments/README.md#正式证据索引)标明原采样代码与当前回执处理的区别. 本轮未改写历史数据或旧回执, 未同步主规范或归档.

六项核验均已执行. 严重问题 (CRITICAL), 警告 (WARNING) 和建议 (SUGGESTION) 均无遗留项. 同步主规范时仍按[任务说明](tasks.md#workflow-follow-up)处理简介.

</details>

<details>
<summary>修复迟到回执, 手动启动和订单原始摘要前的核验记录</summary>

## 本次核验结论

**`simplify-delegated-procurement` 有 0 项严重问题, 1 项警告, 2 项建议. 可进入归档流程. 建议优先修复控制台忽略迟到成交回执的问题.**

| 维度 | 结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)完成 30/30 项. 5 份增量中 6 项新增和 22 项修改均找到实现. 8 项移除均按同名主规范的原行为核对, 无重命名. |
| 正确性 | 28/28 项有实现映射, 对照代码, 测试和已有验收材料核查了 91 个场景. 另用内存页面回放交错响应, 发现取消后展示成交的场景仍有一处分支不符合要求. |
| 一致性 | [设计](design.md)的 4 项决策均有实现依据. 场景决定主体清单, 框架通过接口接入业务和底座, B1 在域内执行有界调用, 演示与实验共用采购判据. 包结构与单向依赖符合仓库约定. |

### 严重问题 (CRITICAL)

无. 六项核验均已执行, 没有因缺失制品或基线而跳过的检查.

### 警告 (WARNING)

**1. 新运行的状态先到时, 本页会忽略原运行已经成交的取消回执.** [模型运行结束与订单确认](specs/agent-tool-runtime/spec.md#requirement-模型运行结束与订单确认)要求取消后仍显示已确认订单. [通过操作会话控制模型采购](specs/embedded-demo-console/spec.md#requirement-通过操作会话控制模型采购)要求分别显示运行状态和业务裁决.

用 `internal/web/demo.test.mjs:43-98,625-639,696-718` 的夹具启动本页运行 `r1`, 收到 P1 报价后发起取消. 让取消响应携带 `cancelled` 和 C 已确认的 800 元订单, 再改变它与另一页运行 `r2` 的状态响应到达顺序.

| 先到的响应 | 后到的响应 | 本页 r1 的实际显示 |
| --- | --- | --- |
| r1 取消回执 | r2 运行中 | 已取消, 800 元成交, 保留下单步骤 |
| r2 运行中 | r1 取消回执 | 终态未知, 仅显示 800 元报价, 缺少下单步骤 |
| r2 已结束 | r1 取消回执 | 同样缺少已确认的成交记录 |

`internal/demoagent/runner.go:156-178,195-201` 允许取消时已提交的订单返回成交, `internal/demoagent/runner_test.go:282-309` 也验证了这一组合. B 返回快照后, 另一轮可在原响应送达页面前开始. `internal/web/static/app.js:992-995` 先将本页运行标为 `unknown`, 随后 `:1059-1062` 收到匹配的取消回执, 却在 `:984-985` 提前返回. 三次回放中同一委托的重试均被禁用. 问题发生在页面展示, 没有观察到重复下单或存储记录丢失.

建议将本页证据与实例当前运行分开更新. 允许任务, 运行和 B1 均匹配的迟到终态补全 `unknown`, 保留 `r2` 的占用状态和下一运行标识, 禁止旧的 `running` 响应重新激活本页运行. 在 `internal/web/demo.test.mjs:641-674` 的旧轮询回归旁补测表中两种迟到顺序, 断言订单可见且不能取消另一页的运行.

### 建议 (SUGGESTION)

1. **给已登记但尚未发送启动请求的委托保留手动启动入口.** 用 `internal/web/demo.test.mjs:43-98` 的夹具暂缓 `POST /api/tasks` 响应, 在此期间让状态查询看到另一页的运行. 本页收到登记成功后, `internal/web/static/app.js:830-833,1020-1021` 因实例忙而返回, 实测发往 `POST /api/demo/runs` 的请求为 0 次. 实例空闲后 `canStartAgent()` 返回 `true`, 但 `:627-630` 因缺少 `demo.run` 仍隐藏按钮. 建议在 `:597-605` 与按钮逻辑共用一个判断. 仅对本页已建且明确未发送启动的模型任务, 在原授权设置下提供手动启动. 补测空闲后沿用原任务且不自动启动, 继续阻止受理未知时重试.
2. **保留订单原始回执的请求摘要.** `internal/procurement/commerce_sql.go:91-96` 把摘要写入订单表, 生成的回执 JSON 却不含该字段. `internal/procurement/gateway.go:22-25` 解码后直接赋予决策摘要. 用临时 Go 测试复用 `internal/procurement/integration_test.go:152-265` 的内存账本与 SQLite, 首次成交和同报价幂等重放的原始回执均缺少摘要. 只在重放返回时模拟一个不同的有效摘要, 对外回执仍与决策相同, 库内只有一笔订单. `internal/exp/functional.go:87-91` 能检查接口三处摘要的一致性, 无法据此独立证明原始回执一致. 落库检查另见 `internal/procurement/commerce_sql_test.go:188-203`. 建议在创建订单时写入 `Order.RequestHash`, 解码后核对原值, 并补测缺失和冲突回执. 未发现正式批次订单存在摘要错配.

### 规范与实现依据

| 增量 | 新增 / 修改 / 移除 | 场景 | 主要实现与核验依据 |
| --- | --- | --- | --- |
| [智能体与钱包](specs/agent-tool-runtime/spec.md) | 2 / 8 / 3 | 26 | 钱包与预检见 `internal/procurement/access.go:12-109,218-223`, `rotation.go:36-103`. 签发, 交付恢复和分页见 `delegation.go:248-299,357-441,562-588`, `recovery_test.go:187-431`. 依赖与替代业务见 `internal/protocol/architecture_test.go:17-111`, `internal/framework/gateway_test.go:94-178`. 目录, 调用范围与终态见 `internal/demoagent/model.go:79-199`, `purchase.go:57-177`, `runner.go:99-217`, `internal/procurement/round_test.go:18-243`. |
| [控制台](specs/embedded-demo-console/spec.md) | 3 / 7 / 4 | 37 | 快照与任务见 `internal/procurement/observation.go:72-206`, 标识长度见 `delegation.go:17-20,56-70`. 页面与管控见 `internal/web/server.go:93-257,315-361`, `static/index.html:35-72`. 预设, 回执, 模型与刷新见 `static/app.js:555-845,927-1155,1196-1349,1391-1548`, `hub.go:112-178`, `demo.test.mjs:100-545,577-1237,1297-1441` 以及上述回放. |
| [实例与命令](specs/multi-instance-demo-cli/spec.md) | 0 / 4 / 0 | 14 | 分配, 复用和停机见 `internal/lifecycle/manager.go:210-270,363-482,608-629`, `app.go:213-273,548-596,670-778`, `process.go:19-64,158-201`. 终端检视与演练见 `cmd/grad/main.go:138-171,213-287`, `internal/exp/demo.go:19-52`. 测试见 `internal/lifecycle/manager_test.go:184-237,394-472,843-914`, `console_test.go:52-223`. |
| [项目入口](specs/project-task-interface/spec.md) | 0 / 1 / 0 | 3 | `mise.toml:7-31`, `cmd/grad/main.go:53-75,172-182`, `internal/web/demo.test.mjs:676-694,839-844`, `internal/exp/run.go:49-127` 及既有持久实例验收. |
| [论文实验](specs/reproducible-procurement-experiments/spec.md) | 1 / 2 / 1 | 11 | 套件和身份装配见 `internal/exp/run.go:49-127`. 两种客户端及签发对照见 `functional.go:24-133`, `security.go:450-495`, `functional_test.go:129-212`, `security_test.go:56-123`. 动态调整和性能见 `dynamic.go:35-160`, `performance.go:135-199,234-339`. |

移除基线为 `openspec/specs/agent-tool-runtime/spec.md:9-26,131-138,180-197`, `openspec/specs/embedded-demo-console/spec.md:9-18,40-53,135-144,208-240` 和 `openspec/specs/reproducible-procurement-experiments/spec.md:9-19`. 对照正文与场景, 生产代码和依赖中未发现旧 MCP 服务, 角色令牌轮换, Pi 买家进程, 外部活动联动, 控制台改派, 第四预设, 外部配置分发或原 MCP 实验路径. 钱包, 内嵌页面, 本地 SSE 与实验用双买家改派按迁移说明保留.

### 本次验证范围

- `openspec validate --all --strict` 通过 10/10 项. `mise tasks` 列出 5 项. 依照 `mise.toml` 在临时目录构建主程序和链码, SHA-256 分别与现有构建一致.
- `GOFLAGS=-count=1 mise run test`, 8 个相关 Go 包的竞态检测, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法和 `git diff --check` 均通过. `node --test internal/web/demo.test.mjs` 通过 56/56 项. 上述补充回放和 `go test -overlay` 独立执行, 未加入项目测试集.
- 复核[实验索引](../../../../experiments/README.md#正式证据索引)中 6 份正式和 4 份历史证据的 SHA-256, 均匹配. 复算 32 行性能和 4 行撤权统计, 对照[论文](../../../../paper/thesis.md#第-5-章-原型系统实现与实验评估)表格. 10 轮撤权在观测事件后均无漏放. 原始功能 CSV 未保存请求摘要, 深度文件只保留汇总, 无法单凭这些文件追溯新增摘要断言或重算深度分位数.
- 本次未启动真实 Fabric, 浏览器或真实模型, 未重新采样论文实验. 对应场景依据已有验收记录与留存产物核对. 未修改实现, 同步主规范或归档. 同步时按[已有任务说明](tasks.md#workflow-follow-up)更新 3 份主规范简介.

</details>

<details>
<summary>任务 6.5 至 6.10 完成后的核验记录</summary>

## 当前核验结论

**`simplify-delegated-procurement` 的 4 项警告和 2 项建议已解决. 复核结果为 0 项严重问题, 0 项警告, 0 项建议. 可进入归档流程.**

| 维度 | 复核结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)已完成 30/30 项, 含本轮 6.5 至 6.10. 6 项新增和 22 项修改均有实现, 8 项移除按主规范同名条款与原场景核对. 无重命名. |
| 正确性 | 已定位 28/28 项新增或修改要求. 5 份增量共 91 个场景, 含智能体与钱包 26 个, 控制台 37 个, 实例与命令 14 个, 项目入口 3 个, 实验 11 个. 结合实现, 测试和既有验收记录核对. |
| 一致性 | [设计](design.md)的 4 项决策均有对应实现. 运行归属和重试条件由控制台判断. 实例管理复用 B 的订单时限. 保持单一 Go 模块, 无新增依赖, Exp-4 计时路径未变. |

### 4 项警告的修复与回归

1. **下单结果缺失.** 修复前, 已有请求摘要但缺少结果码与执行回执时仍能手动重试. `internal/web/static/app.js:927-966` 将此类订单纳入原有审计核对流程. `internal/web/demo.test.mjs:1100-1169` 验证缺码, 空码或仅返回服务不可用时, 有摘要就保留原报价并阻止重试. 核对拒绝后可手动重试, 核对成交后仍禁止重试. 本地拒绝或提交前失败且无提交证据时允许重试.
2. **本页取消.** 修复前, 启动响应中断后查回运行仍缺少取消入口. `internal/web/static/app.js:586-595,1019-1049,1141-1143` 分开判断本页发起和服务端受理. `internal/web/demo.test.mjs:739-762,873-940` 验证后续查询匹配任务, 运行标识和 B1 时恢复受理提示并可取消. 其他任务, 其他运行及整页刷新后的回看均不能取消.
3. **慢订单停机.** 原服务进程等待上限为 10 秒, 且 C 可能先于 B 结束 HTTP 服务. `internal/lifecycle/app.go:548-595,759-778` 在持久实例正常停机时先关闭 B, 其余域随后并行关停. `internal/lifecycle/process.go:158-201` 按订单上限 15 秒, 两阶段 HTTP 关停各 5 秒和额外 5 秒计算 30 秒上限. `internal/lifecycle/manager_test.go:184-237` 用虚拟时钟覆盖 12 秒订单和两阶段关停, 另测域故障时其他域退出. `internal/lifecycle/console_test.go:150-195` 覆盖双实例隔离.
4. **信任根读取降级.** `internal/procurement/observation.go:90-111` 将同一次读取失败同时标到 T 域和 T 主体. `internal/procurement/integration_test.go:465-476` 核对两条问题记录. `internal/web/demo.test.mjs:163-187` 验证降级时保留两项状态和原密钥版本, 相同提示只显示一次, 恢复后更新版本并清除提示.

### 2 项建议的落实

- [实现契约](../../../../docs/IMPLEMENTATION.md#42-最终事务与审计)明确 `list_catalog` 直接返回商品数组. `internal/demoagent/model.go:146-154` 和 `internal/web/server.go:141-144` 共用目录. `internal/demoagent/runner_test.go:262-267` 对工具消息做数组解码和逐项比较.
- [实验计划](../../../../experiments/实验计划.md)明确 Exp-4 核对报价, P1 成交和 P2 超额拒绝, 耗时只计网关执行. 对照 `internal/exp/functional.go:81-133` 和 `internal/exp/performance.go:296-339`, 钱包提交, 决策和订单回执三处摘要比对仅用于 Exp-1.

### 本轮验证范围

- `openspec validate --all --strict` 通过 10/10 项. `mise run build`, `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff`, 本轮修改的 Go 文件格式检查, JavaScript 语法检查和 `git diff --check` 均通过. 8 个相关 Go 包竞态检测通过. `node --test internal/web/demo.test.mjs` 通过 56/56 项.
- 临时测试中, 模拟钱包分别延迟 1 秒和 12 秒时, `Runner.Close()` 均等到原订单返回, 各调用一次且获放行. 另以两个隔离测试进程执行 `Manager.Down`, 目标进程收到真实停机信号, 延迟 12 秒写入测试回执并退出后才调用模拟的 Compose 停机命令. 另一进程未受影响.
- 本轮使用 Node 内存页面和模拟模型, 未启动真实 Fabric, 桌面浏览器或真实模型, 未重新采样论文实验. 相关场景沿用下方既有验收记录. 未同步主规范或归档. 同步时仍按[任务说明](tasks.md#workflow-follow-up)更新 3 份主规范简介.

</details>

<details>
<summary>任务 6.3 和 6.4 完成后的核验记录</summary>

## 任务 6.3 和 6.4 复核

**`simplify-delegated-procurement` 复核通过. 上轮 1 项警告和 1 项建议均已解决. 目前 0 项严重问题, 0 项警告, 0 项建议. 可进入归档流程.**

| 维度 | 结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)完成 24/24 项. 6 项新增和 22 项修改均有实现, 8 项移除已按主规范原文和场景复核, 无重命名. |
| 正确性 | 28/28 项新增或修改要求有实现依据. 5 份增量共 90 个场景, 其中智能体与钱包 26 个, 控制台 36 个, 实例与命令 14 个, 项目入口 3 个, 实验 11 个. 本轮补测 3 个场景, 其余场景沿用下方核验记录并结合全量离线回归核查. |
| 一致性 | 符合[设计](design.md)的 4 项决策. 重试判断留在控制台, Exp-1 摘要校验复用协议已有格式检查. 未新增依赖或改变框架边界, Exp-4 计时路径未变. |

### 修复复核

- **6.3 控制台重试警告已解决.** [控制台规范](specs/embedded-demo-console/spec.md#requirement-通过操作会话控制模型采购)对应 `internal/web/static/app.js:597-605,627-630,970-999,1018-1046,1079-1101,1138-1140`. 按原回放先询 P1 再询 P2, C 已记录 P1 成交而本页尚未收到下单步骤. B 重启和另一运行接替两种情况下, 尝试重试后原任务均只有 1 次启动请求. 审计与新建任务仍可用. 启动响应中断或返回 `AGENT_UNAVAILABLE` 时也不会凭新运行标识重试. 明确未受理, 原运行结束且未下单, 或本轮下单经核对被拒时可手动重试. 回归见 `internal/web/demo.test.mjs:821-904,1042-1068`.
- **6.4 Exp-1 摘要核对建议已落实.** [实验规范](specs/reproducible-procurement-experiments/spec.md#scenario-p1-成交回执绑定本次订单请求)对应 `internal/exp/functional.go:81-92` 与 `internal/protocol/codec.go:89-92`. 确定性客户端修复前误接受 7 种异常摘要. 修复后分别删除或替换钱包, C 决策, 订单回执中的任一摘要, 或将三者改成相同的非法值, 两种客户端均在首笔 P1 下单时失败且不生成 `functional.csv`. 缺少订单回执也失败. 正常输入下每种客户端均生成 4 行. 见 `internal/exp/functional_test.go:129-194`. Exp-4 直接调用网关的 `internal/exp/performance.go:296-339` 和共用的 `checkFunctionalOrder` 未改动.

### 本轮验证范围

- `openspec validate --all --strict` 通过 10/10 项. `mise run build`, `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff`, 修改的 Go 文件格式检查, JavaScript 语法检查和 `git diff --check` 均通过. 8 个 Go 包的竞态检测通过. `node --test internal/web/demo.test.mjs` 通过 52/52 项.
- 以 `./build/grad exp --suite Exp-1 --out .local/verify-exp1-receipts` 在真实 Fabric 临时实例 `verify-49494e4d4779` 执行确定性回归. 两种根授权下均为 P1 放行, P2 因超额拒绝, 共 4/4 项符合预期. `grad ps` 复查该实例已清理. 本机产物位于 `.local/verify-exp1-receipts/run-3490787623/`, `functional.csv` 的 SHA-256 为 `1ad928f5bcbcadfc0b7d69750bb26878451a3cc2f2602c088f27a5f1524cf562`.
- 本轮控制台使用 Node 内存页面, 受控模型使用本机模拟服务, 未重新调用真实模型或启动浏览器. 本次真链回归单独保留, 未替换[论文实验批次](../../../../experiments/README.md#正式证据索引). 旧 CSV 未保存请求摘要, 无法单凭旧数据追溯验证新断言. 未同步主规范或归档. 同步时按[任务说明](tasks.md#workflow-follow-up)更新 3 份主规范简介.

</details>

<details>
<summary>修复控制台重试和 Exp-1 摘要核对前的核验记录</summary>

## 任务 6.3 和 6.4 修复前

**`simplify-delegated-procurement` 无严重问题, 有 1 项警告和 1 项建议. 可进入归档流程, 建议优先处理控制台在运行终态未知时仍允许重试的问题.**

| 维度 | 结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)完成 22/22 项. 6 项新增, 22 项修改均有实现. 按主规范同名要求的正文与场景确认 8 项旧行为已移除. 无重命名. |
| 正确性 | 已定位 28/28 项新增或修改要求的实现, 对照代码, 测试和既有验收记录核查 87 个场景. 任务 6.1 的多报价核对和 6.2 的取消状态回归通过. 另在丢失整个下单步骤时复现 1 项偏差. |
| 一致性 | [设计](design.md)的 4 项决策均有对应实现. 维持单一 Go 模块, 主体清单由采购场景确定, 未发现核心越界依赖. Exp-1 两种客户端可进一步统一回执核对. |

### 警告 1. 原运行终态未知时仍可用当前委托重试

[控制台规范](specs/embedded-demo-console/spec.md#scenario-同轮多次询价后核对较早报价的订单)与[实现契约](../../../../docs/IMPLEMENTATION.md)要求待核对或已成交时禁用当前委托重试. 通过 `internal/web/demo.test.mjs:43-98,671-688` 的内存夹具从页面发起模型采购, B1 先询 P1 再询 P2. 模拟 C 的审计和订单已记录 P1 成交, 页面尚未收到下单步骤. 此时让 B 返回另一任务的运行或重启后的空状态. 两次回放均显示"终态未知, 请核对审计记录", 点击"用当前委托重试"均向 `POST /api/demo/runs` 发送了同一任务的新 `runId`. 仅观察到手动发起的模拟请求, 未观察到自动重下或第二笔真实订单.

`internal/demoagent/runner.go:54-76,136-141` 只保留最近一次运行. `internal/web/static/app.js:980-983` 把消失的运行标为 `unknown`. 缺少下单步骤时, `:943-951,1061-1068` 无法设置待核对标志或关联原请求, `:617-620,1008-1017` 仍允许重试. 作为对照, 收到 `UNCONFIRMED` 步骤后, 待核对和核对成交两种情况均会阻止重试, 核对拒绝后可手动重试.

建议让按钮与启动逻辑共用重试条件. 本页发起的运行丢失终态且无法排除已经下单时, 禁用同一委托重试, 保留审计查询和新建任务入口. 在 `internal/web/demo.test.mjs:733-758,953-983` 补测上述两种状态切换, 断言原任务的启动请求总数仍为 1.

### 建议 1. 统一 Exp-1 客户端对订单请求摘要的核对

[实验规范](specs/reproducible-procurement-experiments/spec.md#requirement-exp-1-采购结果断言)列出的任务, 买家, 商品, 数量, 报价和金额已有检查. 通过 Go 的 `-overlay` 在临时目录替换测试夹具, 分别将 P1 订单的 `requestHash` 清空或换成另一摘要, 保留其余字段. `internal/exp/functional.go:69-84,119-124` 的确定性路径在两组异常输入下均生成 4 行结果. 受控模型路径经 `internal/demoagent/purchase.go:133-175` 核对后均在首例失败. 正常输入下两种客户端各生成 4 行. 这项差异来自模拟回执, 未发现实测批次有此错误.

建议在 `functionalPurchase` 核对 P1 的钱包提交摘要, C 的决策摘要与订单摘要均有效且相同. 在 `internal/exp/functional_test.go:160-164` 为两个客户端加入缺失和错配用例. Exp-4 直接调用网关, 见 `internal/exp/performance.go:320-323`, 其计时路径无需引入钱包字段.

### 实现与验证依据

| 增量 | 新增或修改 / 移除 / 场景 | 主要依据 |
| --- | --- | --- |
| [智能体与钱包](specs/agent-tool-runtime/spec.md) | 10 / 3 / 26 | `internal/protocol/architecture_test.go:17-111`, `internal/framework/gateway_test.go:94-177`, `internal/procurement/access.go:12-109`, `delegation.go:249-299,358-441,562-588`, `rotation.go:36-103`, `internal/demoagent/model.go:98-199`, `runner_test.go:111-379`. |
| [控制台](specs/embedded-demo-console/spec.md) | 10 / 4 / 34 | `internal/web/server.go:93-257`, `hub.go:112-178`, `static/app.js:256-272,317-353,755-834,917-1083,1391-1412`, `demo.test.mjs:495-520,733-758,933-1055` 及上述补充回放. |
| [实例与命令](specs/multi-instance-demo-cli/spec.md) | 4 / 0 / 14 | `internal/lifecycle/manager.go:210-270,363-482`, `app.go:213-273,585-708`, `manager_test.go:338-415,787-858`, `console_test.go:52-223`, `cmd/grad/main.go:138-171,213-286`. |
| [项目入口](specs/project-task-interface/spec.md) | 1 / 0 / 3 | `mise.toml:7-31`, `cmd/grad/main.go:53-75`, `internal/lifecycle/process.go:17-38`, `internal/web/demo.test.mjs:651-669,771-814` 与此前的持久实例验收. |
| [论文实验](specs/reproducible-procurement-experiments/spec.md) | 3 / 1 / 10 | `internal/exp/run.go:49-127`, `functional.go:16-125`, `security.go:67-80,450-495`, `dynamic.go:35-135`, `performance.go:91-199,233-284,296-339`, `functional_test.go:127-185`, `security_test.go:28-123`. |

- 移除基线取自 `openspec/specs/agent-tool-runtime/spec.md:9-26,131-138,180-197`, `openspec/specs/embedded-demo-console/spec.md:9-18,40-53,135-144,208-240` 与 `openspec/specs/reproducible-procurement-experiments/spec.md:9-19`. 生产代码与依赖已无旧 MCP 服务, 角色令牌轮换, Pi 进程, 外部客户端配置和联动, 页面改派与旧实验调用. 隔离钱包, 本地 SSE 与实验用双买家改派按迁移说明保留.
- `openspec validate --all --strict` 通过 10/10 项. `mise tasks` 列出 5 项. 按 `mise.toml` 参数在临时目录构建主程序和链码, 两份 SHA-256 与工作区已有构建分别一致. `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法和 `git diff --check` 均通过. 8 个相关 Go 包的竞态检测通过. `node --test internal/web/demo.test.mjs` 通过 49/49 项. 额外回放和临时测试单独计, 未写入项目测试集.
- [实验索引](../../../../experiments/README.md#正式证据索引)的 6 项正式和 4 项历史 SHA-256 均匹配. 复算 4 行撤权和 32 行性能统计, 分位数一致, 均值在 CSV 舍入精度内. 10 轮撤权观测后零漏放. 深度对照仅保留汇总, 可核对 1/2/4/8 跳各 20 项放行样本, 无法独立重算其分位数.
- 本轮未重新启动真实 Fabric, 浏览器或模型, 也未重新采样论文实验. 对应场景使用已有验收记录和本地实测材料核对. 未同步主规范或归档. 同步时仍需按[任务说明](tasks.md#workflow-follow-up)更新 3 份主规范简介.

</details>

<details>
<summary>前序变更归档后, 补充回放前的核验记录</summary>

## 前序变更归档后复核

**`simplify-delegated-procurement` 复核通过, 0 项严重问题, 0 项警告, 0 项建议. 两项缺失的移除基线已补齐, 本变更可进入归档流程.**

| 维度 | 复核结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)完成 22/22 项. 6 项新增和 22 项修改均有实现, 8 项移除均按同名主规范原文核对, 无重命名. |
| 正确性 | 28/28 项新增或修改要求均已定位实现. 5 份增量共 87 个场景, 智能体 26 个, 控制台 34 个, 实例与命令 14 个, 项目入口 3 个, 实验 10 个. 依据下方场景记录, 两项修复回归和本轮离线测试核对. |
| 一致性 | 符合[设计](design.md)的 4 项决策. 采购场景负责选择买家, B 域以本地函数执行模型调用, 双买家改派保留在实验与测试中. 未发现越过框架依赖边界或偏离既有代码组织的实现. |

### 移除要求复核

- [B 域按需执行真实模型采购](../2026-12-15-redesign-agent-procurement-demo/specs/agent-tool-runtime/spec.md#requirement-b-域按需执行真实模型采购). 已对照 `openspec/specs/agent-tool-runtime/spec.md:180-197` 的 3 个原场景. 旧行为包括按买家启动 Pi, 分配本轮 MCP 工具, 改派后切换 B2 会话. `internal/demoagent/runner.go:125-156` 固定 B1 并调用内置模型, `purchase.go:56-110` 仅提供目录, 询价和下单. `internal/lifecycle/console_test.go:130-140` 和 `internal/demoagent/runner_test.go:398-407` 验证旧路由不可用及旧主体参数被拒. 显式启动, 配置检查与故障提示按新要求保留.
- [四种可重复的真实协议演练](../2026-12-15-redesign-agent-procurement-demo/specs/embedded-demo-console/spec.md#requirement-四种可重复的真实协议演练). 已对照 `openspec/specs/embedded-demo-console/spec.md:208-240` 的 6 个原场景. `internal/web/static/index.html:43-48` 与 `app.js:23-29` 将模型采购与正常, 超额, 询价后撤权三种预设分开. 已无自由操作或改派预设. `internal/web/server_test.go:219-243` 验证指定 B2 返回 400, 页面改派路由返回 404. `internal/exp/dynamic.go:52-90` 仍在 Exp-3 中验证改派后的新旧买家.
- 其余 6 项也已核对. 旧 MCP 服务与令牌轮换, 外部活动联动和配置分发, 页面改派与重试, 依赖 MCP 的实验入口均无现行实现. 参见 `internal/lifecycle/tokens_test.go:77-113`, `cmd/grad/main_test.go:206-226`, `internal/web/server_test.go:115-145,219-243,380-409` 和 `internal/exp/functional.go:49-84, security.go:450-495`. 现行钱包, SSE, 内嵌控制台和实验用改派按各项迁移说明保留.

### 验证范围

- [前序变更](../2026-12-15-redesign-agent-procurement-demo/proposal.md)的 4 份增量已合入主规范, 10 项新增和 5 项修改逐条匹配. 归档后 `openspec validate --all --strict` 通过 10/10 项, 原 4 条归档提示已消失. 在临时副本模拟应用本变更, 主规范严格校验通过 9/9 项. 本变更仍处于活动状态, 同步时按[任务说明](tasks.md#workflow-follow-up)更新 3 份主规范简介.
- 本轮重跑 `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff` 和 `node --test internal/web/demo.test.mjs` 均通过, 前端 49/49 项. 真实 Fabric, 浏览器, 模型及论文采样沿用下方已注明范围的既有记录, 本轮未重跑.

</details>

<details>
<summary>两项警告修复后, 前序变更同步前的核验记录</summary>

## 两项警告修复后复核

**`simplify-delegated-procurement` 的两项警告均已修复. 已执行的检查中有 0 项严重问题, 0 项警告, 0 项建议. 2 项移除要求仍缺少主规范基线, 未确认归档就绪.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)完成 22/22 项, 含本轮 6.1 和 6.2. 6 项新增与 22 项修改均有实现. 8 项移除已核对 6 项, 2 项缺少基线未验证. 无重命名. |
| 正确性 | 28/28 项新增或修改要求有实现依据. 5 份增量共 87 个场景, 沿用下方原 86 个场景的核验记录, 本轮补测多报价核账并复核任务取消与终端检视. |
| 一致性 | 符合[设计](design.md)的 4 项决策. 即时回执与审计核对共用订单记录逻辑, 任务索引复用框架的账本分页读取. 未增加模块或底座依赖. |

### 修复与回归证据

- [同轮多次询价后核对较早报价的订单](specs/embedded-demo-console/spec.md#scenario-同轮多次询价后核对较早报价的订单). 修复前, 测试捕获到确认 P1 成交后仍能提交的第二个运行请求. `internal/web/static/app.js:637-659,1061-1083` 现在按当前任务和运行定位下单步骤, 按实际提交的报价核对回执. `internal/web/demo.test.mjs:933-1055` 验证待核对期间禁止重试, 确认 800 元成交后不再发出启动请求, 匹配拒绝后仍可手动重试.
- [取消与大量委托](specs/agent-tool-runtime/spec.md#scenario-取消与大量委托). `internal/web/static/app.js:256-272,317-332,1166-1189,1391-1412` 在任务选择框, 风控列表, 委托树与路径提示中区分任务取消和委托状态. `internal/web/demo.test.mjs:495-520` 覆盖摘要和详情分别先确认取消的情况, 同一次刷新保留原到期时间和有效委托.
- [终端检视](specs/multi-instance-demo-cli/spec.md#scenario-终端检视完整信任链与委托树). `internal/procurement/observation.go:176-206` 通过 `Node.CurrentTasks` 读取当前账本记录, `cmd/grad/main.go:230-237` 输出任务 ID, 模式和状态. `internal/procurement/recovery_test.go:320-369` 与 `cmd/grad/main_test.go:63-176` 覆盖大记录提前分页, 旧页取消状态和多页委托历史. [实现契约](../../../../docs/IMPLEMENTATION.md)已同步.

### 本轮验证范围与限制

- 真实 Fabric 临时实例的两个初始任务均为 `ACTIVE`. 通过登记合约取消 `procurement-resource` 后, 控制台使用的 `Observe`, `ObserveTask` 与 `grad inspect` 均显示该任务为 `CANCELLED`. 详情修订号为 2, 三条委托均为 `ACTIVE`, 另一任务仍为 `ACTIVE`. 仅销毁本次新建且核对过归属的实例, 确认目录, 容器, 网络和卷无残留.
- `mise run build`, `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff`, Go 格式, JavaScript 语法及 `git diff --check` 均通过. `cmd/grad`, `internal/procurement`, `internal/web` 三个包的竞态检测通过. `node --test internal/web/demo.test.mjs` 通过 49/49 项. 多报价断流与页面刷新使用模拟接口, 本轮未重跑真实模型, 浏览器验收或论文采样.
- `openspec validate --all --strict` 通过 11/11 项, 仍有 4 条前序增量未合入的归档提示. 在临时副本按[既定顺序](tasks.md#workflow-follow-up)模拟合入两次变更, 每步主规范严格校验均通过 9/9 项. "B 域按需执行真实模型采购" 与 "四种可重复的真实协议演练" 仅见于前序增量, 当前主规范及其历史缺少同名要求. 待 `redesign-agent-procurement-demo` 同步后复核这两项移除. 本轮未同步主规范或归档变更.

</details>

<details>
<summary>两项警告修复前的核验记录</summary>

## 当前工作区核验结论

**`simplify-delegated-procurement` 已执行的检查中有 0 项严重问题, 2 项警告, 0 项建议. 2 项移除要求尚无主规范基线, 本次未确认归档就绪.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` [任务](tasks.md)已勾选 20/20 项. 6 项新增和 22 项修改均找到实现. 8 项移除中已核对 6 项, 另 2 项因主规范及其历史缺少原要求而未验证. 无重命名. |
| 正确性 | 已定位 28/28 项新增或修改要求的实现, 对照 5 份增量检查了 86 个场景的代码, 测试或验收记录. 补测发现多报价成交核对和已取消任务展示存在偏差. |
| 一致性 | 已核对[设计](design.md)的 4 项决策与代码组织. 单一 Go 模块, 框架依赖边界, B1 演示与按套件增加 B2 的装配符合设计. 订单和任务状态在展示时存在下述偏差. |

### 警告 1. 审计已确认成交, 同一委托仍能重试

在 [模型运行结束与订单确认](specs/agent-tool-runtime/spec.md#requirement-模型运行结束与订单确认) 场景中, B1 同轮先询 P1, 再询 P2, 使用 P1 报价下单. 首次回执中断后, C 的审计与订单都匹配原请求. 页面显示 "800 元 成交", 但点击 "用当前委托重试" 仍向 `POST /api/demo/runs` 提交了同一任务的新运行. 单报价对照组未发出该请求. 这与 [模型采购的重试条件](../../../../README.md#模型采购) 不符. 复现使用模拟接口, 只观察到手动启动新运行, 未观察到自动重下或第二笔真实订单.

`internal/web/static/app.js:647` 将最后一次询价存入 `demo.quote`. `:1049-1070` 已按原运行和报价找到订单, 却仅在该报价恰好是最后一次询价时设置 `demo.order`, 随后清除 `demo.uncertain`. 因此 `:605-608` 和 `:996-1005` 允许重试. 建议以当前任务, 运行和实际提交的报价关联成交状态, 保留原请求摘要核验. 在 `internal/web/demo.test.mjs:926` 附近补测多报价核账, 断言成交后不能重试且无新增启动请求. 后端允许选用先前报价, 见 `internal/procurement/round_test.go:187-193`.

### 警告 2. 任务列表未显示已取消状态

[取消与大量委托](specs/agent-tool-runtime/spec.md#scenario-取消与大量委托) 要求任务列表显示取消状态. `internal/procurement/observation.go:120-130` 已从账本读取并返回当前状态. 用相同的有效期和仍为 `ACTIVE` 的委托分别回放 `ACTIVE` 和 `CANCELLED` 任务, 页面列表, 选择框, 到期提示与路径文字完全相同. `internal/web/static/app.js:260-265,310-341,1154-1171` 没有展示任务状态. 终端的 `internal/procurement/observation.go:176-208` 和 `cmd/grad/main.go:230-236` 也仅保留任务 ID 与模式.

建议在控制台任务列表中展示当前登记状态, 区分任务取消, 委托撤销与模型运行取消. 终端可复用 `internal/framework/node.go:81-117` 的当前状态分页读取, 输出任务状态. 在 `internal/procurement/recovery_test.go:320-385` 的已取消任务用例基础上, 补测页面与 `grad inspect` 输出, 确认即使委托仍为 `ACTIVE` 也能辨认已取消的任务.

### 实现与场景证据

下表的场景数为增量规范条目数. 文件位置相对仓库根目录.

| 规范 | 新增或修改 / 场景 | 实现与核验依据 |
| --- | --- | --- |
| [智能体与钱包](specs/agent-tool-runtime/spec.md) | 10 / 26 | `internal/framework/gateway.go:78-115`, `gateway_test.go:94-177` 和 `internal/protocol/architecture_test.go:17-111` 覆盖非采购准入与依赖守卫. `internal/procurement/access.go:12-103`, `delegation.go:249-442`, `rotation.go:36-96`, `integration_test.go:498-533,620-677,877-912` 覆盖钱包, 交付与分页. `internal/demoagent/runner.go:99-217`, `model.go:79-199`, `purchase.go:56-176` 与 `runner_test.go:111-379` 覆盖显式启动, 调用边界, 取消与订单确认. |
| [控制台](specs/embedded-demo-console/spec.md) | 10 / 33 | `internal/web/server.go:93-257`, `hub.go:112-178` 提供快照, 管控和事件流. `internal/web/static/app.js:550-617,742-820,904-1071,1403-1505` 处理预设, 模型进展及刷新. `internal/web/server_test.go:107-409` 和 `demo.test.mjs:380-492,805-996,1114-1185` 覆盖异常回执, 历史回看与撤权. |
| [实例与命令](specs/multi-instance-demo-cli/spec.md) | 4 / 14 | `internal/lifecycle/manager.go:210-270,363-482`, `app.go:585-708` 与 `console_test.go:52-223` 覆盖实例分配, 域装配和独立停机. `cmd/grad/main.go:138-158,213-270` 与本次真链演练覆盖命令和检视输出. |
| [项目入口](specs/project-task-interface/spec.md) | 1 / 3 | `mise.toml:7-31`, `cmd/grad/main.go:53-75` 和 `internal/lifecycle/process.go:17-37` 对应五项任务, 实例就绪及浏览器交接. 复用与无模型演练另见下方既有验收记录. |
| [实验](specs/reproducible-procurement-experiments/spec.md) | 3 / 10 | `internal/exp/run.go:49-127`, `functional.go:24-125`, `security.go:450-495`, `dynamic.go:17-127`, `performance.go:91-285` 对应套件装配及判据. `functional_test.go:127-185`, `security_test.go:56-120` 和[正式证据索引](../../../../experiments/README.md#正式证据索引)覆盖两类客户端和签发角色对照. |

### 移除要求与归档顺序

- 对照[智能体主规范](../../../specs/agent-tool-runtime/spec.md)的 2 项, [控制台主规范](../../../specs/embedded-demo-console/spec.md)的 3 项和[实验主规范](../../../specs/reproducible-procurement-experiments/spec.md)的 1 项, 已确认旧 MCP 工具与令牌轮换, 外部接入及联动, 页面改派和旧实验入口均已移除. 隔离钱包, 内嵌页面, SSE 和实验用改派按新要求保留.
- **未验证的 2 项移除**为 "B 域按需执行真实模型采购" 和 "四种可重复的真实协议演练". 主规范及对应文件的 Git 历史均无同名基线. 两项原文分别在前序变更的[智能体增量](../2026-12-15-redesign-agent-procurement-demo/specs/agent-tool-runtime/spec.md#requirement-b-域按需执行真实模型采购)与[控制台增量](../2026-12-15-redesign-agent-procurement-demo/specs/embedded-demo-console/spec.md#requirement-四种可重复的真实协议演练)中.
- `openspec validate --all --strict` 通过 11/11 项, 同时提示 4 份增量当前无法直接归档. 在临时副本按要求标题模拟合入前序和本变更, 两步的主规范严格校验均通过 9/9 项. 实际同步时按[既定顺序](tasks.md#workflow-follow-up)先处理 `redesign-agent-procurement-demo`, 再复核上述 2 项移除并处理本变更. 3 份主规范的 `Purpose` 仍需在同步时更新.

### 本次验证范围

- 按 `mise.toml` 的构建参数在临时目录构建主程序和链码, 两份产物的 SHA-256 均与工作区已有构建一致. `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `go mod tidy -diff`, Go 格式检查, JavaScript 语法检查及 `git diff --check` 通过. 指定本机 macOS SDK 后 7 个包的竞态检测通过. `node --test internal/web/demo.test.mjs` 通过 46/46 项. 两项警告来自额外的内存夹具回放.
- 使用 `grad up --ephemeral` 新建单买家实例, 运行 `grad scenario run` 与 `grad inspect`. 两种根授权各有 1 笔 P1 成交 800 元, 1 次 P2 下单因 `AMOUNT_LIMIT_EXCEEDED` 被拒, 1 次撤权后询价因 `ANCESTOR_INACTIVE / REVOKED` 被拒. C 库共有 10 条决策, 2 笔订单均匹配放行决策的主体, 任务和请求摘要. 四域新库均无 `mcp_tokens` 表. 核对分配后仅销毁本次实例, 确认其目录, 容器, 网络和卷无残留.
- 复核 6 项正式证据和 4 项历史证据的 SHA-256, 全部与索引一致. 复算 4 行撤权统计和 32 行性能统计, 分位数一致, 均值在 CSV 舍入精度内. 10 轮撤权观测后零漏放. 深度文件只有汇总, 1/2/4/8 跳各 20 个放行样本, 无法独立重算深度分位数.
- 本次未重跑持久实例浏览器验收, 独立域进程, 真实模型或全套论文采样. CLI 撤权后测试的是再次询价. 原报价下单的撤权判据另由前端回归和已保存的 Exp-3 数据支持. 未同步主规范, 未归档变更.

</details>

<details>
<summary>上次核验记录, 保留当时的验证范围与结论</summary>

| 维度 | 结果 |
| --- | --- |
| 完整性 | [任务](tasks.md) 20/20 完成. 6 项新增和 22 项修改均有实现, 8 项旧要求已移除或由新要求取代. |
| 正确性 | 对照 5 份增量的 86 个场景审查代码和测试. 关键路径另用真实 Fabric, 浏览器及本地模型复核. |
| 一致性 | 符合[设计](design.md)中的包依赖, 单买家演示与按需双买家实验划分. 构建, 测试, 静态检查与依赖检查通过. |

## 规范与证据

文件位置以仓库根为起点. 场景数表示规范条目, 不等同于真实模型调用次数.

| 增量 | 新增或修改 / 移除 / 场景 | 实现与验证位置 |
| --- | --- | --- |
| [智能体与钱包](specs/agent-tool-runtime/spec.md) | 10 / 3 / 26 | `internal/protocol/architecture_test.go:40` 解析全部生产源码, `internal/framework/gateway_test.go:94` 用内存账本和文件归档业务验证准入. `internal/procurement/round_test.go:18`, `:52`, `:125` 检查持有者, 审计和回执. `internal/procurement/recovery_test.go:55` 起覆盖交付与任务恢复. `internal/demoagent/runner.go:99`, `model.go:98`, `purchase.go:52` 分别约束启动, 模型对话和本轮函数, 见 `runner_test.go:111` 起的并发, 取消与异常用例. |
| [控制台](specs/embedded-demo-console/spec.md) | 10 / 4 / 33 | `internal/web/server.go:98` 和 `:279` 限定请求与写入权限. `internal/web/server_test.go:277` 起核对回执和越界请求. `internal/web/static/app.js:550`, `:776`, `:950` 处理预设与运行状态. `internal/web/demo.test.mjs:380`, `:906`, `:1114` 覆盖失效回执, 待核对和父委托事件. |
| [实例与命令](specs/multi-instance-demo-cli/spec.md) | 4 / 0 / 14 | `internal/lifecycle/manager.go:210` 分配实例, `internal/lifecycle/app.go:213` 按域装配. `internal/lifecycle/console_test.go:52` 用两个回环监听器和模拟模型检验运行隔离与独立关停, `:197` 验证临时实例不监听控制台. `cmd/grad/main_test.go:190` 验证命令移除与保留. |
| [项目入口](specs/project-task-interface/spec.md) | 1 / 0 / 3 | `mise.toml:7` 保留五个入口. 持久实例重复启动后分配与审计保持不变, 未配置模型仍能运行三种预设. |
| [实验](specs/reproducible-procurement-experiments/spec.md) | 3 / 1 / 10 | `internal/exp/run.go:49` 选择主体清单, `functional.go:16` 和 `security.go:455` 核对采购和签发. `internal/exp/functional_test.go:127`, `:169` 与 `security_test.go:56` 核对客户端及拒绝判据. 新旧数据分列于[实验手册](../../../../experiments/README.md). |

旧角色工具服务, 轮换凭据, 外部进程与旧接入方式已从生产代码和依赖图移除. 内嵌页面, 动态刷新和隔离实验沿用现有技术实现. 新要求明确其单智能体行为. 改派仅保留给独立身份的对照实验和测试.

## 复核结果

- `mise run build`, `mise run test`, `go test -count=1 ./...`, `go vet ./...`, `go mod tidy -diff` 通过. 7 个相关包的竞态检测通过. `node --test internal/web/demo.test.mjs` 通过 46 项. 主程序及演示启动不需要 Node.
- 在临时实例分进程启动 T/A/B/C, 逐一核对健康与分配, `grad scenario run` 和 `grad inspect` 的结果一致. 持久实例在 1440 和 390 像素宽度下均可阅读演示与审计. 两种根授权的三种预设均分别通过一键和逐步执行, 每组 6 轮均对应 C 的 12 条决策, 2 笔订单及 4 次拒绝.
- [正式证据索引](../../../../experiments/README.md#正式证据索引)区分自主选品, 受控模型和确定性实验. 首次受控实验因报价过期失败, 记录单列. 单独重跑 4 例全部通过, 未改变报价期限. 旧证据摘要不变. 本次临时实例自动或按分配销毁, 两个验收用命名实例定向清理, 本地测试模型已停止.
- `openspec validate --all --strict` 通过 11/11. 4 条信息提示来自尚未同步的前序新增要求. 在临时副本依次应用前序和本次增量后, 主规范严格校验通过 9/9. 未改写现有主规范或历史归档.

## 结论

严重问题 0, 警告 0, 建议 0. 核验通过. 归档时先处理 `redesign-agent-procurement-demo`, 再处理本变更. 依照[同步说明](tasks.md#workflow-follow-up)更新三个主规范简介.

</details>
