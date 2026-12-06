# Fabric 本地运行

`grad up` 准备固定版本 Fabric 3.1.5 工具, 生成 MSP 和 `authchannel` 创世块, 加入 3 个业务 Peer 和 4 个 SmartBFT Orderer, 然后部署共享 CCaaS. 宿主需 arm64 和 Docker Compose. 应用进程与节点仅对本机暴露端口. 配置见 [实现契约](../../docs/IMPLEMENTATION.md).

```sh
./build/grad up --ephemeral
./build/grad ps
./build/grad scenario run --name <instance>
./build/grad clean --ephemeral
```

三个业务组织各自批准同一链码包 ID 后提交定义. `grad down` 保持账本卷, `grad up` 可从实例目录恢复. `grad destroy --name <instance>` 删除该实例的容器, 网络, 卷和目录. 宿主服务日志位于实例的 `serve.log`. Fabric 组件日志可用带 `io.grad.instance=<instance>` 标签查询.

SmartBFT 容错验证可在独立实例中运行 `./build/grad scenario fault --name <instance>`: 依次停止 1 个排序节点 (`orderer-d`) 验证委托交易继续确认, 再停止第 2 个排序节点 (`orderer-c`) 验证共识暂停, 最后恢复节点验证自动恢复出块.
