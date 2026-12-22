# Fabric 本地运行

`grad up` 准备固定版本 Fabric 3.1.5 工具, 生成 MSP 和 `authchannel` 创世块, 加入 3 个业务 Peer 和 4 个 SmartBFT Orderer, 然后部署共享 CCaaS. 宿主需 arm64 和 Docker Compose. 启动时将 Compose 并发数限制为 2, 减少多个节点同时创建时的资源争用. 应用进程与节点仅对本机暴露端口. 配置见 [实现契约](../../docs/IMPLEMENTATION.md).

## 会话与归属

按[启动演示](../../README.md#启动演示)配置模型后, `mise run demo` 在前台启动控制台. 结束时按 Ctrl+C. 若组网时 Docker 持续无响应, 中断当前命令, 等待 Docker 恢复后用 `mise run clean` 检查残留, 再重新启动. `./build/grad up --ephemeral` 独立执行双模式验证并退出. `mise run exp` 运行论文实验. 同一工作区一次只运行其中一项.

会话在 `.local/sessions/<工作区标识>/<随机名>/` 下生成 MSP, 创世块和独立钱包, 使用独立网络及账本卷. 工作区锁覆盖工具准备, 部署, 业务执行及回收. 三个 Peer 各安装并批准同一包, 最后提交链码定义.

容器, 网络和卷须带有 `io.grad.managed=true`, `io.grad.ephemeral=true` 以及匹配的 `io.grad.workspace`, `io.grad.instance` 和 `io.grad.allocation`. 清理失败时确认 Docker 可用后执行 `mise run clean`. 不接管历史持久实例, 不删除实验报告, 工具缓存或镜像.

演练使用由四个排序节点组成的 SmartBFT 服务, 验证两种授权模式下的采购和动态拒绝. 这些结果不衡量排序节点发生故障时的可用性.
