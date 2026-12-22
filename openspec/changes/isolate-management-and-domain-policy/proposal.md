## Why

管理主体格式暴露底座信息, 通用节点保存了只由场景使用的能力开关. 风险枚举在采购, 存储与框架多处重复.

## What Changes

- **BREAKING** 统一为组织标识与主体摘要, Fabric 负责证书绑定.
- 从框架移除域角色开关, 由采购场景定义风控取值和缺省语义.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `verifiable-protocol` 以底座无关的字段绑定管理主体.
- `agent-tool-runtime` 由采购场景和装配决定域能力与风控.

## Impact

影响协议记录, 登记合约, 装配, 策略输入与事务存储. 重新部署临时网络, 历史实例保持原状.
