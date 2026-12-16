## MODIFIED Requirements

### Requirement: 高可读实时演示日志与脚本化场景命令

系统 SHALL 输出含时间戳, 域标签, 动作摘要, 耗时拆分与裁决码的结构化日志. 保留 `grad inspect`, `grad grant suspend/resume/revoke`, `grad risk` 和 `grad scenario run`. CLI 不再提供手动改派入口.

#### Scenario: 终端检视完整信任链与委托树

- **WHEN** 用户执行 `grad inspect`
- **THEN** 系统以 ASCII 结构展示当前实例的 `T -> IA/IB/IC -> 主体` 身份信任链, A 域钱包中每项业务任务的 ID (不含仅登记上链的容错探针), 模式和当前登记状态, `G0 -> G1 -> G2` 委托树状态及最近决策审计表

#### Scenario: 单买家演练与委托控制

- **WHEN** 未配置模型时执行 `grad scenario run`, 并查看 `grad grant --help`
- **THEN** B1 通过两种根授权的确定性演练, 终端展示实际成交, 超额和撤权结果. 委托命令保留暂停, 恢复和撤销, 不接受 `grant replace`

## ADDED Requirements

### Requirement: 命令结果与实例证据
CLI SHALL 分离资源 ID 与诊断, 取消后停止新的管理写入, 分列运行容器数和 HTTP 状态. 无效元数据不得触发自动清理. 未知操作和结果输出失败 SHALL 返回错误, 已有副作用时提示核对.

#### Scenario: 盘点存在诊断或异常目录
- **WHEN** Docker 查询同时输出诊断, 或已有目录的端口元数据无效
- **THEN** 清理参数只来自成功查询的标准输出, 异常目录保留并单列原因.

#### Scenario: 服务退出或部署状态未知
- **WHEN** 启动的子进程早于就绪退出, 或未能查询链码安装与通道定义
- **THEN** 返回相应失败, 未确认定义缺失前不得执行部署写入. 已部署副本缺失或失去执行权限时需要停机后显式升级.

#### Scenario: 原分配丢失
- **WHEN** 自动回收发现实例目录消失或同名分配已被替换
- **THEN** 保留新分配, 如果原标签下仍有资源则报告残留. 仅预留的实例允许直接停机, 已部署实例缺少部署文件时须报告错误.
