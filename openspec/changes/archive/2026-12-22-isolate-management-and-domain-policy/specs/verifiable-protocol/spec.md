## ADDED Requirements

### Requirement: 通用管理主体绑定

通用记录 SHALL 用组织标识和主体摘要标识管理者. 登记适配器按受信来源绑定组织和主体, 不接受应用声称的管理身份.

#### Scenario: 不同组织或不同证书

- **WHEN** Fabric 请求使用其他 MSP 或同一 MSP 的其他证书
- **THEN** 不获得原管理者权限, 通用记录不使用 MSP 和证书专用字段.
