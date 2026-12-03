# project-task-interface Specification

## Purpose

开发者, 演示者和实验操作者可以在同一个仓库根目录发现并运行本项目公开的命令. 每个入口说明执行目标和前置条件, 保留所属模块的参数, 执行结果和可追溯的产物位置.

## Requirements

### Requirement: 从仓库根发现并执行公开项目命令
项目 SHALL 以根 `mise.toml` 注册全部公开任务, 涵盖六模块构建, 测试, 架构守卫, Fabric, 框架运维 (`fwctl`), 采购节点 (`procurement-node`), 独立 Agent (`agent:build`, `agent:doctor`, `agent:worker`, `agent:serve`), 前端 (`web:*`), 精简实验 (`experiment:*` 覆盖 `baseline` 与 `Exp-1` ~ `Exp-4`), 零 LLM 可启演示 (`demo:*`) 与规范维护 (`spec`), 并移除 `ledger:mcp`.

#### Scenario: 按工具核对可调用的操作

- **WHEN** 维护者在根目录运行 `mise tasks` 并对照各模块公开入口
- **THEN** `fwctl` 五个运维子命令 (`deploy`, `check`, `inspect`, `invoke`, `operation`) 均有对应任务且不再包含 `ledger:mcp`, Fabric 动作全部有 `fabric:*` 入口
- **AND** 提供 `procurement:*`, `agent:*`, 零 LLM 可启的 `demo:*` 及 `spec` 规范维护入口
- **AND** `procurement:issue-actor-token` 接收本域配置, 主体及私有输出文件路径, `web:api:generate` 从采购 OpenAPI 生成前端契约

#### Scenario: 调用方得到底层命令的真实结果

- **WHEN** 使用者运行 `mise run fw:inspect -- --help`, `mise run agent:doctor -- --help` 或向实验 CLI 传入不支持的实验编号
- **THEN** 帮助命令返回准确子命令说明, 非法实验编号返回带原因的非零退出状态, 含空格路径参数完整透传

### Requirement: 项目构建与验证可按环境独立执行
项目 SHALL 提供根 `build` 和 `test` 任务, 覆盖六模块 Go 构建 (`authregistry`, `fwctl`, `procurement-node`, `grad-agent`, `exp`) 与 `web/dist/`, 以及单测, `test:vet`, `test:arch`, `test:race`, `test:db` 与 Fabric 实机验收入口. 默认构建与离线测试 SHALL 在无 Docker 与无模型凭据的环境中完成.

#### Scenario: 选择本地验证或实机验收

- **WHEN** 开发者在无 Docker 与无模型凭据的根目录运行 `mise run build` 和 `mise run test`
- **THEN** 生成 `build/authregistry`, `build/fwctl`, `build/procurement-node`, `build/grad-agent`, `build/exp` 和 `web/dist/`, 六模块离线单测, `test:arch`, 前端单测及演示编排离线测试全部通过
- **AND** 数据库集成, Fabric 实机验收与浏览器回归各有显式独立入口

#### Scenario: 数据库与 Fabric 验收准确反映实际执行范围

- **WHEN** 开发者运行 `test:db` 或 `fabric:verify`
- **THEN** `test:db` SHALL 覆盖框架, 采购和实验基线的 PostgreSQL 测试, 并为测试使用独立数据库
- **AND** `fabric:verify` SHALL 要求两个实机验收实例路径均已设置, 缺少任一路径时以非零状态退出

### Requirement: 前端开发和校验任务完整映射

项目 SHALL 通过 `web:install` 按锁文件安装依赖, 并用 `web:dev`, `web:build`, `web:preview`, `web:typecheck`, `web:lint`, `web:test` 和 `web:test:browser` 公开前端脚本. `web:check` SHALL 汇总类型检查, 代码检查和单测. 预览和浏览器回归 SHALL 面向当前源码的构建产物.

#### Scenario: 从干净前端目录运行浏览器回归

- **WHEN** 使用者在根目录安装锁定的前端依赖, 在已具备 Chrome 或 Chromium 且尚无 `web/dist/` 的环境运行 `mise run web:test:browser`
- **THEN** 任务先构建当前前端, 随后运行浏览器回归并返回其结果
- **AND** `web:check` 可独立执行, 任一检查失败时返回非零状态

### Requirement: 实验参数和证据位置以仓库根为准
项目 SHALL 从根目录提供 `experiment:baseline`, `experiment:run`, `experiment:analyze` 和 `experiment:test`, 覆盖 C0/B0/B1 对照基线与精简四组实验 (`Exp-1` ~ `Exp-4`). 传入的相对实例, 原始记录与输出路径 SHALL 相对仓库根解析, 绝对路径指向调用者指定位置.

#### Scenario: 使用手册中的相对路径离线复算

- **WHEN** 使用者以 `experiment:analyze` 指定 `Exp-1` ~ `Exp-4`, 传入仓库相对 `--run-dir` 与 `--out`
- **THEN** 复算读取指定原始目录并只向派生目录写出结果, 原始文件摘要不变, `experiment:test` 串行通过全部实验测试

#### Scenario: 迁移任务定义后复核新运行的入口

- **WHEN** 基线或 `Exp-1` ~ `Exp-4` 记录运行入口与配置清单
- **THEN** 可从清单核对实际使用的根 `mise.toml`, 构建摘要与统一配置来源
