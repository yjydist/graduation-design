# Tasks

## 1. 通用实验底座 `experiments/harness` 与架构守卫升级

- [x] 1.1 重构 `experiments/harness`: 移除 `scan.go` 中硬编码的实验专有文件名清单改为调用方传入 `ScanProfile`, 复用 `protocol` 解析 SD-JWT 披露 (替代手写 `~` 拆分), 抽出统一的上下文驱动 `GatewayObserver` 与可空 CSV 编解码辅助函数, 统一跳过扩展名清单供编排器复用, 并运行 `go test -race grad/experiments/harness/...` 验证全部底座单测通过
- [x] 1.2 扩展 `experiments/arch_test.go` 静态禁止实验包直接导入 `github.com/jackc/pgx/v5`, `github.com/hyperledger/fabric-protos-go-apiv2` 与 `google.golang.org/protobuf`, 并补充对应正反规则引擎测试用例 (`TestExperimentsImportRulesEngine`)

## 2. 迁移 `experiments/baseline` 至平台公开接口

- [x] 2.1 重构 `experiments/baseline`: 将 10+ 条直查 `decisions`/`challenges`/`orders`/`quotes`/`business_keys`/`catalog_prices`/`trusted_contexts` 的原始 SQL 替换为平台公开观测与 `UpdateContext` 接口 (删除 `httptest` 绕道), 统一采用 `harness.RequestAccounting`, `harness.NewRunID`, `harness.BuildSourceSnapshot` 与上下文驱动 `GatewayObserver` (消除闭包 `active` 共享变量与硬编码协议字符串/价格), 重命名晦涩 1-2 字母字段并理顺 `Run()` 延迟保存路径, 运行 `go test -race grad/experiments/baseline/...` 与 `go test -tags=db grad/experiments/baseline/...` 验证通过

## 3. 将 `e1` 与 `e6` 提升为高内聚库包并消灭重复与吞错

- [x] 3.1 建立 `experiments/e1` 库包 (`schema.go`, `driver.go`, `analyze.go`) 并保留极薄 `experiments/e1/driver/main.go`: 用 `ledger.DecodeBlock`/`ParseWrites` 与平台只读观测 API 替代全部原始 SQL 与手写 Fabric Protobuf 解码, 复用 `bootstrap.BuildWallet` 与 `protocol.ParseCompactJWS`, 移除 `e1Trial` 的 `ctx` 字段与 `stage == "F06"` 隐式中间件副作用, 用结构化 `CaseCategory`/`BlockedByCase` 取代 `isUpstreamCascadeError` 英文子串匹配, 修复 `absent()` 与 `analyze` 中所有静默吞错, 运行 `go test -race grad/experiments/e1/...` 验证驱动与离线复算单测通过
- [x] 3.2 建立 `experiments/e6` 库包 (`schema.go`, `driver.go`, `analyze.go`) 并保留极薄 `experiments/e6/driver/main.go`: 将 1308 行单文件按职责拆解为清晰模块, 用平台公开观测 API 替代 `fabric_version`/`decisions` 原始 SQL 与 `httptest` 绕道, 统一采用 `harness.RequestAccounting` 与共享可空 CSV 编解码, 修复 `enrichProbeRecords()` 与 `json.Marshal` 静默丢错, 运行 `go test -race grad/experiments/e6/...` 验证通过

## 4. 抽出 `experiments/runner` 并瘦身 `experiments/cmd/exp`

- [x] 4.1 抽出 `experiments/runner` 合并 `executeE1Run` 与 `executeE6Run` 的重复构建, 网络启停 (统一经 `harness.FabricNetworkCmd`), 强类型清单/汇总写入与扫描逻辑 (消除两处进程无类型 `map[string]any` 合并与 `WriteJSON`/`TeardownFabric` 错误丢弃), 将 `experiments/cmd/exp` 瘦身为薄 Cobra CLI 入口并按实验拆分选项与汇总结构体
- [x] 4.2 从 `experiments/go.mod` 清理 `pgx/v5`, `fabric-protos-go-apiv2` 与 `google.golang.org/protobuf` 直接依赖 (`go mod tidy`), 同步更新 `experiments/AGENTS.md`, 运行 `mise run test:arch`, `mise run experiment:build`, `mise run experiment:test` 与 `mise run test:vet` 确认全量架构守卫与实验回归通过
- [x] 4.3 修正核验发现: 校验 E6 原始记录的运行 ID, 核对 E1 每种模式下计划用例的模型轨迹与 F16 的结构化负向对照, 复用协议层 SD-JWT 拆包, 在复算表添加原始记录链接, 同步分析版本说明并回归验证
