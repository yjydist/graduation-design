# 基于区块链的智能体跨域认证与委托授权

T 认证 A/B/C 三个企业域及各域身份签发资格. A 将采购任务委托给 B 的智能体, B 携带身份出示和逐跳委托访问 C, C 核对 Fabric 登记状态, 锁定报价并执行风险策略. 演示分别采用资源方预授权和采购方权威授权. 每种模式下, 单笔限额 1000 元时, P1 的 800 元订单通过, P2 的 1200 元订单返回 `POLICY_DENIED`, 原因为 `AMOUNT_LIMIT_EXCEEDED`.

毕设交付范围固定为 Fabric 许可链, 两种根授权, 询价与模拟订单, 四组实验. 框架把根签发规则与业务准入分开, 扩展边界见 [委托授权与策略](docs/DESIGN.md#3-委托授权与策略). 真机演示使用现有 MCP 客户端, 无需在控制台内运行模型.

## 构建和离线验证

```sh
mise run build
mise run test
```

根 `go.mod` 要求 Go 1.27.5, 构建 `build/grad` 与 Linux arm64 的 `build/authregistry`. 离线测试使用模拟 Fabric 账本和 SQLite. 可用 `node --test internal/web/demo.test.mjs` 额外验证控制台的商品切换, 两个改派入口的交替重试, 报价归属, 任务到期提示及异常响应后的刷新恢复. 真链演示需要 arm64 主机与 Docker Compose, 初次启动会准备 Fabric 3.1.5 工具和镜像.

## 三域演示

```sh
mise run demo
./build/grad ps
./build/grad scenario run
./build/grad inspect
./build/grad down
```

`up` 和 `down` 默认使用 `demo`, 支持用 `--name` 指定其他实例. 实例数据和 `mcp.json` 位于 `.local/instances/<name>/`. `down` 保留账本和钱包, `destroy --name <name>` 必须显式指定实例, 将删除账本卷和钱包. 验证请使用 `./build/grad up --ephemeral`, 完成后清理临时实例.

Docker 资源按工作区隔离. `grad ps` 将缺少归属的旧实例显示为 `unowned`. 操作命令与令牌同步会拒绝未归属的实例. 同名的不同分配分别盘点, 清理临时资源时保留当前命名实例. 实例目录缺少 `instance.json` 时, `grad ps` 显示 `missing-metadata`, 临时属性显示为 `-`. 即使没有 Docker 资源, `clean` 和 `destroy` 也会报告错误并保留目录. 请先恢复该分配的原元数据. 已部署实例缺少 `data/t.db` 或 `registry/root.json` 时应从该实例的备份恢复原文件. 旧实例数据需要在原工作区用原版 CLI 管理. 使用当前版本可另选实例名, 如 `./build/grad up --name demo-new`.

链码构建忽略 Git 版本戳. 首次切换构建方式可能需要升级既有副本. 当前链码构建与实例副本不一致时, 先运行 `./build/grad down --name <name>`, 再运行 `./build/grad up --name <name> --upgrade-chaincode`. 分域前台进程需先退出. 更新复用原账本和钱包.

默认服务进程为四个域分别监听回环端口. 若要在同一账本上验证进程隔离, 先结束该实例的 `grad serve` 进程并保持 Fabric 运行. 例如对本次启动的 `demo`, 核对 `.local/instances/demo/serve.pid` 对应的命令后向该 PID 发送 `TERM`. 然后在四个终端各运行一行.

```sh
./build/grad serve --name demo --domain T
./build/grad serve --name demo --domain A
./build/grad serve --name demo --domain B
./build/grad serve --name demo --domain C
```

四个域的 `GET /health` 均返回 200 后, 可继续使用原来的 MCP 配置或执行 `./build/grad scenario run --name demo`. 分域运行结束后, 在四个终端按 Ctrl-C, 再用 `grad down` 停止该实例的 Fabric. 分域进程运行期间, 停止, 销毁和升级命令会提示先退出这些进程.

### 在控制台演练一笔采购

运行 `./build/grad console --name demo`, 在浏览器打开输出的操作会话地址. 该地址含实例操作者凭据, 请仅在本机使用. 四条泳道依次展示 A 域委托, Fabric 登记与事件, B 域钱包出示和 C 域网关决策. `grad up` 输出的普通地址可用于只读查看.

1. 选择授权模式和 P1, 保留单笔上限 1000 元, 3 跳和 B1. 依次创建委托, 询价, 再在报价的 30 秒有效期内下单. 展开决策证据可核对请求摘要, 区块号与 800 元成交回执.
2. 改派后新询价使用新买家, 原报价仍绑定旧买家, 下单必须重新通过授权核验. 切换商品会清除旧报价, 需要重新询价. 选 P2 并一键演练. 1200 元的报价可以取得, 下单时返回 `POLICY_DENIED`, 业务原因为 `AMOUNT_LIMIT_EXCEEDED`.
3. 要观察动态干预, 新建任务并询价, 在下单前将任务风控升至 `ELEVATED`, 或撤销父委托. 要演示身份恢复, 轮换 B1 密钥后用原任务再次访问, 查看 `KEY_VERSION_STALE`. 为 B1 重签凭证, 再创建新任务向 B1 签发有效委托, 即可重新采购.

域签发者换钥后, 域的 `GET /health` 用 `reissueRequired` 标明待重签主体. 旧认证过期后仍可重启并在信任层级选择"重新认证并重签域内凭证". 如果中途失败, `reissueRequired` 保留到域内凭证全部交付. 重试同一操作, 完成后新建委托恢复采购. 辅助区可独立翻阅决策与订单历史.

保持页面打开, 从外部 MCP 客户端调用 `request_quote` 与 `create_order`, 或运行 `grad scenario run --name <name>`, 可观察泳道与审计随活动流刷新. 辅助区提供本实例的 `mcp.json` 路径和各角色端点. [MCP 接入说明](docs/AGENT.md)

```sh
mise run exp -- --suite all --out .local/exp-verify
```

手动验证结束后, 只对本次 `up --ephemeral` 输出的实例执行 `./build/grad destroy --name <instance>`. `grad exp` 默认自行清理. `grad clean --ephemeral` 批量清理本工作区所有托管临时实例, 包括 `--keep-instance` 保留的现场, 不用于单次验证收尾.

| 入口 | 内容 |
| --- | --- |
| [任务书](毕设要求.md) | R1-R5 研究问题和具体任务. |
| [系统设计](docs/DESIGN.md) | 架构, 信任边界与 R1-R5 追踪. |
| [实现契约](docs/IMPLEMENTATION.md) | 链码, 协议, HTTP 与审计. |
| [MCP 接入](docs/AGENT.md) | 从标准 MCP 客户端接入角色工具. |
| [实验](experiments/README.md) | Exp-1 至 Exp-4 和输出文件. |
| [Fabric 运维](infra/fabric/README.md) | 隔离实例和 SmartBFT 验证. |
