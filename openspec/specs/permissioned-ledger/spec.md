# permissioned-ledger Specification

## Purpose

为认证和委托登记提供可重复部署的 Fabric 许可通道. 规定三域 Peer 与四个 SmartBFT 排序节点的准入和治理, 部署绑定, 可复现材料及排序故障恢复.

## Requirements

### Requirement: 三域 Peer 与四节点 SmartBFT 轻量许可通道
系统 SHALL 使用 Hyperledger Fabric 3.1.5 构建许可通道 `authchannel`, 包含 A/B/C 三个业务 Peer (独立 MSP `AMsp`/`BMsp`/`CMsp`), T 独立客户端组织 `TMsp`, 4 个 SmartBFT 排序节点 (`OrdererAMsp` 至 `OrdererDMsp`), 原生 TLS 与 `OutOf(2)` 业务组织背书策略, 以及单一共享 CCaaS 链码容器 `authregistry` (移除 PostgreSQL 容器与 rogue 测试节点).

#### Scenario: 通道与单 CCaaS 链码容器一键就绪
- **WHEN** 用户执行 `grad up` 启动 Fabric 通道
- **THEN** 4 个 SmartBFT 排序节点与 3 个业务 Peer 均加入 `authchannel`, 单一 CCaaS `authregistry` 容器健康运行且接受三域背书调用

### Requirement: 实例绑定持久化与零私钥导出
每个 Fabric 实例的加密材料, 创世块, 链码包 ID 与 `instance.json` SHALL 持久化在 `.local/instances/<name>/` 与带 `io.grad.instance=<name>` 标签的 Docker 卷中; 暂停重启保留账本状态, 公开配置与日志排除应用私钥与账号盐值.

#### Scenario: 实例暂停重启保留已登记状态
- **WHEN** 用户执行 `grad down` 后再次执行 `grad up`
- **THEN** Fabric 容器复用原有卷并保留已登记的身份, 域认证, 任务与委托数据

### Requirement: SmartBFT 单排序节点容错与常规交易恢复
4 个 SmartBFT 排序节点停止 1 个且至少 2 个业务 Peer 在线时, 通道 SHALL 通过常规 `SubmitTransaction` 继续共识出块; 停止 2 个排序节点时共识暂停, 恢复后自动恢复出块.

#### Scenario: 停止一个排序节点后继续确认交易
- **WHEN** 停止 `orderer-d` 后提交新的任务登记交易 (`RegisterTask`)
- **THEN** 其余 3 个 SmartBFT 排序节点继续达成共识并成功确认交易
