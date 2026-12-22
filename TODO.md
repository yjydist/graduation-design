# 项目进度

## 交付范围

聚焦 A 如何授权第三方服务商 B 的一个智能体 B1 访问 C. 通用框架通过端口接入业务与底座. 原型使用 Fabric, T 与 A/B/C, 两种根授权, 单笔限额, 询价与模拟订单. 第二买家仅用于身份对照与改派实验.

## 系统实现

- [x] 单 Go 模块编译, 离线测试和包依赖守卫.
- [x] 用非采购业务验证框架准入与审计. 模型演示和确定性实验都经 B 的钱包访问 C 网关.
- [x] 同一前台进程内保留四域独立钱包, DID 与挑战准入 HTTP. 每次演示独立引导, 退出回收本次分配.
- [x] 分开无钱包采购客户端与域节点. 用四项存储操作验证通用准入, 以独立网关和订单库验证实验隔离.
- [x] 完成[运行环境](openspec/changes/archive/2026-12-22-trim-runtime-metadata/verification.md), [单任务检视](openspec/changes/archive/2026-12-22-focus-task-inspection/verification.md), [管理审计](openspec/changes/archive/2026-12-22-unify-management-audit/verification.md)与[成交核对](openspec/changes/archive/2026-12-22-centralize-order-evidence/verification.md)精简. 验证命令行, 浏览器和[四组真链回归](experiments/README.md#精简后的回归验证).
- [x] 依次完成[前台会话](openspec/changes/archive/2026-12-22-run-foreground-fabric-sessions/verification.md), [按域签名与委托](openspec/changes/archive/2026-12-22-simplify-session-coordination/verification.md)和[单一模型演示](openspec/changes/archive/2026-12-22-streamline-agent-demo/verification.md). 核对两种授权下的采购结果, 一键启动, 浏览器干预和[四组完整回归](experiments/README.md#前台会话回归).
- [x] 依次完成[管理身份与场景策略解耦](openspec/changes/archive/2026-12-22-isolate-management-and-domain-policy/verification.md), [定向查账与动态期限](openspec/changes/archive/2026-12-22-focus-audit-and-verify-grant-expiry/verification.md)和[演示服务端核对](openspec/changes/archive/2026-12-22-consolidate-demo-verdict/verification.md). 验证 [R4 到期边界](experiments/README.md#r4-动态期限补充验证), 一键启动, 订单响应丢失及退出回收.

## 论文实验与写作

- [x] 运行并复核 Exp-1 至 Exp-4 真链证据. 见 [正式证据索引](experiments/README.md#正式证据索引).
- [x] 核对受控模型 Exp-1, 自主选品, 主动停止和服务不可用. 保留两次未完成工具调用的失败记录及历史报价过期记录.
- [x] 将实验方法和经核对的数据写入 [论文草稿](paper/thesis.md#第-5-章-原型系统实现与实验评估).
- [ ] 完成论文其余正文, 摘要与结论, 逐项区分受控模型调用和自主决策的证据范围.
- [ ] 核对 R1-R5, 图表来源, 参考文献与重复率. 见 [需求追踪](docs/DESIGN.md#r1-r5-需求追踪总表).
