# Design

## Context

动机见 [proposal.md](proposal.md). `decouple-and-harden-auth-framework` 已补齐协议核 DID 内容寻址缓存, SD-JWT `Disclosed` 约束透出, 同报价消费唯一约束与 `DOMAIN_AUTHORITY` 链码校验; 当前 `internal/exp/` 虽已跑通真链四组套件, 但残留若干影响论文第 5 章实证说服力的方法学问题 (`Exp-2` 覆盖偏单模式且未核对拒绝审计, `Exp-3` 仅 3 轮无汇总, `Exp-4` 用 `:memory:` SQLite, 混算 ALLOW/DENY, 样本仅 5-12 个且 `depth=1` 误走 `POLICY_DENIED` 路径).

## Goals / Non-Goals

**Goals:**
- 修复 `Exp-2`, `Exp-3`, `Exp-4` 中全部已确认的方法学硬伤, 使实验数据在对比公平性, 统计显著性与覆盖完整性上可经受严格评审.
- 保持单机执行轻量与快速可控: 默认参数下 `Exp-1` 至 `Exp-4` 仍可在单台开发机较短时间内完整跑完, 并允许通过可选 CLI 参数调小样本用于快速冒烟调试.

**Non-Goals:**
- 不引入外部压测工具 (如 JMeter/k6), 多机分布式压测编排或复杂统计分析库.
- 不改动核心协议, 链码, 通用框架或 Fabric 通道拓扑的语义.

## Decisions

### 1. Exp-2 补齐双模式, 自定义属性约束, MCP 越权与拒绝审计校验 (`internal/exp/security.go`)
- **决策**:
  - 保留全部现有 SG1-SG6 用例, 新增 4 类关键回归:
    1. **双模式根授权用例 (SG1/SG4)**. 验证两种模式下既有路径先正常放行. `DOMAIN_AUTHORITY` 通过 `SetDomainAuthority` 更换 A 域采购权威. `RESOURCE_PREAUTH` 撤下 C 域资源权威, 等待网关失效事件后验证旧路径被拒, 并在既有任务上直接验证旧权威签发新根委托被拒. 恢复 C 域权威并等待事件后, 同一路径应重新放行.
    2. **SD-JWT 自定义披露属性约束用例 (SG1/SG3)**: 在委托约束中加入自定义属性 (如 `department == "procurement"`), 验证披露匹配值时放行, 隐藏或不匹配时返回 `POLICY_DENIED`.
    3. **MCP 跨角色越权用例 (SG1/SG2)**: 使用 B1 的 Bearer Token 经真实 HTTP 调用 A 节点 `/mcp` 或尝试调用 `delegate_grant`, 断言返回 `UNAUTHORIZED`.
    4. **业务拒因精细核查与拒绝审计全链路校验 (SG5/SG6)**: 对 `expired-quote` 与超额拒单除校验规范码外同步校验结构化 `Decision.Reason` (`QUOTE_EXPIRED` / `AMOUNT_LIMIT_EXCEEDED`); 在 `SG6: decision-audit` 中核查 `AuditDecisions` 同时包含代表性 `ALLOW` 与多类 `DENY` 审计记录 (检查 `Allow == false`, `Code`, `RequestHash`, `ChainHash` 均有效).
- **理由**: 全部复用现有 `Scene` 与 `mcp` 公开接口, 增加代码量很小 (约 100 行), 即可彻底消除 Exp-2 的覆盖盲区.

### 2. Exp-3 提升撤权统计轮次与时钟边界防护 (`internal/exp/dynamic.go`)
- **决策**:
  - 在 `exp.Options` 中增加 `RevocationRounds` (默认 `10`, CLI 暴露 `--revocation-rounds`, 最小值 1).
  - 每轮继续严格执行 `cache warmup (CacheHit == true)` -> `GrantStatus(Revoked)` -> `GET /events` 等待事件 -> 凭 `G2` 下单断言 `ANCESTOR_INACTIVE` 与零成交订单.
  - 客户端在调用 `GrantStatus(Revoked)` 前开始计时. `request_to_confirmation_ms` 计至该调用返回, `request_to_event_ms` 计至 C 网关记录事件, `request_to_deny_ms` 计至下一次下单返回拒绝. 这些指标均包括转发和提交前登记查询.
  - 对跨进程墙钟差 `request_to_event_ms` 与 `event_after_confirmation_ms` 做 `max(0, delta)` 保护. `revocation_summary.csv` 按这四个指标输出 `metric,rounds,mean_ms,p50_ms,p95_ms,max_ms,allowed_after_event`.
- **理由**: 10 轮实测在本地 SmartBFT 上仅需约 10-15 秒, 足以产出有说服力的分布统计而不拖慢整体复现.

### 3. Exp-4 公平磁盘 WAL 存储, 分结果聚合, 1-8 跳同路径与充分样本 (`internal/exp/performance.go`)
- **决策**:
  - **统一磁盘 WAL SQLite**: 为 `C0`, `B0`, `B1`, `B2` 每组分别在 `os.MkdirTemp("", "grad-exp4-*")` 下创建临时文件库 (如 `c0.db`, `b0.db`, `b1.db`, `b2.db`, 测试结束即清理), `C0` 的 `baseline_registry` 同样落盘并使用 `WAL` 模式, 消除 `:memory:` 与磁盘落盘的失真对照.
  - **显式对齐缓存变量**: `B0`/`B1` 关闭快照缓存, 验签缓存与 DID 缓存 (或清晰固定对比变量); `B2` 同时启用原生事件快照缓存 + `SignatureCache` + `(did, documentDigest)` `DIDCache` 并在 `RegistryChanged` 失效时联动清理, 真实反映论文 R3 轻量化优化收益.
  - **拆开 `ALLOW` 与 `POLICY_DENIED` 聚合**: `comparison.csv` 将 `P1 (ALLOW)` 与 `P2 (POLICY_DENIED)` 拆成独立分组统计, 列为 `configuration,outcome,phase,samples,mean_ms,p50_ms,p95_ms,sampling_mode`.
  - **测量完整事务**: 在 SQLite 存储返回进程内结果前测量整个事务, 覆盖写入审计和 `COMMIT`. `performance_samples.csv` 使用 `committed_transaction_ms`, `comparison.csv` 使用 `committed_transaction` 阶段. 审计决定记录自身写入前的计时, 完整事务耗时随进程内结果返回.
  - **修复 `depth=1` 路径不一致**: 1/2/4/8 跳全部由 `B1` 执行 `quote.read` 并断言 `ALLOW`. 对于 `depth=1`, 路径直接由 `C0` (`RESOURCE_PREAUTH` 根签发者) 签发 1 跳叶子委托 `G0` 给 `B1` (需在 `CreatePath` 或实验构造辅助中支持 `depth == 1` 直授目标 `target`, 保证 `B1` 的 `role == "buyer"` 通过 OPA 策略), 使 1/2/4/8 跳走完全相同的验签 + 链码快照 + OPA + 写报价单路径!
  - **提升有效样本量**: 在 `exp.Options` 中增加 `Samples` (默认 `20`, CLI 暴露 `--samples`), `paired()` 每组预热 2 轮丢弃后再采样 `Samples` 轮 (即 `ALLOW` 与 `POLICY_DENIED` 各 `20` 样本), `depth` 每跳数预热 2 轮丢弃后再采样 `Samples` 次 (各 `20` 样本). 20 个样本下 `Ceil(20 * 0.95) = 19` 不再退化为绝对最大值, 同时全套 Exp-4 在本地仍可在约 30-60 秒内完成.
  - **标明采样用途**: 每组和每跳数至少 20 个有效样本时标为 `paper`, 否则标为 `smoke`. 采样用途写入 `summary.json` 的 Exp-4 条目和每张 Exp-4 CSV 的 `sampling_mode` 列.

## Risks / Trade-offs

- **[Risk] `depth == 1` 若直接复用现有 `CreatePath(..., depth=1, target="B1")` 可能与现有 `CreatePath` 假设首跳必给 `A1` 冲突** -> **Mitigation**: 检查 `internal/procurement/delegation.go` 中 `CreatePath` 的 `depth == 1` 逻辑: 若仅实验需要 1 跳直授 `B1`, 在 `CreatePath` 清晰支持 `depth == 1` 时根直接授予 `target` (当 `target` 指定为 `B1` 时) 并补充单测, 避免破坏已有 `depth >= 2` 拓扑.
- **[Risk] `comparison.csv` 新增 `outcome` 和 `sampling_mode` 列会改变原 6 列格式** -> **Mitigation**: 对照实验计划使用本变更重新生成的 CSV, 按列名读取.
