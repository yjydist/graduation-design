# Tasks

## 1. CLI 参数与实验配置扩展 (`internal/exp/run.go`, `cmd/grad/main.go`)

- [x] 1.1 在 `exp.Options` 与 `cmd/grad/main.go` 的 `grad exp` 命令中新增可选参数 `--samples` (默认 `20`, 控制 Exp-4 有效采样数) 与 `--revocation-rounds` (默认 `10`, 控制 Exp-3 撤销延迟轮次), 补充参数校验与默认值单测, 验证 `go test ./cmd/grad/... ./internal/exp/...` 通过.

## 2. Exp-2 安全边界回归补强 (`internal/exp/security.go`)

- [x] 2.1 在 `internal/exp/security.go` 中补充四类缺失安全回归: (1) `DOMAIN_AUTHORITY` 根授权模式权威更换失效与越权签发拒绝; (2) SD-JWT 自定义可选披露属性约束 (如 `department == "procurement"`) 放行与隐藏/不匹配拒绝; (3) MCP 令牌跨角色调用返回 `UNAUTHORIZED`; (4) 细化 `expired-quote` 与超额拒单的业务 `Reason` 校验, 并升级 `SG6: decision-audit` 同时核查放行与代表性拒绝用例均落入有效审计记录 (`!Allow`, `Code`, `RequestHash`, `ChainHash`), 验证 `go test ./internal/exp/...` 编译与离线测试通过.

## 3. Exp-3 动态撤权统计与边界加固 (`internal/exp/dynamic.go`)

- [x] 3.1 升级 `internal/exp/dynamic.go`: 使用 `options.RevocationRounds` (默认 10 轮) 实测 `RevokeGrant -> ChaincodeEvents -> 缓存失效拦截` 延迟, 对跨进程时间差增加防负值边界保护, 并导出汇总统计文件 `revocation_summary.csv` (`metric,rounds,mean_ms,p50_ms,p95_ms,max_ms,allowed_after_event`), 验证 `go test ./internal/exp/...` 通过.

## 4. Exp-4 公平磁盘存储, 分结果聚合与 1-8 跳同路径修复 (`internal/exp/performance.go`, `internal/procurement/delegation.go`)

- [x] 4.1 确认并按需补齐 1 跳直授 `B1` 的委托路径构造能力 (使 `depth == 1` 与 `2/4/8` 跳全部以 `B1` 执行 `quote.read` 并返回 `ALLOW`), 补充对应单测验证 `go test -race ./internal/procurement/...` 通过.
- [x] 4.2 重构 `internal/exp/performance.go`: 将 `C0`/`B0`/`B1`/`B2` 的业务与基线库统一改为临时目录中的真实磁盘 WAL SQLite 文件 (用完即清); 确保 `B2` 启用快照缓存, 静态验签缓存与 `(did, documentDigest)` DID 缓存并随事件联动失效; 将 `comparison.csv` 升级为按 `configuration,outcome,phase` 分开汇总 `ALLOW` 与 `POLICY_DENIED`; 统一 1/2/4/8 跳全部走 `B1` `ALLOW` 路径, 并按 `options.Samples` (默认 20) 丢弃预热样本后计算 `mean/p50/p95`.
- [x] 4.3 扩展 `internal/exp/report_test.go`, 覆盖分结果聚合 CSV 格式, `revocation_summary.csv` 统计计算, 统计边界与 1/2/4/8 同路径断言, 验证 `mise run build && mise run test` 全绿.

## 5. 文档同步与真链全套件复核

- [x] 5.1 同步更新 `experiments/README.md` 与 `experiments/实验计划.md`, 记录新增的 Exp-2 用例, Exp-3 `revocation_summary.csv`, Exp-4 `comparison.csv` `outcome` 列与磁盘 WAL / 同路径 / 20 样本配置及新 CLI 参数.
- [x] 5.2 在隔离临时实例上执行 `mise run exp -- --suite all --out .local/exp-harden-verify`, 核查 `summary.json`, `security.csv`, `revocation.csv`, `revocation_summary.csv`, `comparison.csv`, `depth.csv` 全部指标无异常, 确认临时实例已自动销毁.

## 6. 核验问题修正

- [x] 6.1 对齐实验产物与文档中的计时及采样口径. Exp-3 明确从客户端发起撤销请求计时. Exp-4 采集包含审计写入及 SQLite 提交的事务耗时, 并在 `summary.json` 和 Exp-4 CSV 中标明采样用途. 验证离线测试, 默认参数的真链全套件及低样本 Exp-4 冒烟运行, 确认临时实例清理.
- [x] 6.2 补齐 `RESOURCE_PREAUTH` 真链回归. 撤下 C 域资源权威后, 核查既有路径失效和旧权威新签发的根委托均被拒绝, 恢复后核查既有路径重新放行. 同步实验说明, 复跑离线测试与真链套件并确认实例清理.
