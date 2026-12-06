# 基于区块链的智能体跨域认证与委托授权

T 认证 A/B/C 三个企业域及各域身份签发资格. A 将采购任务委托给 B 的智能体, B 携带身份出示和逐跳委托访问 C, C 核对 Fabric 登记状态, 锁定报价并执行风险策略. 演示分别采用资源方预授权和采购方权威授权. 每种模式下, 单笔限额 1000 元时, P1 的 800 元订单通过, P2 的 1200 元订单返回 `AMOUNT_LIMIT_EXCEEDED`.

## 构建和离线验证

```sh
mise run build
mise run test
```

根 `go.mod` 使用 Go 1.27, 构建 `build/grad` 与 Linux arm64 的 `build/authregistry`. 离线测试使用 mock Fabric stub 和内存 SQLite. 真链演示需要 arm64 主机与 Docker Compose, 初次启动会准备 Fabric 3.1.5 工具和镜像.

## 三域演示

```sh
mise run demo
./build/grad ps
./build/grad scenario run
./build/grad inspect
./build/grad down
```

`up` 和 `down` 默认使用 `demo`, 支持用 `--name` 指定其他实例. 实例数据和 `mcp.json` 位于 `.local/instances/<name>/`. `down` 保留账本和钱包, `destroy --name <name>` 销毁指定实例. 验证请使用 `./build/grad up --ephemeral`, 完成后清理临时实例.

持久化实例启动后, 打开 `grad up` 输出的控制台地址 (默认 `http://127.0.0.1:18104`). 控制台实时显示信任层级, 委托树, 任务风控, MCP/Fabric 活动和 C 网关审计, 并提供委托和风控管控操作. 采购操作可通过外部 MCP 客户端或 `grad scenario run` 发起. 控制台显示可复制的 `mcp.json` 路径和 MCP 端点, 临时实验实例跳过控制台监听.

```sh
mise run clean -- --ephemeral
mise run exp -- --suite all --out .local/exp-verify
```

| 入口 | 内容 |
| --- | --- |
| [任务书](毕设要求.md) | R1-R5 研究问题和具体任务. |
| [系统设计](docs/DESIGN.md) | 架构, 信任边界与 R1-R5 追踪. |
| [实现契约](docs/IMPLEMENTATION.md) | 链码, 协议, HTTP 与审计. |
| [MCP 接入](docs/AGENT.md) | 从标准 MCP 客户端接入角色工具. |
| [实验](experiments/README.md) | Exp-1 至 Exp-4 和输出文件. |
| [Fabric 运维](infra/fabric/README.md) | 隔离实例和 SmartBFT 验证. |
