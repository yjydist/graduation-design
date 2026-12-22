## ADDED Requirements

### Requirement: 前台会话与域隔离

系统 SHALL 串行运行本工作区的演示, 临时验证或实验. 四域各自持有钱包和本域签名能力. 部署成功后才允许业务调用.

#### Scenario: 前台验证

- **WHEN** 执行 grad up --ephemeral
- **THEN** 新建独立 Fabric 网络, 引导 T/A/B/C 并验证双模式采购, 自动回收, 无需浏览器或模型.

#### Scenario: 同时启动或清理

- **WHEN** 当前工作区已有活动会话
- **THEN** 第二个请求失败并说明占用, 不接管活动资源.

### Requirement: 会话结束与安全清理

系统 SHALL 在正常结束, 取消或启动失败后独立回收本次分配. 清理失败须显式报错, 绝不扩大删除范围.

#### Scenario: 中断运行

- **WHEN** 操作者按 Ctrl+C
- **THEN** 关闭服务和连接, 仅删除本次目录和匹配工作区, 名称, 临时属性及分配标识的容器, 网络与卷. 保留实验报告.

#### Scenario: 归属不明

- **WHEN** 目录存在重定向或所有权无法确认
- **THEN** 拒绝危险删除, 保留历史演示, 命名实例和其他分配.

## REMOVED Requirements

### Requirement: 幂等一键引导与状态检视

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 托管实例盘点与按标签彻底清理

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 高可读实时演示日志与脚本化场景命令

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 受控 HTTP 引导与节点就绪

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 服务存活期间恢复底座

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 实例归属与钱包恢复

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 操作与重签的归属

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 仅回收本次启动分配的实例

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 识别并恢复到期身份材料

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 工作区资源归属和条件清理

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 链码产物一致性

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 定向销毁与可重复构建

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 实例分配丢失与复用保护

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 核对底座和首次部署状态

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 演示运行资源随实例隔离

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 命令结果与实例证据

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 单一持久演示与临时验证隔离

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 限定当前演示的重置与复查

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.

### Requirement: 托管进程运行四个独立域节点

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.
