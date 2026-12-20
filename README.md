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

该命令先构建, 再执行 `./build/grad up --open`. 每个工作区只有一个持久演示 `demo`. T/A/B/C 的身份和凭证就绪后, 默认浏览器打开本机控制台. 首次进入时任务列表为空, 打开页面不会下单或调用模型. 没有模型时可直接运行三种预设. 重复启动保留原有钱包, 账本, 订单和审计历史.

无桌面环境或浏览器未打开时, 就绪的服务仍会运行. 执行 `./build/grad console` 获取含操作凭据的地址, 仅在同一台机器的浏览器中打开, 请勿分享. 单独执行 `./build/grad up` 不打开浏览器, 摘要中的控制台地址只供查看.

### 停机与重置

**保留数据**时用 `./build/grad down` 停机, 下次执行 `mise run demo` 继续使用. 运行中的服务沿用启动时的程序和模型配置, 修改后需停机再开.

**从零重建**会永久删除本工作区的演示钱包, 账本, 订单和审计历史. 确认可以丢弃这些数据后, 在仓库根目录依次执行以下命令.

```sh
mise run clean && mise run demo
```

`clean` 可直接停止托管进程, 回收演示容器, 网络, 卷和本地运行材料. 无需先停机或修复损坏的演示元数据. 它通过 Go 运行独立的清理入口, 需要可用的 Docker 服务, Docker CLI 和系统 `ps`, 无需应用或链码编译成功. 清理中断或复查失败时, 按报错解决阻塞后重复执行 `mise run clean`. 成功后再启动会生成新的根密钥和操作凭据, 旧页面不能操作新演示.

演示独占 `.local/demo/<工作区标识>/`. 启动不复用旧的 `.local/instances/demo/`. 仅当旧目录中的 `instance.json` 和 `network.env` 能共同确认其属于本工作区的持久演示时, 重置才删除该旧目录. 两份记录均确认属于旧临时实例且分配 ID 匹配时, 重置会保留其目录和托管进程. 如果重置报告旧服务的路径无法确认, 请核实报错中的 PID, 在原工作区停止该服务后重试. 若 Docker 将同一旧临时分配标为持久, 重置会在删除前中止. 请核对报错中的资源, 分配 ID 和 `io.grad.ephemeral` 标签后再重试. 重置保留 `.env`, 共享工具和镜像, 其他历史命名实例, 临时验证实例和独立实验报告.

旧演示的父目录 `.local/instances/` 可以单独挂载. `clean` 在同一挂载内使用 `.local/instances/.demo-reset-<工作区标识>/` 暂存已核实的旧演示, 中断后可重试. 不要在该位置存放报告. 如果待删目录本身或其子目录挂载了其他卷, `clean` 会在停机前报告挂载路径并退出. 请先确认数据位置, 解除挂载后再重试. 重置期间请保持挂载关系不变.

如果运行中的演示目录丢失, `up` 会在创建新分配前检查前台锁. 若有前台分域服务, 先在对应的 `grad serve` 终端按 Ctrl-C 退出. 对于残留的托管服务, `up` 和 `down` 会报告 PID. 要保留数据, 请先恢复同一分配的原目录. 如果已部署的链码副本与当前构建不符, 或原根记录和钱包无法核对, 需要保留历史时请恢复同一分配的原始材料和匹配的程序. 不再支持在原账本上升级链码. 可以放弃历史时再重置.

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

### 命令行演练与盘点

演示启动后, 可依次盘点实例, 用两种根授权分别创建任务并演练, 最后查询记录.

```sh
./build/grad ps
./build/grad scenario run
./build/grad inspect
```

`grad inspect` 从 A 域钱包分页读取业务任务并核对链上状态. `scenario fault` 输出的容错探针只在账本登记, 可按交易输出的任务 ID 调用链码 `Read(task/<id>)`. `grad risk get` 读取 C 的本地等级, 没有记录时为 `NORMAL`, 不能据此确认任务存在.

`grad ps` 只盘点, 不删除数据. `HTTP` 列报告域服务状态, `EPHEMERAL` 标记临时实例, `RUNNING` 和 `CONTAINERS` 分别统计运行中和全部容器. 元数据缺失显示 `missing-metadata`, 损坏或端口越界显示 `invalid-metadata`. 找不到对应本地分配的 Docker 资源显示 `orphaned`.

### 独立临时验证

执行 `./build/grad up --ephemeral` 创建独立实例. 以下命令中的 `<临时实例>` 替换为本次启动摘要中的名称. 确认验证结束后再执行最后一行, 它会删除该临时分配的容器, 网络, 卷和本地目录.

```sh
./build/grad scenario run --name <临时实例>
./build/grad scenario fault --name <临时实例>
./build/grad destroy --name <临时实例>
```

临时实例使用 `.local/instances/<临时实例>/`, 没有控制台, 不能使用 `--open`. 需要保留现场时可用 `./build/grad down --name <临时实例>` 停机, 再用 `./build/grad up --ephemeral --name <临时实例>` 恢复. 定向销毁只接受可核对的临时分配. 遇到归属冲突时, 用 `./build/grad ps` 核对残留资源, 恢复同一分配的原始 `instance.json` 和 `network.env` 后再操作. 目录丢失但仍有托管进程或 Docker 资源时, `down` 会报错并保留现场.

### 分域运行

默认由一个托管进程为四个域分别监听回环端口. 若要在同一账本上验证进程隔离, 保持 Fabric 运行, 用 `ps` 核对演示目录中 `serve.pid` 对应的可执行路径, `serve` 命令, 工作区, 实例名和分配 ID. 仅在确认属于本次演示时向该进程发送 `TERM`. 等待它退出后, 在四个终端各运行一行.

```sh
./build/grad serve --name demo --domain T
./build/grad serve --name demo --domain A
./build/grad serve --name demo --domain B
./build/grad serve --name demo --domain C
```

四个域的 `GET /health` 均返回 200 后, 可执行 `./build/grad scenario run`. 分域运行结束后, 在四个终端按 Ctrl-C, 再用 `./build/grad down` 停止 Fabric. 分域前台进程仍在运行时, 停机, 定向销毁和重置均会提示先退出这些进程.

## 论文实验

```sh
mise run exp -- --suite all --out .local/exp-verify
```

实验使用独立的临时实例, 默认只回收本次分配. 可用 `--keep-instance` 保留现场, 核对后按临时实例名定向销毁. 每次运行创建独立批次. 输出目录须避开演示数据和管理锁, 具体范围见[实验说明](experiments/README.md).

## 阅读入口

| 入口 | 内容 |
| --- | --- |
| [任务书](毕设要求.md) | R1-R5 研究问题和具体任务. |
| [系统设计](docs/DESIGN.md) | 架构, 信任边界与 R1-R5 追踪. |
| [实现契约](docs/IMPLEMENTATION.md) | 链码, 协议, HTTP 与审计. |
| [实验](experiments/README.md) | Exp-1 至 Exp-4 和输出文件. |
| [Fabric 运维](infra/fabric/README.md) | 隔离实例和 SmartBFT 验证. |
