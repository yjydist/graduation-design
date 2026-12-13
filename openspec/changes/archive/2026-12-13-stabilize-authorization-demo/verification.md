# stabilize-authorization-demo 核验报告

**两项警告已修复, 两项建议已落实. 0 项阻断, 0 项警告, 0 项待处理建议. 可以归档.**

| 维度 | 核验结果 |
| --- | --- |
| 完整性 | [任务清单](tasks.md) 8/8 已完成. 6 份增量规格含 5 项新增和 1 项修改需求. 无删除或重命名. |
| 正确性 | 6/6 项需求符合规格, 8/8 个明列场景均有验证证据. 另有签发方换钥, 普通验签失败和页面静置到期的常驻回归. |
| 一致性 | 已核对[设计](design.md)的 4 项决策. 改派先确认登记状态再判断终态. 依赖边界, 单域装配和代码风格检查通过. |

## 警告修复与复核

### 1. 换钥后终止未登记的旧改派

- 修复前, 在 `ReplaceGrant` 提交前中断并轮换 A1 密钥, 链码在重试验签时返回 `UNAUTHORIZED`, 控制台持续复用原操作 ID. 轮换目标主体 B2 时, 链码返回的 `KEY_VERSION_STALE` 已能触发改派终态.
- `internal/procurement/delegation.go:334-353,398-409` 先确认委托未登记. 若验签拒绝指向签发者, 再核对委托绑定的凭证主体版本与链上当前密钥版本. 确认换钥后返回 `STATE_CONFLICT`, `failedObject` 为操作 ID. 普通验签失败保留原错误, 提交未知时仍可复用操作 ID.
- `internal/procurement/recovery_test.go:259-336` 分别验证 A1 和 B2 换钥后的两次重试, 检查操作 ID, 错误码和委托未登记. 另用无关密钥生成错误签名, 验证未换钥时仍返回 `UNAUTHORIZED`.
- 隔离 Fabric 实例 `verify-427971317272` 使用临时 Go overlay 在 A 域签名后, 提交前注入中断. 经运行中的域服务换钥, 重签并重试. B2 和 A1 各两次均返回原操作 ID 和 `STATE_CONFLICT`, 逐次查询账本均未找到旧改派. B2 换钥后用新操作 ID 成功改派. 两种根授权的新任务均通过采购及祖先撤销演练. 已按名称清理该实例, 确认实例目录和托管实例列表均无残留.

### 2. 静置页面自动更新到期提示和改派入口

- 修复前, 静置页面跨过任务期限后仍显示原到期时间, 改派按钮保持可用. `internal/web/static/app.js:212-223,570-579,624-629` 复用每秒更新报价的计时器, 分别检查委托树所选任务和当前演练任务. 仅在对应任务跨过到期点时重绘控件. 切换任务立即更新委托树, 已打开的改派弹窗在提交前再次检查期限.
- `internal/web/demo.test.mjs:172-210` 用模拟时钟验证首次渲染时已过期, 静置到期, 切换所选任务和演练任务独立到期. 已过期任务的改派请求未发送.

## 建议落实与复核

- 钱包恢复. 修复前, 0 和 15 字节的盐值返回 `INVALID_SCHEMA`. 修复后, 缺失, 过短和不匹配的盐值均返回 `STATE_CONFLICT`, `failedObject` 为 B1. 临时测试逐字节核对了 0, 1, 8, 15, 16 和 32 字节的原始材料, 确认恢复未改写盐值, 其他读取错误和取消信号原样返回.
- 改派入口. 常驻测试通过模拟 DOM 交替触发演练按钮和委托树表单. 丢失响应和待交付时复用同一操作 ID, 终态冲突后使用新 ID. 在临时副本中分别断开两个入口的事件绑定, 新测试均能识别回归.

## 需求与场景

| 增量规格 | 实现位置 | 场景证据 |
| --- | --- | --- |
| [钱包恢复和关联终态](specs/agent-tool-runtime/spec.md) | `internal/procurement/scene.go:186-227,804-844`, `internal/store/store.go:118-130` | 2/2. `internal/procurement/integration_test.go:998-1022` 覆盖空盐, 短盐, 不匹配和缺失. `internal/procurement/recovery_test.go:244-257` 覆盖撤销后复用. 临时测试另验证待审批续办, 重复成功和到期当秒拒绝, 未续建关联. |
| [可扩展的根授权规则](specs/authorization-registry/spec.md) | `internal/protocol/records.go:148-184`, `internal/chaincode/registry.go:257-271`, `internal/chaincode/grant.go:5-33`, `internal/protocol/snapshot.go:111-122`, `internal/procurement/delegation.go:134-142` | 1/1. `internal/protocol/evidence_test.go:146-165` 验证规则与许可. 临时测试将许可集改成仅含未知模式, 登记拒绝未知及未许可模式, 原路径核验失败. |
| [统一改派与重试](specs/embedded-demo-console/spec.md) | `internal/web/static/app.js:510-530,624-629,893-924`, `internal/procurement/delegation.go:334-434` | 2/2. `internal/web/demo.test.mjs:100-170` 覆盖跨入口重试, 新旧报价的买家和叶委托, 反向改派及无关任务隔离. 目标主体和签发方换钥的回归见上文. |
| [定向销毁与可重复构建](specs/multi-instance-demo-cli/spec.md) | `cmd/grad/main.go:75-85`, `mise.toml:7-12`, `internal/lifecycle/deploy.go:62-72` | 1/1. `cmd/grad/main_test.go:21-34` 覆盖缺名与空名. 构建前后链码 SHA-256 一致, 无 VCS 版本戳, 临时实例副本与构建产物逐字节相同. |
| [SmartBFT 容错与恢复](specs/permissioned-ledger/spec.md) | `internal/exp/demo.go:82-164`, `internal/fabric/client.go:107-123` | 1/1. 真链执行 `scenario fault`. 停止 orderer-d 后成功确认 `RegisterTask`, 再停 orderer-c 时高度保持 37, 恢复后新任务确认且高度升至 38. |
| [模型实验输入与证据](specs/reproducible-procurement-experiments/spec.md) | `internal/exp/run.go:49-81`, `internal/exp/functional.go:19-50`, [正式证据索引](../../../../experiments/README.md#正式证据索引) | 1/1. `cmd/grad/main_test.go:21-34` 验证仅有模型名, 仅有端点及套件不适用均被拒绝. 参数检查先于创建输出目录和启动 Fabric. 已核对两类客户端标记及批次摘要. |

## 执行与证据范围

- `openspec validate --all --strict` 共 10 项通过. `mise run build`, `mise run test`, `go test -count=1 ./...`, `go vet ./...`, 指定本机 macOS SDK 并启用 CGO 的 `go test -race -count=1 ./...` 和 `node --test internal/web/*.test.mjs` 的 5 项测试均通过. 两项建议的复核使用离线测试, 真链记录沿用此前的隔离实例验收.
- `internal/procurement/peers.go:412-429` 通过 `internal/store/store.go:178-188` 按 ID 读取引导任务. `internal/lifecycle/app.go:602-624,737-785` 按域监听, 仅持久化 C 域额外启动控制台. 未增加依赖或实验套件.
- 首轮核验的隔离实例 `verify-69476a597969` 还完成双模式采购. 800 元订单均放行, 1200 元订单均因超限被拒, 撤销祖先后均返回 `ANCESTOR_INACTIVE`. 改派成功后停机再启动, 相同操作 ID 返回相同委托 ID. 已按名称销毁本次实例, 确认实例目录和托管实例列表均无残留.
- 正式批次沿用本机证据. 两个批次, 源码补丁和三角色记录共 4 项 SHA-256 均匹配索引. 确定性与模型 Exp-1 各 4 例, Exp-2 共 36 例, Exp-3 共 10 步和 10 轮撤销均与记录一致. 由 Exp-4 的 160 条样本复算 32 行统计, 在 CSV 精度内与汇总一致. [论文第 5 章](../../../../paper/thesis.md#第-5-章-原型系统实现与实验评估)两张表与产物一致.
- 本次未重跑整套正式实验或调用真实模型. 三角色核对限于 5 次受控工具调用的脱敏回执. 深度实验仅有分组汇总, 未独立复算逐次耗时. 控制台交互使用模拟 DOM, 未进行浏览器实机验收.

## 归档前独立复核

6 份增量规格的需求和场景正文均与主规格一致. 8 项任务, 6 项需求, 8 个场景和 4 项设计决策均已核对. 未发现新的阻断项, 警告或建议.

- 重新执行 OpenSpec 严格校验, 构建, Go 离线测试, 无缓存测试, 竞态检测, `go vet` 和 5 项控制台测试, 均通过. 链码重建前后的 SHA-256 一致, 构建信息不含 Git 版本戳, 部署副本与构建产物逐字节相同.
- 在临时实例 `verify-6d6b7a6b4e49` 复跑双模式采购, 两种模式均放行 800 元订单, 拒绝 1200 元订单, 撤销祖先后拒绝访问. 停止 `orderer-d` 后 `RegisterTask` 仍确认成功, 再停 `orderer-c` 时区块高度保持 47, 恢复后确认新任务并升至 48. B1 改派给 B2 后重试返回相同委托 ID. 反向改派后重启实例, 重试仍返回反向改派的原委托 ID. 已定向销毁该实例, 确认实例目录, 托管列表和 Docker 容器, 卷, 网络均无该实例残留.
- 用临时 Go overlay 和模拟账本验证了未知及未许可模式拒绝登记, 两种既有路径在许可撤回后均拒绝核验. 待审批关联可以续办, 生效后重试与到期当秒重试均不改写记录. A1 或 B2 换钥后, 在重签凭证前重试未登记的旧改派也返回原操作 ID 和 `STATE_CONFLICT`.
- 模拟 `ReplaceGrant` 已提交, 回执丢失且首次回查不可用. 首次调用返回 `STATE_UNAVAILABLE`, 恢复读取后以原操作 ID 连续重试两次均返回同一已提交委托 ID, B2 可正常询价. 对应实现见 `internal/procurement/delegation.go:398-433`.
- 复核本机正式证据索引的 4 项摘要, 5 次受控模型调用回执和两类 Exp-1 客户端标记. 从原始记录复算 10 轮撤销和 160 条订单样本的统计量, 与汇总及论文表格一致. 深度实验只核对 4 组汇总. 本轮未重新采样正式批次或调用真实模型, 控制台使用模拟 DOM.
