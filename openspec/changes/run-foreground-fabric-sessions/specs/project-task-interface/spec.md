## ADDED Requirements

### Requirement: 前台一键演示

mise run demo SHALL 一条命令构建主程序和链码, 准备真实 Fabric 并在就绪后请求打开本机控制台. 页面加载不触发采购.

#### Scenario: 自动打开失败

- **WHEN** 缺少桌面打开工具
- **THEN** 保持会话可用并提供本机手动入口, 不打印模型密钥.

### Requirement: 回收未完成的临时会话

mise run clean SHALL 独立于主程序及链码构建, 仅回收本工作区可确认的闲置会话.

#### Scenario: 旧数据存在

- **WHEN** 清理工作区中未正常退出的会话
- **THEN** 旧版 demo, 命名实例和历史实验不变.

## REMOVED Requirements

### Requirement: 从仓库根目录一步进入采购演示

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 默认演示可独立重置

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.
