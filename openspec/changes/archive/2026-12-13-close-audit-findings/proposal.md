# 关闭全仓审计发现

## Why

全仓审计发现实例归属和停止流程可导致数据丢失或进程失管, 同时发现委托交付, 任务边界, 审计检视以及论文证据口径存在偏差.

## What Changes

- 将 Docker 资源, 就绪探测和进程标识绑定到工作区或实例分配, 并在清理时复核归属和实例代次.
- 检测链码构建产物与实例副本不一致, 支持停机后显式更新并保留账本.
- 绑定委托交付的预期钱包路径, 校验当前链上路径, 在登记任务前检查派生 ID 的字节预算.
- 分页检视任务, 更正 Exp-2 摘要用例与论文方法, 清理无调用的 Fabric 适配器代码.
- **BREAKING** 没有工作区归属的旧实例由原运行环境管理, 新 CLI 保留其目录和 Docker 资源, 创建新实例时使用新的名称.

## Capabilities

### Modified Capabilities

- `multi-instance-demo-cli` 管理实例归属, 安全停机和链码更新, 分页检视任务.
- `agent-tool-runtime` 保护委托交付重试和钱包路径.
- `embedded-demo-console` 在任务写入前校验派生标识上限.
- `reproducible-procurement-experiments` 精确区分登记摘要与签发者签名验证.

## Impact

修改 CLI, Docker Compose, 采购场景, 钱包接口, 实验标签, 运行文档和论文草稿.
