# 论文实验

`grad exp` 为每次运行启动隔离的临时 Fabric 实例并在结束时销毁. `--keep-instance` 用于保留现场. 输出根目录以仓库根为基准. 每次运行在其下创建独立的 `run-*` 子目录, 命令会打印产物路径.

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

Exp-1 默认使用确定性 MCP 客户端. 确定性与模型客户端均核对商品, 报价金额, 成交回执和额度拒绝原因. 可传 `--openai-endpoint <chat-completions-url> --model <model>` 用兼容端点采样真实模型工具调用, 每次函数调用须包含 `type=function` 和非空 `id`, 后续消息保留调用类型和 ID, 需要认证时从 `OPENAI_API_KEY` 读取.
