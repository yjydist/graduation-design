# 分离采购客户端与域内执行

## Why

同一个 `Scene` 同时表示无钱包的操作端和持有签名身份的域节点. 撤销委托时签发域在路由和业务方法内重复读取登记, 实验为核对本地订单还需要构造一个缺少钱包和账本的 C 节点.

## What Changes

- **BREAKING** 在采购包内用 `Client` 和 `Domain` 取代混用的 `Scene`. 客户端发起跨域操作, 域节点核实本域权限并执行签名, 登记和交付.
- 统一身份引导, 自动维护和显式重签入口. 健康检查只读, 自动维护不改变已授权范围.
- **BREAKING** 将通用网关的存储端口缩至挑战写入与读取, 准入提交和拒绝记录. 风控管理, 历史查询, 事件读取和日志由外层装配.
- 让实验直接查询被测配置的订单历史, 保留独立的挑战, 核验和交易存储.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `agent-tool-runtime` 明确采购调用方与域节点的权限边界, 委托状态变更和身份维护职责, 对齐单向依赖规范.
- `direct-access-gateway` 明确通用准入的最小存储契约和管理操作边界, 保留事务保证.

## Impact

影响 `internal/procurement`, `internal/framework`, `internal/store`, `internal/lifecycle`, `internal/exp` 和相关调用方, 测试与契约文档. 仅改变内部 Go 接口和装配, 保持协议字节, 链码, 数据格式, 对外接口及实验口径. 不引入额外进程或依赖.
