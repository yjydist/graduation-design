# 项目基础设施

`fabric/` 提供固定版本的 Compose 拓扑, 通道配置和原生 Fabric 工具准备. `grad` 在 `.local/instances/<name>/` 生成实例材料, 统一管理网络, 链码和服务.

网络集成验证使用独立临时实例. 通过 `io.grad.managed`, `io.grad.instance` 及 `io.grad.ephemeral` 识别实例资源. `fabric/evidence/` 保存历史原始记录, 不随架构变化改写. 见 [Fabric 运行手册](fabric/README.md).
