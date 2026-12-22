## ADDED Requirements

### Requirement: 临时信任根与独立账本

每次会话 SHALL 生成新的根, MSP, 钱包, 操作凭据与专属账本卷. 不在日志或公开配置中暴露私钥与盐值.

#### Scenario: 连续演示

- **WHEN** 结束后再次启动
- **THEN** 新分配不继承旧交易或权限, 即使复用端口也拒绝旧凭据.

## REMOVED Requirements

### Requirement: 实例绑定持久化与零私钥导出

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.
