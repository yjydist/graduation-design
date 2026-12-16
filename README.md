# 基于区块链的智能体跨域认证与委托授权

A 想把选品交给 B 提供的智能体, 又要让供应商 C 能核对它到底获准做什么. 演示只运行一个智能体 B1. A1 代表采购方签发委托, B0 负责把权限转授给 B1. T 认证各域的签发资格, C 在每次访问时检查身份, 委托状态和业务策略.

通用框架处理认证, 委托与准入. 场景装配选择采购处理器, Fabric 账本, SQLite 存储和 OPA 策略. 订单为模拟交易, 限制针对单笔金额. 见 [系统设计](docs/DESIGN.md) 和 [接口契约](docs/IMPLEMENTATION.md).

## 构建和离线验证

```sh
mise run build
mise run test
```

根 `go.mod` 要求 Go 1.27.5, 构建 `build/grad` 与 Linux arm64 的 `build/authregistry`. 离线测试使用模拟 Fabric 账本和 SQLite. 已安装 Node 时可用 `mise run test && node --test internal/web/demo.test.mjs` 连续验证 Go 实现, 包依赖边界和前端交互. 构建和 Go 单测不要求 Node 或模型. 真链演示需要 arm64 主机与 Docker Compose, 初次启动会准备 Fabric 3.1.5 工具和镜像.

## 三域演示

```sh
mise run demo
```

该命令先构建, 再执行 `./build/grad up --open`. 默认启动或恢复持久实例 `demo`, 四个域和控制台就绪后用默认浏览器打开本机操作会话. 指定其他实例可用 `mise run demo -- --name demo2`. 再次运行会保留钱包和审计历史. 打开页面不会自动下单或调用模型. 没有模型时可直接运行三种预设.

### 模型采购

在启动前设置以下环境变量, 或将相同的三项写入仓库根目录的本地 `.env`. 示例均为占位值, 不要提交密钥. 环境变量优先. B 在基础地址后追加 `/chat/completions`, 使用支持函数调用的兼容接口.

```sh
export LLM_BASE_URL='https://example.invalid/v1'
export LLM_MODEL='<模型名>'
export LLM_API_KEY='<本地密钥>'
mise run demo
```

使用 `.env` 时直接写入以下三行, 省略 `export`. B 域启动时读取配置, 修改后需重启. 进程中已设置的键即使为空也优先, 文件内重复键取首次赋值. 若需读取的文件超过 1 MiB, 配置整体不可用.

```dotenv
LLM_BASE_URL=https://example.invalid/v1
LLM_MODEL=<模型名>
LLM_API_KEY=<本地密钥>
```

1. 首页选择"模型采购", 保留目标"在授权额度内采购 1 台显示器, 优先选择分辨率较高的商品.", 单笔授权 1000 元, 点击"授权并采购".
2. 保持目标不变, 把授权改为 1300 元并重新发起. 对照 B1 的目录查询, 选品, 询价和 C 的订单回执. P1 为 800 元, P2 为 1200 元. 模型可自行停止, 不保证选择特定商品.
3. 如果登记委托期间另一页启动了采购, 本页会提示"委托已登记, 采购尚未启动". 等实例空闲后, 保持原授权模式和额度, 点击"用当前委托启动". 页面不会自动启动或重新登记.
4. "取消运行"停止后续调用. 已成交的订单保留, 即使取消回执晚于另一轮的状态到达, 本页仍会同时显示取消和成交. 启动回执中断后, 本页查到原采购仍在运行时可继续取消. 整页刷新后只可回看. 模型不可用时单独报告, 不自动运行预设.
5. 如果启动回执中断, 运行终态未知或订单待核对, 先在"审计"中查原任务, 按已有报价和请求摘要核对订单. 无法排除已下单时, 页面禁用"用当前委托重试", 仍可另建任务. 确认未下单或下单被拒后, 可在原授权设置下手动重试.

### 无需模型的预设

选择"资源方预授权"或"采购方权威授权", 再选以下场景. 点"一键演练"完整运行, 或用"逐步执行"讲解每一步. 每次新演练独立创建任务, 额度固定为 1000 元.

| 场景 | 应核对的 C 域证据 |
| --- | --- |
| 正常采购 | P1 报价和 800 元订单, 决策为 `ALLOW`. |
| 超额采购 | P2 可以询价, 下单被 `POLICY_DENIED` 拒绝, 原因为 `AMOUNT_LIMIT_EXCEEDED`. |
| 询价后撤权 | 撤销 A1 到 B0 的委托, 等待 C 观测到对应登记事件. B1 用原 P1 报价下单, 返回 `ANCESTOR_INACTIVE`, `REVOKED` 和该父委托 ID. |

选中时间线步骤查看披露字段, 摘要, 耗时和回执. 报价有效期 30 秒, 超时后重新演练. "信任与授权"可查看委托树, 调整风控及管理身份. "审计"可查决策, 订单与 Fabric 事件.

### 实例管理

在无桌面环境或浏览器未打开时, 服务仍会运行. 执行 `./build/grad console --name demo` 获取含操作凭据的地址, 仅在同一台机器的浏览器中打开, 请勿分享. 使用命名实例时替换命令中的 `demo`. 普通 `./build/grad up` 只显示只读入口和手动命令. 临时实例没有控制台, 不能使用 `--open`.

运行中的服务继续使用启动时的程序和模型配置. 更新旧服务或修改配置后, 先执行 `./build/grad down --name demo`, 再执行 `mise run demo`. 命名实例重启时为两条命令分别指定相同实例名.

以下命令分别用于盘点实例, 另行演练两种根授权, 查询记录和停机.

```sh
./build/grad ps
./build/grad scenario run
./build/grad inspect
./build/grad down
```

`up` 和 `down` 默认使用 `demo`, 支持用 `--name` 指定其他实例. 实例数据位于 `.local/instances/<name>/`. `down` 保留账本和钱包, `destroy --name <name>` 必须显式指定实例, 将删除账本卷和钱包. 验证请使用 `./build/grad up --ephemeral`, 完成后清理临时实例.

`grad inspect` 从 A 域钱包分页读取业务任务并核对链上状态. `scenario fault` 输出的容错探针只在账本登记, 可按交易输出的任务 ID 调用链码 `Read(task/<id>)`. `grad risk get` 读取 C 的本地等级, 没有记录时为 `NORMAL`, 不能据此确认任务存在.

Docker 资源按工作区隔离. `grad ps` 的 `HTTP` 列报告域服务状态, `RUNNING` 和 `CONTAINERS` 分别统计运行中和全部容器. 探测超时显示 `timeout`, 部分端口可用显示 `partial`, 已响应但未就绪显示 `not-ready`. 已有元数据损坏或端口越界显示 `invalid-metadata`, 保留原目录待恢复. `grad ps` 将缺少归属的旧实例显示为 `unowned`. 操作命令会拒绝未归属的实例. 同名的不同分配分别盘点, 清理临时资源时保留当前命名实例. 实例目录缺少 `instance.json` 时, `grad ps` 显示 `missing-metadata`, 临时属性显示为 `-`. 即使没有 Docker 资源, `clean` 和 `destroy` 也会报告错误并保留目录. 请先恢复该分配的原元数据. 已部署实例缺少 `data/t.db` 或 `registry/root.json` 时应从该实例的备份恢复原文件. 旧实例元数据缺少 `buyers` 时不会自动迁移, 使用原版 CLI 管理原数据. 使用当前版本可另选实例名, 如 `./build/grad up --name demo-new`.

链码构建使用 `-trimpath -buildvcs=false` 去除本机构建路径和 Git 版本戳. 首次切换构建方式可能需要升级既有副本. 已部署实例的链码副本缺失, 执行权限异常或内容与当前构建不一致时, 先运行 `./build/grad down --name <name>`, 再运行 `./build/grad up --name <name> --upgrade-chaincode`. 分域前台进程需先退出. 更新复用原账本和钱包. 此操作不转换钱包格式. 曾用旧版整域重签并保存布尔型 `reissued/` 标记的实例应保留原分配并用原版本管理, 新版另选实例名.

默认服务进程为四个域分别监听回环端口. 若要在同一账本上验证进程隔离, 先结束该实例的 `grad serve` 进程并保持 Fabric 运行. 例如对本次启动的 `demo`, 核对 `.local/instances/demo/serve.pid` 对应的命令后向该 PID 发送 `TERM`. 然后在四个终端各运行一行.

```sh
./build/grad serve --name demo --domain T
./build/grad serve --name demo --domain A
./build/grad serve --name demo --domain B
./build/grad serve --name demo --domain C
```

四个域的 `GET /health` 均返回 200 后, 可执行 `./build/grad scenario run --name demo`. 分域运行结束后, 在四个终端按 Ctrl-C, 再用 `grad down` 停止该实例的 Fabric. 分域进程运行期间, 停止, 销毁和升级命令会提示先退出这些进程.

### 实验与清理

```sh
mise run exp -- --suite all --out .local/exp-verify
```

手动验证结束后, 只对本次 `up --ephemeral` 输出的实例执行 `./build/grad destroy --name <instance>`. `grad exp` 默认自行清理. `grad clean --ephemeral` 批量清理本工作区所有托管临时实例, 包括 `--keep-instance` 保留的现场, 不用于单次验证收尾.

| 入口 | 内容 |
| --- | --- |
| [任务书](毕设要求.md) | R1-R5 研究问题和具体任务. |
| [系统设计](docs/DESIGN.md) | 架构, 信任边界与 R1-R5 追踪. |
| [实现契约](docs/IMPLEMENTATION.md) | 链码, 协议, HTTP 与审计. |
| [实验](experiments/README.md) | Exp-1 至 Exp-4 和输出文件. |
| [Fabric 运维](infra/fabric/README.md) | 隔离实例和 SmartBFT 验证. |
