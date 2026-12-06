# 论文实验

`grad exp` 为每次运行启动隔离的临时 Fabric 实例并在结束时销毁. `--keep-instance` 用于保留现场. 输出路径以仓库根为基准.

```sh
mise run exp -- --suite all --out .local/exp-verify
mise run exp -- --suite Exp-4 --out .local/exp4
```

| 实验 | 机制 | 主要输出 |
| --- | --- | --- |
| Exp-1 | 标准 MCP 客户端, 双模式 800 元放行和 1200 元拒单. | `functional.csv`. |
| Exp-2 | SG1-SG6 回归, 对比实际拒绝码与预期, 查询零额外订单. | `security.csv`. |
| Exp-3 | 暂停/恢复, B1 到 B2 改派, 风险切换, 采样祖先撤销提交确认, 原生事件到达与下一次访问拒绝. | `dynamic.csv`, `revocation.csv`. |
| Exp-4 | 采购同输入对照 C0, B0, B1, B2, 及 1/2/4/8 跳开销. | `comparison.csv`, `depth.csv`, `performance_samples.csv`. |

所有套件生成 `summary.json`. [实验计划](实验计划.md)说明配对输入, 统计和数据边界.

## 任务书需求与实验用例

| 需求 | 验证 |
| --- | --- |
| R1 跨域交互 | Exp-1 的 A 到 B 到 C 采购闭环, Exp-3 的动态调整. |
| R2 身份信任 | Exp-2 的签名, 资格, 持有者和换钥检查, 以及离线链码双域关联测试. |
| R3 轻量认证 | Exp-2 的请求绑定, Exp-4 的逐键, 合约聚合与缓存对照. |
| R4 细粒度委托 | Exp-2 的权限扩张和任务拼接, Exp-3 的风险, 撤销与改派. |
| R5 原型验证 | Exp-1 至 Exp-4 的原始 CSV, 汇总及实例隔离. |

Exp-1 默认使用确定性 MCP 客户端. 可传 `--openai-endpoint <chat-completions-url> --model <model>` 用兼容端点采样真实模型工具调用, 需要认证时从 `OPENAI_API_KEY` 读取.
