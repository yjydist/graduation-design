# 论文实验

`grad exp` 为每次运行启动隔离的临时 Fabric 实例并在结束时销毁. `--keep-instance` 用于保留现场, 确认核验完成后仅对本次分配执行 `grad destroy --name <instance>`. 批量清理也会删除保留的临时现场. 输出根目录以仓库根为基准. 每次运行在其下创建独立的 `run-*` 子目录, 命令会打印产物路径.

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
| Exp-1 | 标准 MCP 客户端, 双模式核对 800 元订单回执和 1200 元订单的 `AMOUNT_LIMIT_EXCEEDED` 拒绝原因. | `functional.csv`. |
| Exp-2 | SG1-SG6 回归, 覆盖双模式根授权, 自定义 SD-JWT 披露约束, MCP 跨角色拒绝, 风险, 报价过期和超额拒单的业务原因, 放行和拒绝审计. | `security.csv`. |
| Exp-3 | 暂停/恢复, B1 到 B2 改派, 风险切换. 从客户端发起撤销请求起测量提交确认, 原生事件到达和下一次访问拒绝. | `dynamic.csv`, `revocation.csv`, `revocation_summary.csv`. |
| Exp-4 | C0, B0, B1, B2 使用磁盘 WAL SQLite 对照相同采购输入. 预热和采样均核对报价金额, 成交回执和超额拒绝原因, 报价过期等其他拒绝导致实验失败. `comparison.csv` 分开统计 `ALLOW` 和 `POLICY_DENIED`, 事务计时包含 SQLite 提交. 1/2/4/8 跳在预热和采样时均核对 B1 的单件 P1 报价及任务, 同时报出实际核验的身份数和域认证数. | `comparison.csv`, `depth.csv`, `performance_samples.csv`. |

所有套件生成 `summary.json`. [实验计划](实验计划.md)说明配对输入, 统计和数据边界.

## 任务书需求与实验用例

| 需求 | 验证 |
| --- | --- |
| R1 跨域交互 | Exp-1 的 A 到 B 到 C 采购闭环, Exp-3 的动态调整. |
| R2 身份信任 | Exp-2 的凭证摘要, 资格, 持有者和换钥检查, 以及离线签发者签名和链码双域关联测试. |
| R3 轻量认证 | Exp-2 的请求绑定, Exp-4 的逐键, 合约聚合与缓存对照. |
| R4 细粒度委托 | Exp-2 的权限扩张和任务拼接, Exp-3 的风险, 撤销与改派. |
| R5 原型验证 | Exp-1 至 Exp-4 的原始 CSV, 汇总及实例隔离. |

Exp-1 默认使用确定性 MCP 客户端. 内置模型客户端仅使用 B1 端点. 端点与模型名必须配对提供, 仅在 `--suite Exp-1` 或 `--suite all` 时使用. 确定性与模型客户端均核对商品, 报价金额, 成交回执和额度拒绝原因. 可传 `--openai-endpoint <chat-completions-url> --model <model>` 用兼容端点采样真实模型工具调用, 每次函数调用须包含 `type=function` 和非空 `id`, 后续消息保留调用类型和 ID, 需要认证时从 `OPENAI_API_KEY` 读取.

## 正式证据索引

原始文件保存在本机 `.local/exp-stabilize-authorization/`, 不随 Git 分发. 运行环境为 Apple M4 Pro, 48 GiB 内存, macOS 27.2.1, Go 1.27.5, Docker Engine 29.10.1 与 Fabric 3.1.5. 运行源码为基线 `a816dd1497940b339b1a5dfa2bc20d241241b083` 加同目录 `source.patch`. 该补丁记录实测时的 `cmd`, `internal` 和 `mise.toml` 变更. 采样后补充的控制台到期提示, 静置到期更新和签发方换钥后的改派重试修复不在该补丁内.

| 文件或批次 | 参数与复核结果 | SHA-256 |
| --- | --- | --- |
| `source.patch` | 实测工作树相对基线的代码差异 | `557c569af6e028ad580d7d77598844aefb9232cf253f780d1cc4fe8391907f2a` |
| `run-2018388530` | `--suite all --samples 20 --revocation-rounds 10`. Exp-1 确定性 4 例, Exp-2 安全 36 例, Exp-3 动态 10 步与撤销 10 轮, Exp-4 正式订单样本 160 条及 4 组深度汇总 | `03f5b87935c4ddd0c8a4a55e3341bd281b16196c5da253be446d1953c85a74f8` |
| `run-2727941609` | `--suite Exp-1 --keep-instance`, 本机 OpenAI 兼容端点, 模型 `Qwen3.8-27B-Q8_0`. 两种模式各完成 P1 和 P2 验证, 共 4 例 | `10f66cb82dc8b8440501fca1c104a36c44aa48634639994393b2f030fac528ee` |
| `verify-777049593056-roles.json` | 同一模型实例, 分别绑定 A1, B1, B2 的 MCP 工具和令牌. 5 次工具调用符合预期 | `5620abb389157539dcb96a6cdcd345d08e0e6555bfd0eb67d097e3d07a7421bc` |

单文件直接计算 SHA-256. 批次摘要在对应 `run-*` 目录内执行 `LC_ALL=C shasum -a 256 *.csv summary.json | shasum -a 256`. 对照组按配置, 结果和阶段从 `performance_samples.csv` 复算 32 行均值, P50 和 P95. 分位数取升序排列后向上取整的秩. 深度实验仅有分组汇总.

[三角色演示](../docs/AGENT.md#三个角色的模型演示) 在模型批次保留的临时实例上完成, 与性能采样分开. 外部客户端逐步给出业务目标, 让模型从对应角色的工具中选择并生成参数, 校验工具和参数后才转发. 这是受控工具调用验证, 不衡量自主规划成功率.

| 角色 | 模型调用的工具 | 脱敏结果 |
| --- | --- | --- |
| A1 | `delegate_grant` | 授予 B1 100000 分额度 |
| B1 | `request_quote` | P1 报价 80000 分, 报价 ID 摘要前缀 `f1541f5ad884e31f` |
| A1 | `replace_grant` | 将 B1 改派给 B2, 保持额度 |
| B2 | `request_quote` | P1 报价 80000 分, 报价 ID 摘要前缀 `7cba7c1a829cd886` |
| B2 | `create_order` | 凭 `7cba7c1a829cd886` 对应报价成交 80000 分, 订单 ID 摘要前缀 `96feb8f0d04e2df4` |
