# Tasks

## 1. 扩展 `Console` 窄接口与服务端点 (`internal/web`, `internal/procurement`, `internal/lifecycle`)

- [x] 1.1 在 `internal/procurement` 中确认并补齐供演示门面调用的公开只读商品目录 (`Catalog()`) 与默认窗口重签身份凭证方法 (`ReissueIdentity(ctx, actor)`), 确保继续走域节点隔离 HTTP 且绝不返回私钥, 盐值或原始签发令牌, 验证 `go test -race ./internal/procurement/...` 通过.
- [x] 1.2 扩展 `internal/web/server.go` 中的 `Console` 窄接口与路由: 在 `GET /api/state` 中包含商品目录与决策完整脱敏证据字段 (`code`, `reason`, `failedObject`, `blockNumber`, `cacheHit`, `requestHash`, `chainHash`, 三维耗时); 新增同源受保护的 `POST /api/demo/quote`, `POST /api/demo/order` 与 `POST /api/actors/{id}/reissue` 端点, 验证 `go test -race ./internal/web/... ./internal/protocol -run TestArchitecture` 通过 (严守单向包依赖).
- [x] 1.3 更新 `internal/web/server_test.go`, 覆盖 `GET /api/state` 脱敏字段与商品目录检查, `POST /api/demo/quote` 与 `POST /api/demo/order` 正常/拒单与跨站 `403` 拦截, 以及 `POST /api/actors/{id}/reissue` 恢复闭环, 验证 `go test -race ./internal/web/...` 全绿.

## 2. 四泳道玻璃箱采购透视台前端 (`internal/web/static`)

- [x] 2.1 重构 `internal/web/static/index.html` 与 `internal/web/static/app.css`: 设计首屏四泳道玻璃箱主视图 (`A 域委托` -> `Fabric 账本与事件` -> `B 域钱包代理` -> `C 域网关定案`), 顶部精简采购配置栏 (模式, 商品, 上限, 跳数, 代理与步进/一键按钮), 中部动态干预条与协议证据展开卡, 以及可折叠/切换的辅助区 (信任层级含成对"轮换密钥/重签凭证"按钮, 委托树 SVG, 决策审计与订单全量表, 活动流与 `mcp.json` 接入信息), 保持零外网 CDN 与零构建链.
- [x] 2.2 更新 `internal/web/static/app.js`: 实现步进演练 (`创建委托` -> `B 询价` 含 30 秒倒计时提示 -> 可随时中途干预 -> `B 下单`) 与一键演练流程, 实现协议证据展开透视 (委托收缩, 披露属性, 挑战绑定哈希, `VerifyChainState` 区块与缓存命中, 三维耗时与业务拒因), 实现"轮换密钥 -> 重签凭证"交互, 并将 SSE `activity` 刷新改造为 200ms 防抖合并 + 并发去重刷新, 验证 `mise run build && mise run test` 全绿.

## 3. 文档同步与实链端到端演示验收

- [x] 3.1 同步更新 `docs/DESIGN.md` 第 4.1 节与 `README.md`, 准确描述四泳道玻璃箱采购透视台, 步进/MCP 双驱动体验与密钥轮换重签恢复操作.
- [x] 3.2 使用持久化演示实例 (`./build/grad up --name glassbox-verify`) 验证控制台首屏加载, 800 元成单与 1200 元拒单步进演练, 询价后撤销委托/升高风控即时拦截, 轮换 B1 密钥后重签恢复以及外部 MCP/CLI 联动 SSE 刷新, 完成后执行 `./build/grad destroy --name glassbox-verify` 清理临时验证实例.

### 3.2 验收记录

| 浏览器或外部操作 | 实链结果 |
| --- | --- |
| 1000 元限额下步进采购 P1 和 P2 | 两次询价均成功. P1 以 800 元成交, P2 下单返回 HTTP 422, 规范码 `POLICY_DENIED`, 原因 `AMOUNT_LIMIT_EXCEEDED`. |
| 询价后撤销父委托或将风控设为 `ELEVATED` | 撤销后下单返回 `ANCESTOR_INACTIVE` 并指出父委托. 风控升高后返回 `POLICY_DENIED`, 审计记录该次裁决的风险等级. |
| 改派 B2 或等待报价过期 | 原代理下单被拒, B2 重新询价后成交. 报价到期返回 `QUOTE_EXPIRED`, 重新询价后成交. |
| B1 换钥后重签 | 使用旧路径返回 `KEY_VERSION_STALE`. 重签后在新委托上一键演练成交. |
| 独立 MCP 客户端询价和下单, CLI 挂起委托 | 浏览器经 SSE 自动显示对应请求摘要, 成交回执和 Fabric 挂起事件. |

内嵌页面已在桌面和窄屏浏览器加载. 验收完成后已销毁 `glassbox-verify`, 并核对实例目录及其 Docker 容器, 卷和网络均已清理.

## 4. 核验问题修复

- [x] 4.1 保留本地操作期间到达的 SSE 决策, 操作结束后更新泳道. 拒单回执显示业务原因和失败对象, 证据面板按决策显示已验证的披露字段.
- [x] 4.2 补齐域签发者换钥后的 T 域认证和本域主体凭证重签, 验证重试与新委托采购.
- [x] 4.3 为审计和订单提供历史游标分页, 验证超过 200 条时仍可查看全部记录.

隔离 Fabric 实例复验了报价后的风控和撤销拒绝, 并验证 IA, IB, IC 换钥恢复可以重试, B1 与 B2 可在新委托下成交. 前端 DOM 检查覆盖本地写操作期间的外部 SSE 更新和历史页保留. SQLite 回归测试验证决策与订单超过 200 条且有新写入时, 仍可按游标读到最旧记录.
