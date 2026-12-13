# 提案

## 背景

全仓审计发现控制台权限边界, 分域停机, 跨域写入恢复和撤权证据存在缺口.

## 变更

- 验证控制台操作者身份, 保护运行中的分域实例.
- 恢复初始化中断以及已提交但未交付的改派.
- 委托操作增加 `operationId`, 区分重试与重新授权.
- 统一任务登记后的钱包视图和任务路径标识校验.
- 持久化撤权异常轮次, 更新 Go 安全补丁并删除薄转发.

## 涉及能力

- `embedded-demo-console`: 管控凭据和任务详情读取.
- `multi-instance-demo-cli`: 前台节点守卫和过期引导重试.
- `agent-tool-runtime`: 委托操作身份和改派交付回执.
- `reproducible-procurement-experiments`: 撤权失败证据.
- `project-task-interface`: Go 安全补丁下限.

## 影响

涉及 CLI, 控制台 HTTP, MCP 参数, 钱包登记, 实验 CSV 和构建依赖.
