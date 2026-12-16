# Fabric 本地运行

若实例目录的 `instance.json` 缺失, 无法读取或端口范围无效, 请先恢复该分配的原始元数据. `grad ps` 会显示异常目录和同名容器, 停机和清理保留现场. 为避免复用已预留端口, 恢复前暂停该工作区的新分配. 如已登记主体缺失私钥, 应从同一实例备份恢复域钱包. 新生成的密钥无法代替原有签名身份.

`grad up` 准备固定版本 Fabric 3.1.5 工具, 生成 MSP 和 `authchannel` 创世块, 加入 3 个业务 Peer 和 4 个 SmartBFT Orderer, 然后部署共享 CCaaS. 宿主需 arm64 和 Docker Compose. 应用进程与节点仅对本机暴露端口. 配置见 [实现契约](../../docs/IMPLEMENTATION.md).

```sh
./build/grad up --ephemeral
./build/grad ps
./build/grad scenario run --name <instance>
./build/grad destroy --name <instance>
```

部署前检查三个业务组织的安装与批准列表和通道提交列表. 查询失败时终止部署, 排除故障后重试 `grad up`. 三个组织各自批准同一 CCaaS 连接包 ID 后提交定义.

`grad down` 保持账本卷, `grad up` 可从实例目录恢复. 已部署的链码副本与本地构建不同, 文件丢失或执行权限异常时, 先停机, 再用 `grad up --name <instance> --upgrade-chaincode` 更新实例内二进制并重建链码容器. `grad destroy --name <instance>` 删除当前工作区内该实例的容器, 网络, 卷和目录. 宿主服务日志位于实例的 `serve.log`. 查询 Fabric 组件日志时同时使用实例目录 `network.env` 中对应的 `io.grad.workspace`, `io.grad.instance` 和 `io.grad.allocation` 标签.

SmartBFT 容错验证可在独立实例中运行 `./build/grad scenario fault --name <instance>`: 依次停止 1 个排序节点 (`orderer-d`) 验证任务登记继续确认, 再停止第 2 个排序节点 (`orderer-c`). 探针须收到明确的排序法定人数不足或已提交后的确认超时, 且 Peer 区块高度保持不变. 最后恢复节点, 核对新任务登记确认与区块高度增长. 演练要求两个测试排序节点起始时均在运行. 演练与恢复在同一实例锁内执行, 并发停止命令在演练结束后才操作该实例.
