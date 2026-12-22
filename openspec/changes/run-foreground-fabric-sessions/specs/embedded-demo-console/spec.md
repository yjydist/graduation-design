## ADDED Requirements

### Requirement: 会话内嵌采购控制台

前台演示 SHALL 在独立回环端口提供可离线加载的原生单页控制台, 只展示本轮采购, 委托和网关证据. 控制台无需新增构建工具或外部服务.

#### Scenario: 访问演示会话的嵌入式控制台

- **WHEN** 访问前台演示的本机独立回环端口
- **THEN** 返回 Go 内嵌的 HTML, 样式, 字体和脚本, 无需 CDN.

#### Scenario: 控制台仅返回必要的实例和业务信息

- **WHEN** 用户打开页面
- **THEN** 页面从 `GET /api/state` 获取公开实例信息, 商品目录和必要的恢复信息, 不读取全量历史, 不发起采购, 不暴露凭据, 私钥, 盐值或模型原始消息.

## REMOVED Requirements

### Requirement: 内嵌的单智能体采购控制台

**Reason** 取消跨进程接续, 每次演示或实验都在独立前台会话中完成.

**Migration** 使用 mise run demo 或 grad exp. 旧分配保留在原路径, 由原程序管理.
