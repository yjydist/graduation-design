# Proposal

## Why

代码审计显示, 虽然 `grad exp` 已能在真实 Fabric SmartBFT 临时实例上运行 `Exp-1` 至 `Exp-4`, 但实验脚本仍存在影响论文数据可信度的方法学缺陷: `Exp-2` 全部安全用例仅覆盖 `RESOURCE_PREAUTH` 模式, 缺少 `DOMAIN_AUTHORITY` 负面用例, 业务拒因精细断言, 拒绝决策审计核查与 MCP 越权测试; `Exp-3` 撤销延迟仅测 3 轮且跨进程时间戳直接相减缺乏防时钟漂移保护与汇总统计; `Exp-4` 在四配置对照中使用 `:memory:` SQLite 剥离了磁盘 WAL 落盘开销, 将 `ALLOW` (P1 写订单) 与 `POLICY_DENIED` (P2 拒单) 混在一起统计均值/P95, 样本仅 5-12 个导致 P95 退化为最大值, 且 `depth=1` 跳数用例误用了 `A1` 的 `POLICY_DENIED` 拒绝路径而与 2/4/8 跳的 `B1` `ALLOW` 路径不可比. 本变更在保持 `grad exp` 轻量化与单机快速可复现的前提下, 一次性补齐上述实验严谨性缺陷, 使导出的 CSV 与 `summary.json` 可直接支撑论文第 5 章实证评估.

## What Changes

- **Exp-2 安全边界回归补强 (`internal/exp/security.go`)**:
  - 补充双模式根授权回归. `DOMAIN_AUTHORITY` 更换发起域权威, `RESOURCE_PREAUTH` 撤下资源域权威, 两者均校验既有路径失效以及旧权威签发新根委托被拒.
  - 补充 SD-JWT 自定义可选披露属性约束放行与拒绝用例, 以及 MCP 令牌跨角色越权调用返回 `UNAUTHORIZED` 用例.
  - 细化业务拒因断言 (验证过期报价与超额拒单除规范码外均产出精确业务 `reason`), 并在 `SG6: decision-audit` 中同时校验代表性放行与拒绝用例均已落入可追溯审计记录 (`requestHash`, `chainHash`, 决策码一致).
- **Exp-3 动态撤权收敛统计加固 (`internal/exp/dynamic.go`)**:
  - 将 `RevokeGrant -> ChaincodeEvents -> 缓存失效拦截` 实测轮次由 3 轮提升至可配置默认 10 轮 (支持参数覆盖以便快速调试), 并新增汇总统计 CSV (`revocation_summary.csv`, 含 `rounds`, `mean`, `p50`, `p95`, `max` 与 `zero_allowed_after_event`).
  - 以客户端发起撤销管理请求为端到端计时起点, 分别记录收到提交确认, 网关观测到失效事件及下单被拒的耗时, 并对跨进程时间差做非负保护.
- **Exp-4 性能对照与深度扩展方法学修正 (`internal/exp/performance.go`, `cmd/grad/main.go`)**:
  - 全部对比组 (`C0`, `B0`, `B1`, `B2`) 改用临时目录中的真实磁盘 WAL SQLite 文件替代 `:memory:`, 保持与真实网关持久化一致的事务落盘语义; 同时确保 `B2` 显式启用 `(did, documentDigest)` 内容寻址 DID 缓存并验证热路径命中, 使 `crypto_ms` 与 `state_ms` 拆分真实准确.
  - 在 `comparison.csv` 中将 `P1 (ALLOW)` 与 `P2 (POLICY_DENIED)` 拆开统计 (按 `configuration, outcome, phase` 聚合), 禁止把写库成功路径与早退拒绝路径混算均值与 P95.
  - 修复 `depth.csv` 中 `depth=1` 路径不一致硬伤: 使 1/2/4/8 跳全部以 `B1` 走完全相同的 `ALLOW` 询价路径 (1 跳由根签发者直接授予 `B1` 叶子委托, 满足 `role == "buyer"` 策略), 消除路径混杂.
  - 记录包含审计写入与 SQLite 提交的事务耗时. 论文采样每配置每结果及每跳数至少各取 20 个预热后有效样本, 并在产物中将低于该下限的运行标为 `smoke`.
- **实验单元测试与文档同步 (`internal/exp/report_test.go`, `experiments/`)**:
  - 补齐 `internal/exp/report_test.go` 对分结果聚合, 1/2/4/8 同路径断言, 统计函数边界与 `revocation_summary.csv` 结构的离线单测.
  - 同步更新 `experiments/README.md` 与 `experiments/实验计划.md` 中新增字段, 样本量说明与可复现命令.

## Capabilities

### New Capabilities

### Modified Capabilities
- `reproducible-procurement-experiments`: 加固 Exp-2/Exp-3/Exp-4 的覆盖面, 公平对照与统计方法学 (补双模式根授权/SD-JWT 属性/MCP 越权/拒绝审计校验, 提升 Exp-3 撤权轮次与汇总, 修正 Exp-4 磁盘 WAL 持久化, 分结果统计, 1-8 跳同 `ALLOW` 路径与统计有效样本量).

## Impact

- **受影响代码**: `internal/exp/` (实验执行与产物), `cmd/grad/main.go` (采样参数), SQLite 存储与网关的进程内结果 (提交计时).
- **文档**: 更新 `experiments/README.md` 与 `experiments/实验计划.md`.
