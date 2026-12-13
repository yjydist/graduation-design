# MCP 接入

运行 `mise run demo` 或启动命名实例. 配置保存在 `.local/instances/<name>/mcp.json`, 采用 `mcpServers` 对象, 其中 `grad-a1`, `grad-b1`, `grad-b2` 分别指定本机 HTTP URL 和 `Authorization: Bearer ...` 头. 将所需条目导入支持 Streamable HTTP 的 MCP 客户端. 实例操作端保管 `tokens.env` 与 `mcp.json`. 每个域进程只读取自己的 `tokens-<域>.env`. T 使用引导管理令牌, A 加载 A1, B 加载 B1/B2, B 与 C 另共享只读审计令牌. MCP 角色令牌有效期为 30 天. 所属域轮换到期且未撤销的令牌后, 由独立操作端进程刷新 `mcp.json`. 已载入旧令牌的客户端需重新载入对应条目.

| 角色 | 工具 |
| --- | --- |
| A1 | `inspect_wallet`, `list_tasks`, `list_grants`, `delegate_grant`, `replace_grant`, `revoke_grant`. |
| B1/B2 | `inspect_wallet`, `list_tasks`, `list_catalog`, `request_quote`, `create_order`, `query_decisions`. |

A 可用 `list_grants` 查看本地委托, 可选 `taskId` 过滤任务. 若返回 `next`, 保持过滤条件, 将其作为 `after` 继续读取. `list_tasks` 首次传 `{}`, 按钱包收录顺序从新到旧查询当前登记状态, 每页最多 20 条, 已取消的任务显示 `CANCELLED`. 返回 `next` 时把该字符串作为下一次的 `after`, 直到响应省略 `next`. 新增任务从首页重新查询. B 可通过 `list_tasks` 与 `list_catalog` 发现任务和以分为单位的商品单价. `query_decisions` 由 B 携只读令牌向 C 查询当前钱包 DID 的决策.

分域启动使用相同的 MCP 端点和令牌. A 将已登记委托送到 B, B 使用自己的钱包签署挑战并向 C 请求报价或下单. 接入前可从实例摘要取得 A/B/C 的地址, 分别查询 `GET /health` 确认节点已就绪.

`request_quote` 输入 `taskId`, `productId`, `quantity`. `create_order` 输入同一任务与本钱包的 `quoteId`. 首次引导的默认任务为 `procurement-resource` 与 `procurement-authority`. 任务有效期为 6 小时. `ACTIVE` 仅表示登记状态, 还需检查 `list_tasks` 的 `nbf <= 当前 Unix 秒 < exp`. 控制台委托树也显示所选任务的到期时间. 已就绪的实例重启不会延长任务. 遇到 `GRANT_EXPIRED` 时, 在持久化实例控制台创建新任务并改用新 ID. 在同一任务询价 P1 和 P2 后分别提交订单, 可观察 800 元成单与 1200 元拒单.

A 钱包代理任务委托. `delegate_grant` 接收 `taskId`, `target`, `maxAmount` (分) 和 `operationId`. 每次新授权生成新的操作 ID (例如 UUID). 网络错误后重试同一次授权时, 复用原 ID 和入参. 同一任务内复用操作 ID 并更改参数会返回 `STATE_CONFLICT`.

`replace_grant` 接收 `taskId`, `oldActor`, `target`, `maxAmount`, `operationId`. 每次新改派使用新 ID. 重试复用相同 ID 和参数, 即使原买家已获新授权也只处理原委托. 同一任务内改派 ID 绑定首次参数, 异参返回 `STATE_CONFLICT`. 若返回 `DELIVERY_PENDING`, `failedObject` 是已登记的新委托 ID. 目标钱包恢复后, 用相同入参重试交付. 若提交前中断, 换钥后旧签名被拒且确认未登记, 返回 `STATE_CONFLICT` 和本次操作 ID, 再次改派时生成新 ID. 已提交的委托若被撤销, 任务取消, 过期或密钥失效, 则返回 `STATE_CONFLICT` 和原委托 ID, 应结束该次重试. 如果路径已被后续操作替换, 返回 `STATE_CONFLICT`, 原因为 `WALLET_PATH_CHANGED`, 并携带已登记 ID. 撤销接收 `grantId`. 对于后续跳由其他主体签发的路径, A1 可撤销自己签发的上游委托, 使整个后代路径失效. B 钱包负责最小披露, 挑战签名和幂等键, 模型传递业务参数. 角色之外的工具调用返回 `UNAUTHORIZED`.

## 三个角色的模型演示

分别向同一模型的三个独立会话配置各自的 MCP 端点. 只给模型业务参数, 令牌由客户端发送. 每次验收使用未过期的独立任务, 每个新操作使用不同的 `operationId`.

1. A1 调用 `delegate_grant`, 将 100000 分额度授给 B1.
2. B1 对 P1 询价 1 件, 核对买家和 80000 分报价.
3. A1 调用 `replace_grant` 将 B1 改派给 B2, 限额不变.
4. B2 重新询价, 在 30 秒内用自己的 `quoteId` 下单. 核对回执中的任务, 买家, 报价 ID 和 80000 分金额.

只记录角色, 工具, 结果码, 金额与关联标识摘要. 不复制 MCP 配置或私有凭据.

`serve.log` 按 `[A-MCP]`, `[B-MCP]`, `[C-GATEWAY]`, `[FABRIC-EV]` 标记操作与耗时. 钱包接口仅返回角色与公开 DID 视图. 实例连接文件包含私用令牌, 仅在本机使用.
