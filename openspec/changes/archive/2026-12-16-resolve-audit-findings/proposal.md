## Why

全仓审查确认 71 个问题. 其中实例清理可能误用诊断文本, 交付中断可能阻塞新任务, 部分大载荷在写入后无法读回. 需要使失败可恢复, 观测可解释, 验证可重复.

## What Changes

- 隔离命令输出, 核对进程, 部署及分配, 传播超时与输出错误.
- **BREAKING** 单键历史改为有界页. 对登记, 签名, 出示, 业务回执及域间只读聚合分别校验编码预算.
- **BREAKING** 整域重签的进度由布尔标记改为批次字符串. 按实际交付状态发布钱包材料, 明确过期, 取消, 暂停与重试的处理顺序.
- 修复控制台并发刷新, 降级显示与表单操作. 实验区分已核实与未确认样本.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `multi-instance-demo-cli` 明确实例状态, 清理范围, 命令结果和检视任务范围.
- `authorization-registry` 限制写入和查询大小, 分页读取键历史.
- `verifiable-protocol` 明确受众字段, 取消优先级及材料大小.
- `direct-access-gateway` 约束回执和回滚语义.
- `agent-tool-runtime` 明确交付完成, 恢复及模型运行冲突.
- `embedded-demo-console` 隔离实例历史, 标记降级观测和操作结果.
- `reproducible-procurement-experiments` 明确查账失败与样本结果.

## Impact

涉及 Go 单模块, Fabric 链码及部署脚本, 浏览器静态资源和实验导出. 保留已存实例和历史实验原始数据, 更新使用说明和论文表述. 不新增服务或依赖.
