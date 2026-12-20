# Fabric 本地运行

`grad up` 准备固定版本 Fabric 3.1.5 工具, 生成 MSP 和 `authchannel` 创世块, 加入 3 个业务 Peer 和 4 个 SmartBFT Orderer, 然后部署共享 CCaaS. 宿主需 arm64 和 Docker Compose. 应用进程与节点仅对本机暴露端口. 配置见 [实现契约](../../docs/IMPLEMENTATION.md).

## 分配与资源归属

每个工作区只有一个持久演示 `demo`, 位于 `.local/demo/<工作区标识>/`. 临时验证使用 `.local/instances/<临时实例>/`. 每次分配有独立的 `instance.json`, `network.env`, Fabric 身份, 创世块, 账本卷与宿主日志 `serve.log`. 启动跳过其他目录中损坏的端口记录, 避开有效预留和正在监听的端口.

`compose.yaml` 对所有容器, 默认网络和 7 个账本卷设置相同的归属标签. 查询日志时可从分配目录的 `network.env` 取得筛选值.

| Docker 标签 | 值 |
| --- | --- |
| `io.grad.managed` | 固定为 `true`. |
| `io.grad.workspace` | `GRAD_WORKSPACE`, 由仓库真实根路径确定. |
| `io.grad.instance` | `GRAD_INSTANCE`, 演示固定为 `demo`. |
| `io.grad.ephemeral` | `GRAD_EPHEMERAL`, 临时验证为 `true`, 演示为 `false`. |
| `io.grad.allocation` | `GRAD_ALLOCATION`, 由工作区标识, 实例名和分配创建时间确定. |

`grad ps` 分别查询容器, 网络和卷, 即使本地目录或容器已丢失, 仍能发现带有完整标签的孤立资源. 盘点不触发回收. 目标临时实例元数据缺失或损坏时, 须先恢复原始元数据才能定向销毁.

## 停机与重置

部署前检查三个业务组织的安装与批准列表和通道提交列表. 查询失败时终止部署, 排除故障后重试启动. 三个组织各自批准同一 CCaaS 连接包 ID 后提交定义.

`./build/grad down` 保留演示账本卷和钱包, `mise run demo` 可恢复原分配. 已部署的链码副本不同, 丢失或缺少执行权限时, 启动拒绝复用. 需要保留数据时, 恢复同一分配的原始材料及匹配的构建产物. 新密钥无法代替已登记的签名身份.

**`mise run clean` 永久删除演示钱包, 账本, 订单和审计历史.** 它在演示锁内先检查待删目录及其子路径是否存在挂载点. 若发现挂载, 请核对路径并解除挂载后重试. 检查通过后才停止托管进程, 按上述标签回收本工作区历次非临时 `demo` 分配的容器, 网络和卷, 清除本地演示材料并重新盘点. Docker 回收不依赖本地文件或 Compose 项目名, 保留其他工作区, 其他历史命名实例, 临时实例, 共享工具和镜像. 如果 Docker 不可用或复查仍有残留, 按错误提示排除阻塞后重试. 仅在清理成功后执行 `mise run demo` 从零部署.

## 临时验证

先执行 `./build/grad up --ephemeral`, 将下列 `<临时实例>` 换成本次分配的名称. 最后一行仅回收该临时分配.

```sh
./build/grad ps
./build/grad scenario run --name <临时实例>
./build/grad scenario fault --name <临时实例>
./build/grad destroy --name <临时实例>
```

SmartBFT 容错探针以 A1 为受托者构造资源预授权任务, 只上链, 不写入 A 的业务任务列表. 停止排序节点前先核实 A 和 C 域活跃, A1 在 A 域的活跃登记以及 C 域的采购权威. A0 暂停, 撤销或 A 域撤回采购权威均不影响该探针. 演练开始时两个测试排序节点须均在运行. 先停止 `orderer-d` 验证任务仍可确认, 再停止 `orderer-c`. 探针须收到明确的排序法定人数不足或已提交后的确认超时, 且 Peer 区块高度保持不变. 最后恢复节点, 核对新任务登记确认与区块高度增长. 演练与恢复在同一实例锁内执行, 并发停止命令在演练结束后才操作该实例.
