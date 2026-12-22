# permissioned-ledger Specification

## Purpose

为认证和委托登记提供可重复部署的 Fabric 许可通道. 规定三域 Peer 与四个 SmartBFT 排序节点的准入和治理, 部署绑定, 可复现的部署材料及常规交易检查.

## Requirements

### Requirement: 三域 Peer 与四节点 SmartBFT 轻量许可通道
系统 SHALL 使用 Hyperledger Fabric 3.1.5 构建许可通道 `authchannel`, 包含 A/B/C 三个业务 Peer (独立 MSP `AMsp`/`BMsp`/`CMsp`), T 独立客户端组织 `TMsp`, 4 个 SmartBFT 排序节点 (`OrdererAMsp` 至 `OrdererDMsp`), 原生 TLS 与 `OutOf(2)` 业务组织背书策略, 以及单一共享 CCaaS 链码容器 `authregistry` (移除 PostgreSQL 容器与 rogue 测试节点).

#### Scenario: 通道与单 CCaaS 链码容器一键就绪
- **WHEN** 用户执行 `grad up` 启动 Fabric 通道
- **THEN** 4 个 SmartBFT 排序节点与 3 个业务 Peer 均加入 `authchannel`, 单一 CCaaS `authregistry` 容器健康运行且接受三域背书调用

### Requirement: 临时信任根与独立账本

每次会话 SHALL 生成新的根, MSP, 钱包, 操作凭据与专属账本卷. 不在日志或公开配置中暴露私钥与盐值.

#### Scenario: 连续演示

- **WHEN** 结束后再次启动
- **THEN** 新分配不继承旧交易或权限, 即使复用端口也拒绝旧凭据.
