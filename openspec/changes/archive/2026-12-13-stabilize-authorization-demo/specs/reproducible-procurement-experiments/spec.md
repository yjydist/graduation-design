## ADDED Requirements

### Requirement: 模型实验输入与证据
模型端点和模型名 SHALL 配对提供且仅用于包含 Exp-1 的运行. 论文选用的正式批次须可追溯到输入参数与产物摘要, 确定性与真实模型调用分开标注.

#### Scenario: 只提供模型名
- **WHEN** 命令仅指定模型名
- **THEN** 启动 Fabric 前拒绝, 不生成确定性结果
