## ADDED Requirements

### Requirement: 隔离实验输出并记录委托路径拓扑

一次实验 SHALL 写入独立的运行子目录. 深度样本 SHALL 记录实际核验的身份与域认证数量.

#### Scenario: 在同一输出根目录重复运行实验

- **WHEN** 后一次实验开始并在写入部分文件后失败
- **THEN** 先前运行的报告和数据保持成套可读.

#### Scenario: 比较 1, 2, 4, 8 跳询价路径

- **WHEN** 生成 depth.csv
- **THEN** 每行同时提供跳数, 路径涉及的身份数与域认证数.
