# simplify-demo-reset 核验报告

**第 14 组的 3 个问题均已复现并修复.** 6 项检查均已执行, 未发现未解决的严重问题 (CRITICAL), 警告 (WARNING) 或建议 (SUGGESTION). 可归档, 本轮未归档.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 的 4 类制品齐全. [任务清单](tasks.md)完成 58/58 项, `openspec instructions apply` 返回 `all_done`. 5 项新增和 13 项修改均有实现, 3 项移除已对照主规范确认, 无重命名. |
| 正确性 | 18/18 项需求共 86 个场景有实现与测试或隔离验收依据. [实例管理](specs/multi-instance-demo-cli/spec.md) 63 个, [实验](specs/reproducible-procurement-experiments/spec.md) 11 个, [项目入口](specs/project-task-interface/spec.md) 9 个, [账本](specs/permissioned-ledger/spec.md) 3 个. 本轮新增 2 个实例管理场景和 1 个实验场景. |
| 一致性 | [设计](design.md)的 4 项决策均有实现依据. 重置入口仍独立于业务构建. 工作区统一定义暂存区与实验保留路径, 重试按现有材料核对归属. 引导复用交付和确认流程, 不创建采购任务. 依赖边界和格式检查通过. |

## 第 14 组修复与回归

下表路径相对于 `internal/`.

| 任务 | 实现 | 回归证据 |
| --- | --- | --- |
| 14.1 输出路径经过链接后回到上级 | `exp/output.go:16-55,124-145` 在处理 `..` 前解析已有链接, 先检查保留路径再创建批次. `exp/run.go:69-78` 在此之后才申请实例. | `exp/output_test.go:14-82` 覆盖绝对和相对路径. 修复前 `link/../reports` 会在工作区根目录下误建 `reports`. 修复后拒绝进入演示, 独立目录的批次位于链接目标的上一级. 另核对缺失目录, 权限不足和链接循环. |
| 14.2 旧演示的父目录单独挂载 | `workspace/reset.go:37-52,87-182,195-226` 在原挂载内原子改名, 停机及删除前检查挂载, 清后复查暂存区. `workspace/root.go:115-128,178-238` 保留输出路径并核对尚存的归属记录. | `workspace/reset_test.go:168-283` 模拟暂存后中断, 两份记录已删除, 嵌套挂载阻塞及解除后重试. 链接, 未知目录, 外工作区分配, 临时标记和挂载均在调用进程或 Docker 工具前被拒绝. `exp/report_test.go:702-718` 验证不能在暂存区创建实验批次. |
| 14.3 首次引导重试补交本域出示 | `procurement/peers.go:767-796` 将域认证续签与日常凭证扫描分开. `procurement/scene.go:421-488,866-880` 允许引导使用原凭证重新交付, 拒绝为已有登记生成替代签名. `procurement/peers.go:425-505` 仍逐项确认交付. | `procurement/integration_test.go:377-432` 在 B1 已发布但本域出示缺失时复现原先的 `PATH_INVALID`. 探活返回 503, 日常维护不补写. 缺少原凭证时重试失败, 恢复后四域均就绪. 出示, 原凭证, 指针和完整账本逐字节不变. |

### 隔离验证与范围

- 在禁网的 Linux arm64 一次性容器内, 将 `.local/instances` 挂载为独立 tmpfs, 新演示位于容器文件系统. 修复前 `grad-clean` 在模拟卷已删除后因跨设备改名报 `EXDEV`. 修复后连续两次成功, 新旧演示和暂存区均不存在, 相邻实例报告保持原文. 另在 Linux 容器执行 `internal/workspace` 测试通过. 挂载和文件操作真实执行, `ps` 与 Docker CLI 使用测试替身.
- 下列定向测试通过 3 轮. `GOFLAGS=-count=1 mise run test`, `go vet ./...` 和 `node --test internal/web/demo.test.mjs` (94/94) 均通过. 使用 macOS SDK 和 `CGO_ENABLED=1` 对 `workspace`, `exp`, `procurement` 执行 `go test -race -count=1` 通过. 在临时目录构建 macOS 的 `grad` 和 Linux arm64 的 `grad-clean`, `authregistry` 成功.
- `gofmt -l cmd internal` 和 `git diff --check HEAD` 未报告问题. `openspec validate simplify-demo-reset --strict` 及 `openspec validate --all --strict` (10/10) 通过.
- 对照[主规范](../../specs/multi-instance-demo-cli/spec.md)第 9-27, 115-122, 263-269 行核实 3 项移除. `internal/lifecycle/manager.go:360-374` 和 `cmd/grad/main_test.go:345-370` 拒绝第二个持久演示. `internal/procurement/peers.go:870-891`, `integration_test.go:1269-1290` 和 `recovery_test.go:119-139` 核实引导不续建过期任务或补签中断的路径.
- 其余场景结合下方历次需求映射, 隔离验收记录和本轮离线测试复核. 本轮未启动真实 Fabric, 未操作用户实例或调用外部模型. 重置期间仍须保持挂载关系稳定.

```sh
mise exec -- go test -count=3 -run 'Test(ExperimentOutput|ExperimentRejectsDemoOutput|Reset|Bootstrap|ReadinessDoesNotReplaceMissingBuyer)' ./internal/workspace ./internal/exp ./internal/procurement
```

---

<details>
<summary>第 13 组核验记录</summary>

**第 13 组的 3 个问题均已复现并修复.** 核验未发现严重问题 (CRITICAL), 警告 (WARNING) 或建议 (SUGGESTION). 6 项适用检查均已执行. 可归档, 未执行归档.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 的 4 类制品齐全. [任务清单](tasks.md)完成 55/55 项, `openspec instructions apply` 返回 `all_done`. 5 项新增和 13 项修改均有实现. 对照主规范确认 3 项移除, 无重命名. |
| 正确性 | 18/18 项需求共 83 个场景有实现和测试或隔离验收依据. [实例管理](specs/multi-instance-demo-cli/spec.md) 61 个, [实验](specs/reproducible-procurement-experiments/spec.md) 10 个, [项目入口](specs/project-task-interface/spec.md) 9 个, [账本](specs/permissioned-ledger/spec.md) 3 个. 本轮新增 3 个实例管理场景. |
| 一致性 | [设计](design.md)的 4 项决策均有实现依据. 工作区模块统一解析 Linux 挂载表, 独立重置仍只需标准库和工作区模块. 预留与前台启动使用同一实例锁. 探针只读取公开身份和登记, 不创建钱包任务. 架构和格式检查通过. |

## 第 13 组修复与回归

下表路径相对于 `internal/`.

| 任务 | 实现 | 回归证据 |
| --- | --- | --- |
| 13.1 挂载数据保护 | `workspace/reset.go:38-55,89-117` 在停机前检查当前和已核实的旧持久演示, 在移动旧目录和递归删除前复查. `workspace/mounts.go:17-103` 在 Linux 核对挂载点路径, 在 macOS 比较目录设备号. | `workspace/mounts_test.go:10-41` 覆盖同设备挂载, 转义, 表不完整和真实系统挂载. `workspace/reset_test.go:80-166` 覆盖目录自身, 子路径, 盘点失败, 停机后出现的挂载和解除挂载后重试. 旧临时目录, 未核实目录和相邻挂载不阻塞重置. |
| 13.2 目录丢失时的前台锁 | `lifecycle/manager.go:382-408` 先核对目录和前台锁, 再检查托管进程及创建预留. 无本地分配时 `lifecycle/inventory.go:150-165` 仍检查所有同名残留. | `lifecycle/recovery_test.go:614-653` 移走目录并保持真实前台共享锁. 启动返回失败且没有重建目录. 释放锁后停机仍报告原容器, 未改动模拟容器记录. |
| 13.3 资源预授权受托者 | `exp/demo.go:115-177,205` 在停止排序节点前核实 A1 的 DID, 所属域和状态. 资源权威来自 C, 符合 `protocol/records.go:155-156,178-185` 和 `chaincode/grant.go:17-28`. | `exp/demo_test.go:98-170` 覆盖 A0 活跃, 暂停, 撤销和 A 域撤回采购权威. A1 缺失, 暂停, 撤销, DID 或域不符, A 或 C 不活跃, C 缺少权威时均未调用停机命令或提交任务. |

### 隔离验收

- Linux arm64 禁网容器中, 修复前 `grad-clean` 在返回挂载点忙之前已删掉 tmpfs 内的报告. 修复后对该挂载及 3 个真实绑定挂载复测. 当前演示根目录, 当前演示子目录和旧持久演示子目录与工作区设备号相同, 均在调用测试替身 `ps` 和 `docker` 前报告准确路径并退出, 报告原文保留. 改为同前缀相邻挂载后重试成功, 两个目标目录已移除且报告仍在.
- 在 Linux 容器运行 `internal/workspace` 测试通过. 用临时 Go overlay 对 `exp/output.go:99-123` 和 `workspace/mounts.go:107-149` 连续复核 3 轮. 新旧演示子目录的绑定别名, 演示内独立卷的子目录别名和各自未创建的子路径均被拒绝, 独立挂载每轮可创建一个实验批次.
- 在独立临时工作区执行 `grad up --ephemeral` 和 `grad scenario fault`. 真实 Fabric 停止一个排序节点后提交成功, 停止两个时区块高度维持 27, 恢复后新提交使高度升至 28. 用 `Read(task/<id>)` 查验首次及恢复后的任务, 均为 `RESOURCE_PREAUTH`, 受托者 A1, 资源权威 C0. 演练前后的 `grad inspect` 输出逐字节一致. 已定向销毁本轮临时分配, 确认目录不存在且该工作区 `grad ps` 无记录.
- 另用临时 Go overlay 连续 3 轮复核原前台锁用例和 A0 暂停场景. 在项目内存账本上调用实际链码, 探针构造的 A1 任务登记成功, 改用暂停中的 A0 后返回 `INVALID_SCHEMA`. 真实 Fabric 演练未改变身份状态.

### 核验范围

- 下列定向回归连续通过 3 轮. `GOFLAGS=-count=1 mise run test`, `go vet ./...` 和 `node --test internal/web/demo.test.mjs` (94/94) 均通过. 使用 macOS SDK 和 `CGO_ENABLED=1` 执行 `go test -race -count=1 ./internal/workspace ./internal/lifecycle ./internal/exp` 通过. 在临时目录构建了 macOS 的 `grad` 和 Linux arm64 的 `grad-clean`, `authregistry`.
- `gofmt -l cmd internal` 和 `git diff --check HEAD` 未报告问题. `openspec validate simplify-demo-reset --strict` 及 `openspec validate --all --strict` (10/10) 通过.
- 对照[主规范](../../specs/multi-instance-demo-cli/spec.md)第 9-27, 115-122, 263-269 行核实移除项. `internal/lifecycle/manager.go:360-374` 和 `cmd/grad/main_test.go:345-370` 拒绝第二个持久演示. `internal/procurement/peers.go:866-886`, `integration_test.go:1217-1247` 和 `recovery_test.go:119-139` 核实引导不补建过期任务或中断的委托路径.
- 其余场景结合下方历次需求映射, 既有隔离验收记录和本轮离线测试复核. 未操作用户实例, 未调用外部模型. 挂载检查与文件删除分步执行, 重置期间应保持挂载关系稳定.

```sh
mise exec -- go test -count=3 -run 'Test(Reset|SystemMount|RemovalMount|ExperimentOutput|UpCannotHide|FaultProbe|ScenarioRun|QuorumPause)' ./internal/workspace ./internal/lifecycle ./internal/exp
```

</details>

---

<details>
<summary>第 12 组核验记录</summary>

**第 12 组的 5 个问题均已复现并修复.** 新增的 5 个回归测试各通过 3 轮. 本轮检查未发现严重问题 (CRITICAL), 警告 (WARNING) 或建议 (SUGGESTION). 可归档, 未执行归档.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 的[任务清单](tasks.md)已完成 52/52 项. 4 类制品均已完成, `openspec instructions apply` 返回 `all_done`. 5 项新增和 13 项修改需求均有实现, 3 项移除已对照主规范确认, 无重命名. |
| 正确性 | 18/18 项需求共 80 个场景有实现及测试或隔离验收证据. [实例管理](specs/multi-instance-demo-cli/spec.md) 58 个, [实验](specs/reproducible-procurement-experiments/spec.md) 10 个, [项目入口](specs/project-task-interface/spec.md) 9 个, [账本](specs/permissioned-ledger/spec.md) 3 个. 本轮新增前两份规范中的 2 个和 3 个场景. |
| 一致性 | [设计](design.md)的 4 项决策与实现一致. 独立清理入口和工作区仍只依赖标准库及项目内的工作区代码. 工作区定义保留路径, 实验在分配前统一检查, 未改变业务引导和实验判据. 架构守卫与格式检查通过. |

## 第 12 组修复与复核

下表路径相对于 `internal/`. 实验入口 `exp/run.go:69-78` 先调用 `newRunDirectory`, 通过后才申请临时实例.

| 任务 | 修复 | 回归证据 |
| --- | --- | --- |
| 12.1 旧临时分配标签冲突 | `workspace/reset.go:52-73` 在首次删除前核对旧临时分配 ID 与所有持久资源, 冲突时报告资源和分配. | `workspace/reset_test.go:70-123` 的 `TestResetRejectsPersistentLabelForLegacyTemporaryDemo` 分别模拟容器, 网络和卷冲突. 三种情况均未调用删除命令, 当前目录保留. 标签纠正后只回收当前演示, 旧临时记录仍有效. |
| 12.2 单独挂载的演示子目录 | `exp/output.go:99-145,164-172` 用 Linux 挂载表的设备号和文件系统内路径识别来源, 也检查挂在演示目录内的其他卷. | `exp/output_test.go:15-43` 的 `TestExperimentOutputBindMounts` 覆盖新旧目录, 空格转义, 嵌套挂载与未创建的后缀. 不同设备上的同名路径和同前缀相邻目录仍可用. |
| 12.3 中文工作区停机 | `workspace/service.go:41-49,110-134` 仅对两次 `ps` 调用设置 `LC_ALL=C.UTF-8`, 仍核对可执行路径和完整参数. | `lifecycle/process_test.go:447-501` 的 `TestServiceOwnershipInCLocale` 在 macOS 的 `LC_ALL=C` 下启动中文带空格路径的真实测试子进程. 停机和重置均等到进程退出. 重置时路径不符或停机时分配不符均保留进程与原分配. |
| 12.4 演示父目录无法遍历 | `exp/output.go:15-31,55-97` 在保留路径一侧继续核对可访问的祖先, 输出自身仍须可解析. | `exp/output_test.go:45-75` 的 `TestExperimentOutputWithInaccessibleDemoParent` 在缺少搜索权限和链接循环时均能创建独立批次. 输出经过受阻目录时分别返回权限错误和 `ELOOP`. 两个分支均已执行. |
| 12.5 未创建的锁名别名 | `exp/output.go:33-44,85-89` 在匹配共同祖先后按完整路径段进行 Unicode 简单大小写折叠. | `exp/output_test.go:77-103` 的 `TestExperimentOutputLockAliases` 覆盖长 s (U+017F), 大写锁名与父目录链接. 拒绝后锁目录为空, 原锁均可取得, 相邻目录仍能写入. |

### 核验范围

- 在禁用网络的临时 Linux 容器中实测绑定挂载. 用 `os.SameFile` 确认新旧演示子目录, 指向挂载点的符号链接和卷内再次挂出的子目录. 连续 3 轮均拒绝这 4 个位置及其未创建的子路径, 两个独立挂载每轮各生成 1 个批次, 受保护位置未产生文件.
- 用 Go overlay 复跑审查时的复现用例. 在临时中文工作区用构建出的 `grad exp` 核对 4 种锁名别名, 均提示 `--out .local/experiments`, 未创建锁目录项或分配实例.
- `GOFLAGS=-count=1 mise run test`, `go vet ./...` 和 `node --test internal/web/demo.test.mjs` (94/94) 通过. 使用本机 macOS SDK 和 `CGO_ENABLED=1` 运行 `go test -race -count=1 ./internal/exp ./internal/workspace ./internal/lifecycle` 通过. 已在临时目录构建 `grad`, `grad-clean` 和 Linux arm64 链码 `authregistry`.
- `gofmt -l cmd internal` 和 `git diff --check HEAD` 未报告问题. `openspec validate simplify-demo-reset --strict` 和 `openspec validate --all --strict` (10/10) 通过.
- 其余场景沿用下方的实现映射与隔离验收记录. 对照[主规范](../../specs/multi-instance-demo-cli/spec.md)第 9-27, 115-122, 263-269 行, 核实第二个持久演示已被拒绝 (`internal/lifecycle/manager.go:355-370`, `cmd/grad/main_test.go:345-367`), 引导不再补建过期示范路径或恢复中断的委托 (`internal/procurement/peers.go:867-886`, `internal/procurement/integration_test.go:284-324,1218-1251`, `internal/procurement/recovery_test.go:119-139`).
- 本轮资源删除测试使用模拟 Docker, 真实容器仅验证挂载. 未运行真实 Fabric 或外部模型, 未操作用户实例. Linux 输出检查要求可读取 `/proc/self/mountinfo`. 在同一工作区内, 即使卷区分大小写, 也会保留按 Unicode 简单大小写折叠后等价的路径名.

</details>

---

<details>
<summary>第 11 组核验记录</summary>

**第 11 组的 4 个问题均已修复并补充回归测试.** `spec-driven` 的[任务清单](tasks.md)已完成 47/47 项. 本轮复核[实例清理](specs/multi-instance-demo-cli/spec.md)和[实验输出隔离](specs/reproducible-procurement-experiments/spec.md), 未执行归档.

## 第 11 组修复与复核

| 任务 | 修复与回归证据 |
| --- | --- |
| 11.1 旧前台锁无法检查 | `TestResetRequiresAccessibleLegacyForegroundLock` 验证旧目录不可访问时返回权限错误, 恢复访问后共享锁仍阻止重置. 两次失败均保留当前演示且未调用 Docker, 释放锁后重试成功. `TestRejectRedirectedDirectory` 覆盖旧演示目录指向外部的情况. |
| 11.2 旧临时服务从其他路径启动 | `TestTemporaryCleanupChecksLegacyServiceFromAnotherBinary` 验证同一分配的服务阻止停机和销毁, 报告 PID 并保留进程, 元数据和卷. 同名不同分配的服务不受影响. |
| 11.3 检查期间演示目录消失 | `TestExperimentOutputRemainsReservedDuringReset` 和 `TestExperimentOutputVolumeAlias` 在记录保留路径后移除演示目录, 验证原路径, 符号链接解析后的路径和 macOS Data 卷别名均仍受保护. |
| 11.4 演示父目录损坏 | `TestExperimentOutputSurvivesDamagedDemoParent` 验证 `.local/demo` 为普通文件时独立批次仍可创建, 实际输出路径经过该文件时返回 `ENOTDIR`, 原文件内容不变. |

### 本轮验证范围

- 上述 6 个测试连续通过 3 轮, 无跳过. 另用 Go overlay 复跑审查时的 4 个复现用例, 全部通过. 并发删除和重建演示目录时, 8000 次尝试均未在保留位置创建批次.
- `GOFLAGS=-count=1 mise run test`, `go vet ./...` 和 `node --test internal/web/demo.test.mjs` (94/94) 通过. 使用本机 macOS SDK 和 `CGO_ENABLED=1` 运行 `go test -race -count=1 ./internal/exp ./internal/workspace ./internal/lifecycle` 通过. 在临时目录构建 `grad` 和 `grad-clean` 成功.
- `gofmt -l cmd internal`, `git diff --check HEAD`, `openspec validate simplify-demo-reset --strict` 和 `openspec validate --all --strict` (10/10) 通过.
- 使用临时目录, 测试子进程和模拟 Docker. 未操作用户实例, 未运行真实 Fabric 或外部模型.

</details>

---

<details>
<summary>第 10 组核验记录</summary>

**第 10 组的 3 个回归问题已修复.** 6 项适用检查通过, 未发现未解决的严重问题 (CRITICAL), 警告 (WARNING) 或建议 (SUGGESTION). 可归档, 未执行归档.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 的[任务清单](tasks.md)已完成 43/43 项, 5 项新增和 13 项修改需求均有实现. 对照[主规范](../../specs/multi-instance-demo-cli/spec.md)核对了 3 项移除, 无重命名. |
| 正确性 | 18/18 项新增或修改需求有实现和验证依据. 沿用下方 75 个场景的映射, 本轮重点复核[实验输出](specs/reproducible-procurement-experiments/spec.md)及[旧服务归属和跨域就绪](specs/multi-instance-demo-cli/spec.md). |
| 一致性 | [设计](design.md)的 4 项决策与实现一致. 清理仍只依赖标准库和工作区模块. 续签位置保存在采购场景内, 不改变协议或钱包格式. 架构守卫和格式检查通过. |

## 第 10 组修复与复核

下表路径相对于 `internal/`. 3 项均先复现再修复. 新增回归测试各通过 3 轮, 并通过竞态检测.

| 任务 | 修复 | 回归证据 |
| --- | --- | --- |
| 10.1 挂载路径别名 | `exp/run.go:149` 核对已有祖先的文件身份和未创建的后缀. | `exp/report_test.go:603` 在 macOS Data 卷别名下验证 7 个保留路径. 原先全部误放行, 修复后均在创建目录前拒绝, 相邻目录仍可用. |
| 10.2 旧目录不可用 | `workspace/reset.go:54` 和 `workspace/service.go:83` 用待删持久资源的分配 ID 复查进程, 不凭 Docker 标签终止服务. | `lifecycle/process_test.go:312` 用真实测试子进程和模拟 Docker 分别验证仅剩容器, 网络或卷. 原先误报成功, 现在报告 PID 和停机提示并保留现场. 临时和其他工作区的标签不阻止重置. |
| 10.3 续签后反复探活 | `procurement/peers.go:589` 和 `procurement/scene.go:626` 仅记住已核对的续签 ID 及对应密钥. 每次重读当前登记并核验出示. | `procurement/renewal_test.go:352` 验证 B 首次查找续签 3 轮的 C0 需 4 次读取, 重复探活 1 次, 新增一轮后 2 次. 覆盖超时与恢复, 缺失或损坏的记录, 双方换钥和并发探活. `renewal_test.go:268` 复查当前出示缺失及过期前驱撤销. |

### 本轮验证范围

- 独立复跑评审时的 3 个临时 Go overlay 用例. 在单买家模拟账本中, 续签 0, 10, 20, 30 轮后, C 域重复探活每次读取远端凭证的次数从 4, 44, 84, 124 变为 4, 4, 4, 4. 每次跨过 10 轮后首次检查需 44 次. 冷启动仍需遍历历史, 这些数值仅统计读取次数.
- `GOFLAGS=-count=1 mise run test`, `go vet ./...`, `node --test internal/web/demo.test.mjs` (94/94), `gofmt -l cmd internal` 和 `git diff --check` 均通过. 以本机 macOS SDK 和 `CGO_ENABLED=1` 运行 `go test -race -count=1 ./internal/exp ./internal/procurement ./internal/workspace ./internal/lifecycle` 通过.
- 在隔离源码副本中执行 `mise run build` 并另行构建 `grad-clean`. 用模拟 ps 和 Docker 验证命令行. `grad exp` 拒绝经卷别名指向共享锁的输出路径. 仅剩卷且存在匹配的旧服务时, `grad-clean` 非零退出并保留演示. 模拟服务退出后连续两次重置成功, 临时实例和实验报告标记未变.
- `openspec validate simplify-demo-reset --strict` 和 `openspec validate --all --strict` (10/10) 通过. 本轮未操作用户实例, 未重跑真实 Fabric, 浏览器或外部模型, 未另挂载大小写敏感卷.

</details>

---

<details>
<summary>第 9 组核验记录</summary>

**复核通过, 可归档.** 第 9 组的 4 项警告均已修复并纳入仓库回归测试. 6 项适用检查全部完成, 剩余严重问题 (CRITICAL), 警告 (WARNING) 和建议 (SUGGESTION) 均为 0. 未执行归档.

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | `spec-driven` 的[任务清单](tasks.md)已完成 40/40 项, 无不可读的跟踪文件. 5 项新增和 13 项修改需求均有实现. 对照[主规范](../../specs/multi-instance-demo-cli/spec.md)确认已移除第二个持久演示, 到期示范路径补建和未完成引导的路径恢复. 无重命名. |
| 正确性 | 18/18 项新增或修改需求均有实现和验证依据. 共核对 75 个场景, 其中[演示与临时验证](specs/multi-instance-demo-cli/spec.md) 56 个, [账本](specs/permissioned-ledger/spec.md) 3 个, [任务入口](specs/project-task-interface/spec.md) 9 个, [实验](specs/reproducible-procurement-experiments/spec.md) 7 个. 本次新增工作区别名和读取期间恢复身份两个场景, 细化部署证据, 旧服务冲突及实验输出的判定. |
| 一致性 | [设计](design.md)的 4 项决策均与实现一致. 工作区统一确定资源归属, 生命周期统一检查部署证据, 采购场景负责核对密钥和凭证. 清理入口仍仅依赖标准库与 `internal/workspace`. 架构守卫和格式检查通过. |

## 第 9 组修复与复核

下表路径相对于 `internal/`. 其余需求和场景的核对依据保留在下方原记录中. 本次复核区分源码与测试覆盖和实际运行的检查.

| 任务 | 修复 | 回归证据 |
| --- | --- | --- |
| 9.1 工作区路径别名 | `workspace/root.go:23-92` 从操作系统取得实际工作目录, 显式路径按目录项和文件身份解析. 同一目录使用同一演示路径和 Docker 筛选条件, 不合并实际不同的目录. | `workspace/root_test.go:24`, `exp/report_test.go:565` 核对父目录和仓库名的大小写变化, 子目录启动, 重置和实验输出拒绝. 本机卷上两种写法指向同一目录. |
| 9.2 预留与部署证据冲突 | `lifecycle/manager.go:283-312` 补查排序节点通道记录, 排序节点及 Peer 的入网日志, A/B/C 数据库的 `-wal`, `-shm`, `-journal` 文件. | `lifecycle/recovery_test.go:165` 的 15 种冲突均阻止启动, 停机, 定向销毁和自动回收, 保留原材料及元数据. `lifecycle/recovery_test.go:118` 验证首次写根后中断仍可沿用原根. |
| 9.3 旧服务路径和归属冲突 | `workspace/root.go:175`, `workspace/service.go:85` 将报告冲突所用的 ID 与允许回收的 ID 分开. 两份本工作区记录的临时属性或分配 ID 冲突时, 从其他路径启动且匹配任一记录的进程也会阻止重置. | `lifecycle/process_test.go:215` 断言报告 PID 和停机提示, 未访问 Docker, 当前演示, 旧目录和进程均保留. 已核实的临时服务和其他工作区进程不阻止重置. |
| 9.4 恢复身份与委托签名交错 | `procurement/scene.go:231,757`, `procurement/delegation.go:212-266` 用选取凭证时核对通过的同一把密钥签名, 避免旧签名与新凭证写入同一草稿. | `procurement/recovery_test.go:496` 在读取旧版 C0 后立即恢复当前身份. 首次请求返回 `KEY_VERSION_STALE`, 无 G0 草稿或登记. 健康检查通过, 原任务重试成功并可询价. |

## 本次执行结果

- 4 个原始复现用例通过临时 Go overlay 各复跑 3 次, 全部通过. 下列 7 个仓库测试各运行 3 次, 另使用 `-race` 运行 1 次, 均通过.

```sh
mise exec -- go test -count=3 -run '^Test(CheckoutSpellingPreservesOwnership|ExperimentRejectsDemoOutputFromCheckoutAlias|ResetVerifiesLegacyServiceIdentity|DemoPathsAndLegacyEvidence|InterruptedRootPublication|ReservationRejectsDeploymentEvidence|GrantSignerRestoredDuringCredentialSelection)$' ./internal/workspace ./internal/lifecycle ./internal/exp ./internal/procurement
```

- `GOFLAGS=-count=1 mise run test` 全量离线测试及架构守卫通过. `node --test internal/web/demo.test.mjs` 通过 94/94 项. `gofmt -l cmd internal` 无输出, `git diff --check` 通过.
- `openspec validate simplify-demo-reset --strict` 通过, `openspec validate --all --strict` 通过 10/10 项. `mise tasks` 列出 5 个公开任务. 隔离源码副本中 `mise run build`, `grad --help` 和 `go vet ./...` 通过.
- 在隔离副本中模拟 ps 与 Docker. 两种大小写路径运行 `grad ps` 得到相同的资源筛选条件, 从别名连续两次运行 `grad-clean` 均成功. 另在没有构建产物且主程序和链码均含语法错误的副本中连续两次运行 `mise run clean` 均成功. 两组检查都保留了临时实例和实验标记文件.
- 本次未操作用户实例, 未重新运行真实 Fabric, 交互式浏览器或外部模型. 工作区别名测试在本机大小写不敏感的卷上运行, 未另挂载大小写敏感卷.

</details>

---

<details>
<summary>此前的核验记录及需求映射, 以下结论仅适用于当时的用例</summary>

**复核通过, 可归档.** 4 项警告已修复, 1 项建议已采纳. 5 个复现用例均已纳入仓库回归测试. 未执行归档.

| 维度 | 结果 |
| --- | --- |
| 完整性 | `spec-driven` 的[任务清单](tasks.md)已完成 36/36 项, 无不可读的跟踪文件. 5 项新增和 13 项修改需求均有实现. 3 项移除已对照主规范确认, 无重命名. |
| 正确性 | 18/18 项新增或修改需求均已映射到实现和验证依据, 共 73 个场景. 本轮补充 4 个 CLI 场景和 1 个实验输出场景. |
| 一致性 | [设计](design.md)的 4 项决策均有实现依据. 独立清理入口与应用共用工作区模块, 生命周期操作核对归属, 清理后复查, 调用方按需建立采购任务. 新实现沿用原有模块边界和测试方式, 架构守卫通过. |

6 项适用检查均已执行, 无跳过项. 场景计数包含代码检查, 自动化测试和隔离运行证据, 不代表逐项进行过真实环境端到端测试.

## 问题分级

| 严重程度 | 未解决项 | 结论 |
| --- | ---: | --- |
| 严重问题 (CRITICAL) | 0 | 无未完成任务, 整项实现缺失或已移除行为残留. |
| 警告 (WARNING) | 0 | 4 项原警告均有回归测试, 复核通过. |
| 建议 (SUGGESTION) | 0 | 实验输出已避开三个演示锁及两个共享锁, 含各自的子路径. |

## 本轮修复与回归

下表对应[任务 8.1 至 8.5](tasks.md). 路径相对于 `internal/`. 修复前已用仓库内的测试复现每项故障. 修复后用 Go 的 `-overlay` 独立重跑原始 5 例, 全部通过. 仓库内的测试补充了错误对象, 无副作用和恢复后重试等断言, 日常回归无需外部文件.

| 项目 | 实现 | 回归证据 |
| --- | --- | --- |
| 8.1 目录丢失后重启再停机 | `lifecycle/manager.go:370-386`, `workspace/service.go:39-139`. 在实例锁内检查带当前工作区标记的演示服务, 发现存活进程时拒绝新建预留. | `lifecycle/recovery_test.go:575-628`. `TestUpCannotHideRunningDemoAfterDirectoryLoss` 移走目录后先后执行停机, 启动和停机. 三次都报告原 PID, 未创建替代目录, 原进程仍存活. 另测旧版和其他工作区服务不阻塞分配. |
| 8.2 本地身份回退 | `procurement/scene.go:229-253,738-776`, `procurement/delegation.go:220-225,253-266`. 选取凭证时按本域 Peer 的当前登记核对持有者和签发者, 在错误草稿写入前拒绝旧版本. | `procurement/recovery_test.go:418-478`, `procurement/integration_test.go:442-459`. `TestRestoredWalletCannotPinStaleGrant` 分别回退 B1 和 IB. 健康检查返回 503, 选取返回 422 和 `KEY_VERSION_STALE`, 对应的 G2 或 G1 没有草稿或登记. 恢复后原任务及新任务均可创建路径并询价. |
| 8.3 已登记的续签未完成交付 | `procurement/peers.go:755-821`, `procurement/scene.go:615-648,815-903`. 先沿过期记录查找后继, 补交后才更新指针. | `procurement/renewal_test.go:267-403`. `TestInterruptedRenewalAfterPredecessorRevocation` 在 B 接收失败后撤销过期前驱, 分别用自动维护, IC 重签, C0 重签恢复并重复执行. B 和 C 恢复就绪, 指针指向后继, 两条登记内容不变, 询价成功. 另测撤销末项不会产生后继. |
| 8.4 旧临时实例与默认演示同名 | `workspace/root.go:108-159`, `workspace/service.go:24-98`, `workspace/reset.go:28-59,84-114`. 两份记录共同确认临时属性与分配, 重置时保留该临时目录及匹配的服务. | `lifecycle/process_test.go:215-299` 的 `TestResetVerifiesLegacyServiceIdentity/temporary` 验证旧进程和两份记录保留, 当前演示被清理. 记录冲突和进程分配不符时均报告 PID. `workspace/root_test.go:23-79` 与 `workspace/reset_test.go:136-163` 对照已核实临时目录和未知旧目录中的前台锁. |
| 8.5 共享锁路径被实验输出占用 | `workspace/locks.go:13-17`, `workspace/root.go:60-71`, `lifecycle/manager.go:77-78,118,322`, `exp/run.go:71-80,151-177`. 申请锁和校验输出使用同一组共享锁名. | `exp/report_test.go:520-563` 的 `TestExperimentOutputPreservesWorkspaceLocks` 逐一核对五把锁的直接路径, 子目录及父目录链接. 全部拒绝且没有遗留目录, 同前缀相邻路径可用, 随后五把锁均可取得. |

可在仓库根目录重跑本轮定向回归. 本次连续运行 3 次均通过.

```sh
go test -count=3 -run '^Test(UpCannotHideRunningDemoAfterDirectoryLoss|DemoReservationIgnoresLegacyAndForeignServices|RestoredWalletCannotPinStaleGrant|InterruptedRenewalAfterPredecessorRevocation|ResetVerifiesLegacyServiceIdentity|DemoPathsAndLegacyEvidence|ExperimentOutputPreservesWorkspaceLocks)$' ./internal/workspace ./internal/lifecycle ./internal/procurement ./internal/exp
```

## 运行目录, 身份就绪与进程识别回归

下表对应[任务 7.1 至 7.5](tasks.md). 路径相对于 `internal/`. 相关用例已随全量测试重跑.

| 项目 | 实现 | 回归证据 |
| --- | --- | --- |
| 7.1 启动前拒绝钱包目录外链 | `lifecycle/manager.go:337-345,400-402`, `lifecycle/app.go:118-134,537-564`. 在实例锁内共用目录检查, 再打开钱包. | `lifecycle/recovery_test.go:408-437`. `up`, 前台 A 域和托管启动均指出链接路径, 外部目录保持为空. |
| 7.2 本域身份缺失或不符 | `procurement/scene.go:214-253`, `procurement/rotation.go:35-68`, `procurement/peers.go:531-574,697-722,779-804`. 复用已读取的登记核对本域密钥, 已提交的候选密钥可供检查, 健康检查不执行钱包切换. | `procurement/integration_test.go:369-395`, `procurement/recovery_test.go:365-416`, `procurement/rotation_test.go:17-49`. B1 身份丢失, 旧版本或私钥错配时均返回 503. 恢复后返回 200 且可创建三跳委托. IA 和 A1 换钥提交后探测不改写钱包, 显式重签可完成. |
| 7.3 过期前驱被撤销 | `procurement/scene.go:599-648,815-839`, `procurement/peers.go:579-622,779-821`. 按到期时间查找已登记后继, 已撤销且没有后继时停止, 不补签. | `procurement/renewal_test.go:267-335`. 连续两次续签 C0, 每次撤销前驱前后, B 缺少当前出示均返回 503. 恢复后返回 200, 新路径询价成功. 末项撤销后自动维护不会续签, 显式重签也被拒绝. |
| 7.4 临时实例名为 `serve` | `workspace/service.go:39-126`, `lifecycle/inventory.go:130-177`. 用完整的 `serve --name <实例名>` 定位命令, 继续核实工作区, 分配和可执行路径. | `lifecycle/recovery_test.go:630-663`. 对照 `detached` 和 `serve`, 路径包含空格及 `serve`. 目录丢失时报告准确 PID 且进程存活, 还原后先等服务退出再停底座. |
| 7.5 实验输出避开演示管理锁 | `workspace/root.go:51-71`, `workspace/locks.go:19-21,101-121`, `lifecycle/manager.go:74-78`, `exp/run.go:71-81,128-177`. 工作区提供新旧目录与演示锁的路径, 创建批次前检查输入和解析后的路径. | `exp/report_test.go:520-604`. 三个锁尚未创建时, 直接路径, 子路径及经过父目录链接的路径均被拒绝并提示独立输出位置, 同前缀的相邻目录可用. |

## 已有回归复查

以下是[任务 6.1 至 6.5](tasks.md)已有的回归用例, 本轮随全量测试重跑. 除特别标明外, 文件均位于 `internal/lifecycle/`.

| 项目 | 修复与实现依据 | 回归结果 |
| --- | --- | --- |
| 1. 旧预留标记 | `manager.go:267-307,406-410,463-474`, `inventory.go:130-176,198-242`. 首次部署例外需排除本地部署痕迹, 同分配托管进程和 Docker 资源. 盘点失败时保留现场. | `recovery_test.go:118-204,343-364,522-543`. 已有卷时不生成替代根或 T 钱包. 单独保留容器, 网络, 卷或部署后的材料时拒绝回收. 空预留可停机, 同名异分配不受影响. 根记录已发布而标记尚未清除时, 重试保留原根. |
| 2. 默认演示分配冲突 | `manager.go:348-369,403-447`. 冷启动与复用健康服务先检查原 `network.env`, 不用当前元数据覆盖原证据. | `recovery_test.go:723-799`, `manager_test.go:397-487`. 修改创建时间一分钟后拒绝冷启动并提示重置代价, 原配置和 T 的密钥材料不变. 缺少部署文件时不补写, 就绪服务分配冲突时不打开浏览器. |
| 3. 前台分域启动 | `app.go:92-104,118-133,537-583`. 在实例锁内重读分配并核对部署, 取得共享锁后才释放实例锁. 托管进程沿用父进程持有的实例锁. | `recovery_test.go:439-520`. 配置缺失, 配置不符和同分配持久卷均阻止 B 域启动. 未创建 B 钱包或前台锁文件, 原 PID 文件和容器状态未变. |
| 4. B1 错指旧凭证 | `internal/procurement/scene.go:599-648,738-776`, `internal/procurement/peers.go:444-465,579-622,779-821`. 按凭证 ID 读取登记后核对持有者和签发者的 DID 与密钥版本. | `internal/procurement/integration_test.go:397-459,1072-1099`. 换钥重签后错指有效期内的旧凭证, 健康检查返回 503, 受控选择接口返回 422 和 `KEY_VERSION_STALE`. 恢复正确指针后返回 200 且可创建三跳委托. 签发者待重签的管理入口仍可用. |
| 5. 容错演练中的并发停机 | `app.go:136-164`, `inventory.go:150-177`. 实例锁覆盖演练恢复阶段. | `fault_test.go:14-78`. 排序节点暂停时并发调用 `Down`, 用 `synctest.Wait` 确认其等待. 模拟 Compose 记录严格依次为暂停排序节点, 恢复排序节点, 全部停机. 无后续启动. |

## 需求与场景依据

### [默认演示与临时验证](specs/multi-instance-demo-cli/spec.md)

下表中未带目录的 Go 文件位于 `internal/lifecycle/`.

| 增量需求 | 场景数 | 实现和核验依据 |
| --- | ---: | --- |
| 幂等一键引导与状态检视 | 7 | `manager.go:348-484`, `process.go:20-37`, `cmd/grad/main.go:286-301`. `manager_test.go:397-488` 覆盖重复启动, 手动入口, 浏览器失败和分配变更. `cmd/grad/main_test.go:188-220,260-294` 核对摘要和 B2 配置. |
| 托管实例盘点与按标签彻底清理 | 3 | `inventory.go:54-109,180-242`, `internal/workspace/locks.go:56-91,173-212`. `manager_test.go:510-584`, `internal/workspace/reset_test.go:26-54`, `cmd/grad/main_test.go:345-370` 覆盖定向清理, 等待时重建及旧命令拒绝. |
| 受控 HTTP 引导与节点就绪 | 8 | `internal/procurement/peers.go:424-506,531-622,755-843`, `internal/procurement/integration_test.go:284-559`, `internal/procurement/recovery_test.go:418-478`, `internal/procurement/renewal_test.go:267-403`, `internal/exp/demo_test.go:40-56`. 覆盖空任务, 本域密钥缺失, 跨域出示与续签, 错指旧凭证, 身份回退, 续签补交和按需采购. |
| 分域进程生命周期守卫 | 2 | `app.go:118-133,537-583`, `internal/workspace/locks.go:116-161`, `recovery_test.go:408-437`, `manager_test.go:261-293`, `internal/workspace/reset_test.go:136-163`. 拒绝钱包外链, 前台进程阻止停机, 销毁和重置. |
| 容错演练与实例管理互斥 | 2 | `app.go:136-164`, `inventory.go:150-177`, `internal/exp/demo.go:111-242`. `fault_test.go:14-78` 覆盖并发停机顺序, `internal/exp/demo_test.go:88-104` 核对探针只写账本. |
| 链码产物一致性 | 1 | `deploy.go:60-90`, `manager_test.go:294-332`, `recovery_test.go:723-799`. 拒绝不同字节, 缺少副本及执行权限丢失. |
| 定向销毁与可重复构建 | 2 | `cmd/grad/main.go:99-109`, `mise.toml:7-12`, `manager.go:267-307`, `recovery_test.go:165-204,439-543`. 拒绝无目标, 默认演示及归属冲突. 临时实例的前台启动也核对原部署. |
| 实例分配丢失与复用保护 | 3 | `inventory.go:111-148`, `app.go:80-104,400-413`, `manager_test.go:712-780`, `tokens_test.go:15-83`, `internal/workspace/reset_test.go:69-134`. 核对缺失元数据, 同端口重建及损坏演示的显式重置. |
| 核对底座和首次部署状态 | 6 | `manager.go:267-307,406-505`, `app.go:188-287`, `infra/fabric/network.sh:69-82`, `recovery_test.go:22-341,723-799`. 检查排序节点, 分配冲突, 预留证据, 原根, 钱包密钥和身份目录发布. |
| 演示运行资源随实例隔离 | 3 | `app.go:587-612,686-744`, `console_test.go:52-225`, `manager_test.go:181-218`. 两工作区的模拟模型请求独立取消, 临时实例不启用控制台. 另验证实验期间重置. |
| 命令结果与实例证据 | 6 | `internal/workspace/run.go:15-57`, `inventory.go:54-177`, `process.go:113-201`, `deploy.go:170-200`. `recovery_test.go:343-406,545-721`, `deploy_test.go:32-85`, `process_test.go:19-106` 覆盖查询失败, 服务退出, 分配丢失, 无目录停机, 重启前的残留检查和实例名 `serve`. |
| 单一持久演示与临时验证隔离 | 4 | `manager.go:114-211,348-397`, `app.go:439-512`, `manager_test.go:24-75,939-971`, `tokens_test.go:120`, `cmd/grad/main_test.go:345-370`. 核对单一持久名称, 端口避让和凭据范围. |
| 默认演示的完整清理与复查 | 7 | `internal/workspace/reset.go:15-114`, `internal/workspace/service.go:39-126,155-219`, `internal/workspace/docker.go:34-62,95-125`. `process_test.go:215-341`, `manager_test.go:913-937`, `internal/workspace/root_test.go:23-110`, `internal/workspace/reset_test.go:69-163` 覆盖丢失 PID, 旧持久与同名临时服务, 路径冲突, 孤立卷, 删除失败和复查. |

### 其他三份增量

| 需求 | 场景数 | 实现和核验依据 |
| --- | ---: | --- |
| [实例绑定持久化与零私钥导出](specs/permissioned-ledger/spec.md) | 3 | `infra/fabric/compose.yaml:1-9,128-166`, `internal/workspace/root.go:43-95`, `internal/lifecycle/inventory.go:150-177`, `internal/lifecycle/tokens_test.go:15-83`. 停机重启核对原分配, 另见下文的隔离重建证据. |
| [从仓库根目录一步进入采购演示](specs/project-task-interface/spec.md) | 4 | `mise.toml:18-30`, `internal/web/static/app.js:13-30,135-152,875-894`, `internal/web/demo.test.mjs:119-156,885,1805-1859`, `internal/lifecycle/recovery_test.go:723-799`. 覆盖空页面, 无模型预设, 独立实验和启动失败提示. |
| [默认演示可独立重置](specs/project-task-interface/spec.md) | 5 | `cmd/grad-clean/main.go:15-40`, `internal/workspace/reset.go:15-114`, `internal/workspace/reset_test.go:69-134`, `internal/protocol/architecture_test.go:17-114`. 覆盖无构建产物, 重复清理, 失败重试和复查. |
| [论文实验独立准备采购任务](specs/reproducible-procurement-experiments/spec.md) | 3 | `internal/exp/run.go:64-125`, `internal/exp/functional.go:33-64`, `internal/exp/functional_test.go:175-251`. Exp-2 至 Exp-4 分别在 `internal/exp/security.go:37-41`, `internal/exp/dynamic.go:48,116`, `internal/exp/performance.go:98-103,240-266,322-324` 准备路径, 性能计时排除准备工作. |
| [实验输出避开演示重置范围](specs/reproducible-procurement-experiments/spec.md) | 4 | `internal/exp/run.go:71-80,128-177`, `internal/exp/report_test.go:496-660`. 检查绝对路径, 相对路径, 已有父目录链接, 三个演示锁和两个共享锁, 保留现场及报告跨重置不变. |

### 已移除的需求

按[主规范](../../specs/multi-instance-demo-cli/spec.md)的同名正文和场景逐项核对.

- **命名多实例自包含隔离与自动端口分配**. 基线第 9-27 行的第二个持久演示已被拒绝, 见 `internal/lifecycle/manager.go:348-364`, `internal/lifecycle/app.go:565-571` 和 `cmd/grad/main_test.go:345-370`. 临时实例端口隔离和最小凭据保留在新增需求中.
- **引导到期可恢复**. 基线第 115-122 行要求补建过期示范路径. 现有引导只维护身份与凭证, 见 `internal/procurement/peers.go:625-632,824-843` 和 `internal/procurement/integration_test.go:1218-1251`.
- **未完成引导的路径恢复**. 基线第 263-269 行要求按过期绑定派生新任务. `internal/procurement/scene.go:416-498` 的引导不创建任务, `internal/procurement/recovery_test.go:119-139` 验证中断的委托不被补签.

## 本次执行结果

- **规范与构建**. `openspec status` 确认四类制品全部就绪, `openspec instructions apply` 返回 `all_done`. `openspec validate simplify-demo-reset --strict` 通过, `openspec validate --all --strict` 通过 10/10 项. `mise tasks` 列出 5 个公开任务. 隔离副本中 `mise run build` 构建主程序和链码, `grad --help` 无旧批量清理入口.
- **离线回归**. `GOFLAGS=-count=1 mise run test` 和架构守卫通过. `node --test internal/web/demo.test.mjs` 通过 94/94 项. `go vet ./...`, `go mod tidy -diff`, `gofmt -l cmd internal` 和 `git diff --check` 通过. 沙箱限制了本机端口, 进程表和 Go 缓存访问, 相应检查已获准在沙箱外运行.
- **竞态检测**. 使用本机 SDK 和 `CGO_ENABLED=1` 执行 `go test -race -count=1`, `workspace`, `lifecycle`, `procurement`, `exp`, `web` 五个包全部通过.
- **锁路径与独立重置**. 空工作区内, 实际 CLI 拒绝五个锁路径及其各自的 `reports` 子路径, 共 10 例. 均提示 `--out .local/experiments`, 未创建锁目录项和实例. 另在无构建产物的隔离副本中让应用和链码源码均有语法错误, 模拟 Docker 和进程盘点. 两次 `mise run clean` 均成功, 未生成 `build/`, 临时实例及实验报告的标记文件均保留.
- **真实 Fabric**. 在隔离副本中以 `grad up --ephemeral --name serve` 启动. `scenario fault` 在两个排序节点停止时区块高度为 27, 恢复提交后为 28, 前后 `inspect` 输出相同. `scenario run` 两种根授权均得到 800 元放行, 1200 元拒绝, 撤权后再次询价为 `ANCESTOR_INACTIVE`. 用原报价下单被拒的证据来自 `internal/procurement/round_test.go:235-243` 和 `internal/web/demo.test.mjs:1832-1842`. `down` 后 HTTP 已停止, 运行容器从 8/8 降至 0/8. 重新启动后 `inspect` 与采购后停机前逐字节一致.
- **实验隔离**. `mise run exp -- --suite all --samples 2 --revocation-rounds 1 --keep-instance --out verify-exp` 完成. 四组汇总行数为 4, 36, 11, 20. Exp-4 标记为 `smoke`, 仅验证流程. 批次完成后保留实验实例, 重置同一隔离副本内的损坏演示. 前后实验运行容器均为 8/8, `inspect` 输出和两把共享锁的文件标识不变. 8 份 CSV 和 `summary.json` 的 SHA-256 校验全部通过. 两个临时实例均已回收, 隔离副本最终 `grad ps` 为空.

## 证据范围

- 既有核验记录还覆盖了实验启动期间重置演示, 同端口重建, 容错恢复期间并发停机, 以及移走 `network.env` 后拒绝复用和销毁. 同端口重建使用模拟 Docker 与本地 SQLite, 已核对分配 ID, 根公钥和操作会话改变, 旧客户端无法读取新会话且原 C 域测试数据清除. 之前在隔离 Fabric 上验证了并发停机等待恢复, 缺少部署配置时元数据, 根记录和四域数据库校验值均不变. 本轮重跑了相关离线测试.
- 真实 Fabric 仅使用本次创建的临时实例. 未操作用户的默认演示或历史实例, 未在真实持久实例逐一重跑[任务 4.2 和 4.3](tasks.md)的故障及浏览器流程. 身份缺失, 换钥和续签采用离线测试网络与可控时钟. 页面和模型交互使用自动化测试与模拟服务, 未打开交互式浏览器或调用外部模型.

</details>
