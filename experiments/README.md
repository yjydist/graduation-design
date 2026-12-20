# 论文实验

`grad exp` 为每次运行启动隔离的临时 Fabric 实例并在结束时销毁. `--keep-instance` 用于保留现场, 核验完成后仅对本次分配执行 `grad destroy --name <临时实例>`. `mise run clean` 只重置默认演示, 保留实验实例和独立报告.

`--out` 默认为 `.local/experiments`, 相对路径以仓库根为基准. 每次运行在输出根目录下创建独立的 `run-*` 子目录并打印产物路径. 创建批次和实例前会检查实际输出位置. 如果 `link` 指向 `archive/data`, 则 `link/../reports` 指向 `archive/reports`.

请使用独立输出目录. 命令拒绝 `.local/demo/<工作区标识>/`, 旧目录 `.local/instances/demo/`, 回收暂存区 `.local/instances/.demo-reset-<工作区标识>/` 和 `.local/locks/` 下的 `instance-demo`, `foreground-demo`, `tokens-demo`, `allocation`, `fabric-tools`. 这些位置的子路径和锁名的大小写别名也不可用. 最后两项是实例分配和 Fabric 工具安装共用的锁, 即使还没有启动过实例也要保留其文件路径.

Linux 需要能读取 `/proc/self/mountinfo` 来排除绑定挂载的演示子目录. 演示父目录损坏, 缺少搜索权限或链接循环时, 仍可使用独立的默认输出目录.

```sh
mise run exp -- --suite all --out .local/exp-verify
mise run exp -- --suite Exp-4 --out .local/exp4
```

`--revocation-rounds` 控制 Exp-3 的撤销轮次, 默认 10. `--samples` 控制 Exp-4 每个配置和结果组合以及每个跳数的预热后样本数, 默认 20. 两个参数均接受正整数. Exp-4 至少 20 个有效样本时标为 `paper`. 低于该下限时, `summary.json` 的 Exp-4 条目和 Exp-4 CSV 均标为 `smoke`, 供快速冒烟验证.

```sh
mise run exp -- --suite all --revocation-rounds 1 --samples 2 --out .local/exp-smoke
```

| 实验 | 机制 | 主要输出 |
| --- | --- | --- |
| Exp-1 | 为两种根授权分别创建 B1 的三跳路径, 单笔限额 1000 元. 确定性或受控模型客户端均核对 800 元订单回执及钱包, 决策和回执的请求摘要. 1200 元下单须因 `AMOUNT_LIMIT_EXCEEDED` 被拒, 并从 C 的订单历史确认该任务和报价没有成交. | `functional.csv`. |
| Exp-2 | SG1-SG6 回归, 覆盖双模式根授权, 自定义 SD-JWT 披露约束, 同一任务下 B1 无签发权且 A1 可以签发, 风险, 报价过期和超额拒单的业务原因, 放行和拒绝审计. | `security.csv`. |
| Exp-3 | 暂停/恢复, B1 到 B2 改派, 风险切换. 从客户端发起撤销请求起测量提交确认, 原生事件到达和下一次访问拒绝. | `dynamic.csv`, `revocation.csv`, `revocation_summary.csv`. |
| Exp-4 | C0, B0, B1, B2 使用磁盘 WAL SQLite 对照相同采购输入. 预热和采样均核对报价金额, 成交回执和超额拒绝原因, 报价过期等其他拒绝导致实验失败. 计时外从各配置的订单库核对 P2 无成交. `comparison.csv` 分开统计 `ALLOW` 和 `POLICY_DENIED`, 事务计时包含 SQLite 提交. 1/2/4/8 跳固定使用无缓存的合约快照, 在预热和采样时均核对 B1 的单件 P1 报价及任务, 同时报出实际核验的身份数和域认证数. | `comparison.csv`, `depth.csv`, `performance_samples.csv`. |

所有套件生成 `summary.json`. [实验计划](实验计划.md)说明配对输入, 统计和数据边界.

## 任务书需求与实验用例

| 需求 | 验证 |
| --- | --- |
| R1 跨域交互 | Exp-1 的 A 到 B 到 C 采购闭环, Exp-3 的动态调整. |
| R2 身份信任 | Exp-2 的凭证摘要, 资格, 持有者和换钥检查, 以及离线签发者签名和链码双域关联测试. |
| R3 轻量认证 | Exp-2 的请求绑定, Exp-4 的逐键, 合约聚合与缓存对照. |
| R4 细粒度委托 | Exp-2 的权限扩张和任务拼接, Exp-3 的风险, 撤销与改派. |
| R5 原型验证 | Exp-1 至 Exp-4 的原始 CSV, 汇总及实例隔离. |

### 运行受控模型实验

Exp-1 默认通过 `Scene.Quote` 和 `Scene.Order` 执行, 只在同时提供以下两个参数时改用兼容 Chat Completions 的模型. 需要认证时在环境中设置 `OPENAI_API_KEY`. 此处使用完整请求地址. 两个参数仅适用于 `Exp-1` 或 `all` 中的功能实验.

```sh
mise run exp -- --suite Exp-1 --out .local/exp-model \
  --openai-endpoint 'https://example.invalid/v1/chat/completions' --model '<模型名>'
```

控制台允许 B1 按目标选品或停止. 受控实验固定商品, 只允许依次调用询价和下单, 校验调用 ID, 回执与超额拒因. 中途停止或模型故障会导致实验失败. 功能实验不衡量模型的选品成功率. 只有包含 Exp-2 或 Exp-3 的套件启用第二买家 B2. Exp-4 表中的 B2 指缓存配置.

## 正式证据索引

以下数据保存在本机 `.local/exp-b1-R5Kenw/`, 不随 Git 分发. 运行环境为 Apple M4 Pro, 48 GiB 内存, macOS 27.2.1, Go 1.27.5, Docker Engine 29.10.1 与 Fabric 3.1.5. 采样代码以 `e9d96c1c20f589f16284ca8d2a2808de6d5f45ba` 为基线, `source.patch` 包含 `cmd`, `internal`, `go.mod`, `go.sum` 和 `mise.toml` 的差异. 采样补丁不含后续的未知 CLI 子命令处理, 页面取消与启动控制, 回执校验, Exp-1 确定性客户端的三方摘要核对, 以及补充测试和注释.

该批次的订单表保存请求摘要, 原始回执缺少该字段, 由网关在返回时从决策补入. `functional.csv` 未保存请求摘要, 无法据此追溯验证三方摘要. 当前代码在事务内写入原始回执摘要, 网关返回前核对原值. 这两步都在 Exp-4 的下单总计时范围内, 下列性能数据只反映采样时的实现. 该批次也未执行后来加入的 Exp-1 和 Exp-4 的 P2 拒绝后独立查账.

| 文件或批次 | 输入与复核结果 | SHA-256 |
| --- | --- | --- |
| `source.patch` | 运行代码与依赖 | `88f64bbba186230e4a3a7f37b689023d1eabcf75781f00d49de3c0d98f99d0bf` |
| `paper/run-682151293` | `--suite all`, 未配置模型. 双模式功能 4 例, 安全 36 例, 动态 10 步, 撤销 10 轮, 订单样本 160 条, 深度汇总 4 组 | `2fcca8bcd8d3f1de6f4276e5afc40fa0e9c9009ec34a6244957bddee97b6838a` |
| `run-623190654` | 单独运行 `--suite Exp-1`, 本机 Qwen3.8-27B-Q8_0, 关闭思考, 温度 0, 种子 7. 两种根模式下各完成 P1 成交及 P2 超额拒绝 | `81bf2d6eb3de88e44bf323a0a7125d9870a8c1d0b47f8b81ad3ac0324d3e3e67` |
| `run-280372054/failure.txt` | 首次受控模型实验在采购方权威模式下的 P2 报价过期, 实验失败, 未生成完整批次. 保留脱敏错误, 不计为超额拒绝 | `a21064d26d8362279c64cd80d5c5669b70da81b6dece0b46c3c485562d3d8150` |
| `autonomous.json` | 独立控制台演示, 同一选品目标在 1000 元和 1300 元授权下分别成交 P1 和 P2. 限购 8K 时只查询目录 | `6818a7e2f880f1e72e581fc34baaa86ffeabcef8b5e2010334e6018478966f72` |
| `unavailable.json` | 停止本机模型服务后再次发起采购, 运行失败, 无函数调用, 无 C 域订单 | `11ffe7e0bc3e4525a88dd184e78d91ca58c4adad6209c4d8c8fe12fb820cbf89` |

Exp-2 的 `delegate-cross-role` 返回 `UNAUTHORIZED`, 全组意外订单数为 0. Exp-3 从发起撤销至确认, 观测事件及后续拒绝的 P95 分别为 187.195 ms, 186.949 ms 和 190.415 ms. 观测事件后漏放 0 轮. Exp-4 每种配置各 20 次放行和 20 次拒绝, 1/2/4/8 跳各 20 次有效询价.

单文件直接计算 SHA-256. 在每个成功批次内运行 `LC_ALL=C shasum -a 256 *.csv summary.json | shasum -a 256` 计算批次摘要. 已从 `performance_samples.csv` 按配置, 结果和阶段复算 32 行均值与分位数, 从 `revocation.csv` 复算 4 行撤销统计. 深度文件只有汇总, 可核对分组, 样本数与结果, 无法独立复算分位数.

## 历史证据索引

以下批次使用旧的 MCP 接入和角色划分. 仅供复查旧实验来源, 不用于当前单智能体的功能或性能结论.

原始文件保存在本机 `.local/exp-stabilize-authorization/`, 不随 Git 分发. 运行环境为 Apple M4 Pro, 48 GiB 内存, macOS 27.2.1, Go 1.27.5, Docker Engine 29.10.1 与 Fabric 3.1.5. 运行源码为基线 `a816dd1497940b339b1a5dfa2bc20d241241b083` 加同目录 `source.patch`. 该补丁记录实测时的 `cmd`, `internal` 和 `mise.toml` 变更. 采样后补充的控制台到期提示, 静置到期更新和签发方换钥后的改派重试修复不在该补丁内.

| 文件或批次 | 参数与复核结果 | SHA-256 |
| --- | --- | --- |
| `source.patch` | 实测工作树相对基线的代码差异 | `557c569af6e028ad580d7d77598844aefb9232cf253f780d1cc4fe8391907f2a` |
| `run-2018388530` | `--suite all --samples 20 --revocation-rounds 10`. Exp-1 确定性 4 例, Exp-2 安全 36 例, Exp-3 动态 10 步与撤销 10 轮, Exp-4 正式订单样本 160 条及 4 组深度汇总 | `03f5b87935c4ddd0c8a4a55e3341bd281b16196c5da253be446d1953c85a74f8` |
| `run-2727941609` | `--suite Exp-1 --keep-instance`, 本机 OpenAI 兼容端点, 模型 `Qwen3.8-27B-Q8_0`. 两种模式各完成 P1 和 P2 验证, 共 4 例 | `10f66cb82dc8b8440501fca1c104a36c44aa48634639994393b2f030fac528ee` |
| `verify-777049593056-roles.json` | 同一模型实例, 分别绑定 A1, B1, B2 的 MCP 工具和令牌. 5 次工具调用符合预期 | `5620abb389157539dcb96a6cdcd345d08e0e6555bfd0eb67d097e3d07a7421bc` |
