# 论文实验维护

## 目录结构

| 路径 | 说明 |
| --- | --- |
| `go.mod`, `go.sum` | 独立实验模块 (`grad/experiments`) 依赖声明与锁定. |
| `README.md` | 研究问题, 方法, 运行入口, 结果及需求追踪. |
| `TODO.md` | 基线和各实验的进度与退出条件. |
| `实验计划.md` | 共用对照, 采样和复现约定. |
| `验证用例.md` | 共用 F/S 用例及预期业务效果. |
| `cmd/exp/` | 统一实验 Cobra CLI, 负责 `baseline`, `run`, `analyze` 的参数解析和分派. |
| `harness/` | 共用实验底座, 提供环境装配, 上下文关联的网关观测, 请求核算, 参数化秘密扫描, 源码快照, 原子写入及可空 CSV 编解码. |
| `baseline/` | C0/B0/B1 采购基线驱动及其测试和运行说明. |
| `exp1_functional/`, `exp2_security/` | 功能闭环与通用性, 安全边界回归. |
| `exp3_dynamic/`, `exp4_performance/` | 动态授权与撤销窗口, 性能及开销对照. |

## 模块边界与工作流

- `experiments/` 是 六模块 Go 工作区 (`go.work`) 中的独立 Go 模块 (`grad/experiments`), 仅调用 `grad/protocol`, `grad/framework`, `grad/procurement`, `grad/agent` 的公开 API, 由 `arch_test.go` 禁止实验直接导入其他模块的内部包, 链码, `pgx/v5`, `fabric-protos-go-apiv2` 或 `google.golang.org/protobuf`.
- 用 [实验索引](README.md#实验索引)定位方法, 用例及现有驱动. 方法定义变量, 采样和失败判据. 增改用例时保留 F/S 编号, 核对[系统实现契约](../docs/IMPLEMENTATION.md).
- 实验通过框架和应用公开的网关观测, 可信上下文, Fabric 状态读取和原交易查询接口执行与取证. 需要额外观测点时在项目侧提供通用接口, 在实验侧解释事件, 配对结果和统计指标.
- 导出前扫描正式实验的行记录, 元数据和日志. 扫描发现敏感材料或无法完成时, 整轮记为失败.
- 在仓库根目录运行 `mise run experiment:test` 核对实验底座, 驱动与分析器 (按包串行执行 `go test -p 1 grad/experiments/...`). 执行前检查实验入口的配置和前置条件. 现场短跑用新的隔离实例目录, 端口和适用的独立数据库.
- 真实 LLM 实验复用独立 Agent 的 `.local/agent.yaml` 配置. 运行清单记录实际模型, 接口协议和服务地址.

## 正式实验制品

- 正式实验固定被测提交或构建. 清单记录项目构建, 实验驱动和方法快照, 以及实际实例, 配置和适用种子. runner 写入 `manifest.json`, `summary.json` 和 `cases.json`. 驱动保留各自的结构化观测与适用的 `driver-metadata.json`.
- 每次运行以新的运行 ID 写入编号目录的 `runs/<run-id>/`, 保留实例配置, 原始数据, 汇总和失败或缺测原因. 实验发现项目缺陷时, 保留该轮样本, 独立验证项目修复, 再用新构建和新运行 ID 复跑.
- 离线复算读取驱动记录的强类型 CSV/JSON, 派生汇总写入独立 `analysis/`. 记录缺失时保留对应的缺测原因, 解析或读取失败时报告文件及错误. 依据结构化用例分类复算状态. 历史记录, 引用的旧路径和源码快照保留原字节.
- 需要在线核对的轮次保留历史状态, 锚定内容及决策记录, 直至当轮核对完成.
- `result.md` 记录实际配置, 样本量, 结果, 异常, 结论和适用范围. 图保存在 `figures/`. 每张表和图注明运行 ID, 并链接可复算的原始文件.
