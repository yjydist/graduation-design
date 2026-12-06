# MCP 接入

运行 `mise run demo` 或启动命名实例. 配置保存在 `.local/instances/<name>/mcp.json`, 采用 `mcpServers` 对象, 其中 `grad-a1`, `grad-b1`, `grad-b2` 分别指定本机 HTTP URL 和 `Authorization: Bearer ...` 头. 将所需条目导入支持 Streamable HTTP 的 MCP 客户端. 该实例的本地用途令牌亦在 `tokens.env`.

| 角色 | 工具 |
| --- | --- |
| A1 | `inspect_wallet`, `list_tasks`, `delegate_grant`, `replace_grant`, `revoke_grant`. |
| B1/B2 | `inspect_wallet`, `request_quote`, `create_order`, `query_decisions`. |

`request_quote` 输入 `taskId`, `productId`, `quantity`. `create_order` 输入同一任务与本钱包的 `quoteId`. 默认演示的任务为 `procurement-resource` 与 `procurement-authority`. 在同一任务询价 P1 和 P2 后分别提交订单, 可观察 800 元成单与 1200 元拒单.

A 钱包代理任务委托, 金额参数 `maxAmount` 使用分. 改派接收 `taskId`, `oldActor`, `target`, `maxAmount`, 撤销接收 `grantId`. B 钱包负责最小披露, 挑战签名和幂等键, 模型传递业务参数. 角色之外的工具调用返回 `UNAUTHORIZED`.

`serve.log` 按 `[A-MCP]`, `[B-MCP]`, `[C-GATEWAY]`, `[FABRIC-EV]` 标记操作与耗时. 钱包接口仅返回角色与公开 DID 视图. 实例连接文件包含私用令牌, 仅在本机使用.
