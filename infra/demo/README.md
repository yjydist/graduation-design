# 三域采购工作台演示

在 arm64 macOS 或 Linux 的仓库根目录运行. 主机需要 mise, Docker Engine 和 Compose, curl, OpenSSL 与 shasum. 演示占用环回端口 18441-18443 和 18460-18469.

```sh
mise install
mise run demo:up
```

A/B/C 使用同一组镜像和 Compose 模板, 浏览器通过同源 HTTPS 访问 `/api/*` 和 `/mcp`. 域间材料和派单通过独立 mTLS 端口传输, 各域数据库和账户彼此隔离. 演示启动时核对三域就绪状态和 HTTPS 证书. 按输出在演示浏览器信任各域的 `browser-root.crt`.

| 浏览器入口 | 演示账号 | 口令文件相对于 `.local/demo/workbench/` |
| --- | --- | --- |
| `https://a.localhost:18441` | `u` | `a/buyer-password` |
| `https://b.localhost:18442` | `admin` | `b/admin-password` |
| `https://c.localhost:18443` | `auditor` | `c/auditor-password` |

每域的 `admin` 口令存于本域 `admin-password`. 所有角色登录后进入 Agent 页. 助手未挂载或暂不可用时, 可登录并查询采购运行, 域治理, 协作派单, 审计和 MCP 接入信息. 已确认任务由可用的工作进程和恢复服务继续推进.

新预置的工作台在 `workbench/auditor/` 单独生成 mTLS 客户端证书 `internal.crt`, 私钥 `internal.key` 和 CA `internal-ca.crt`. 这些材料由审计端保管, C 域配置中的 `auditorFingerprint` 绑定该证书. 审计端可从域间网络调用 `POST https://workbench-c:8081/audit/reconciliations`. 此前生成的工作台材料需要另行配置审计员证书绑定才能使用该入口.

新制备的工作台在 `workbench/registry-clients/<domain>/<role>/` 为本域管理员, 注册机构和 A 域采购员分别生成管理客户端证书. 目录中的证书和私钥交由对应操作者保管. 操作者从域间网络使用这些证书访问本域节点的 `POST /registry/management/{method}` 和 `GET /registry/operations/{id}`. 各域 `config.json` 的 `registryClients` 将专用证书指纹绑定到本域 Fabric 签发角色. 已有实例可由部署者单独配置绑定.

## 启用或更新 Agent

`.local/agent.yaml` 存在时, `demo:up` 为 A1/B1/B2 分别签发作用域受限的令牌并启动工作进程和助手. 已经启动的演示可单独应用 Agent 配置, 详见 [Agent 配置与 MCP 接入](../../docs/AGENT.md).

```sh
mise run demo:agent
mise run demo:status
mise run demo:logs -- agent b1
mise run demo:logs -- b backend
mise run demo:logs -- fabric peer-c --tail 20
```

1. 在 A 域用 `u` 登录, 向 Agent 提出采购 1 件 P1, 指定 RP 或 BM, 单笔上限 1000 元和任务期限. 核对商品, 数量, 授权模式, 金额, 截止时间及受托者后确认. 可在卡片内修改草稿并确认新版本.
2. 在对话和运行详情查看已登记任务, `G0/G1/G2` 证据, A1 转委托和 B1 执行进度. 核对 C 定案的 800 元原订单. 用隔离 F07 夹具核对 1200 元超额请求的拒绝决定及订单主库.
3. 在 Agent 页按原运行 ID 请求暂停, 恢复, 撤销, 改派或重试. 核对卡片后确认. 暂停后原路径请求受当前授权约束, 订单响应未知时沿原意图核账.
4. B 域管理员在协作派单页查看执行轨迹. 域管理员及 C 域审计员可在 Agent 页分别确认本域采购权威变更和已登记核账案复核, 再通过证据链接检查原记录. MCP 令牌也在 Agent 页签发或吊销, 签发后可复制一次接入配置.

## 停机, 恢复和清理

```sh
mise run demo:down
mise run demo:up
```

停机会按 Agent, 三域服务, Fabric 的顺序关闭容器和网络并保留数据. 在夹具有效期内重跑 `demo:up` 会复用实例标识, 口令, 证书, 数据库和原业务记录. 创建或修改 Agent 配置不会改变域材料摘要.

需要彻底清除演示时运行 `mise run demo:clean`. 它清理当前演示拥有的容器, 网络, 卷和生成文件, 保留 `.local/agent.yaml` 以及其他隔离实例. 如果清理中途失败, 按显示的资源定位问题并重跑同一命令. 夹具到期后, 可先复核旧记录, 再清理并重新启动.

从根目录运行 `mise run test:demo` 可检查离线部署回归.
