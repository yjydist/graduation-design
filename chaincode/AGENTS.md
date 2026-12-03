# Fabric 链码

独立 Go 模块 `grad/chaincode`, 仅依赖 Fabric 链码运行时 (`fabric-chaincode-go/v2`) 与零第三方依赖的共享协议注册包 (`grad/protocol/registry`). 保持业务无关, 禁止依赖 MCP 或 LLM SDK.

## 目录结构

| 路径 | 说明 |
| --- | --- |
| `go.mod`, `go.sum` | `grad/chaincode` 模块定义与依赖锁定. |
| `registry/main.go` | 链码服务入口, `Init`/`Invoke` 分发, `cid.New` 通道 X.509 身份认证, 基于 `grad/protocol/registry` 零依赖严格 JSON 解码器 (`256 KiB` 负载上限, 拒绝重复键, 未知字段, 大小写不敏感匹配与超 `2^53-1` 数值), 受控公开键白名单 `Read` (拒绝 `binding/` 等内部键), `Initialize`, `Probe` 及状态读写辅助. |
| `registry/domain.go` | 域引导, 域资格认证签发/续期/缩权/吊销, 域状态流转, 按作用域配置域权威主体及域/签发方权威身份更新 (统一使用 `TRUST_MANAGEMENT_FORBIDDEN` 校验 T 根管理权限). |
| `registry/identity.go` | 普通身份注册/状态管理/密钥轮换/身份恢复, 双域身份链接状态机及凭证登记与吊销. |
| `registry/grant.go` | 任务登记与取消, 按 `AuthModeRule` 校验根签发资格, 委托授权登记/暂停/恢复/吊销 (`ACTIVE` 与 `SUSPENDED` 均可终态撤销, 重复撤销返回 `ALREADY_REVOKED`) 及原子替换 (`ReplaceGrant`). |
| `registry/registry_test.go` | 链码行为单测 (覆盖严格 JSON 负例, `Read` 鉴权与键白名单, 初始化约束, 域认证, 身份生命周期, 身份链接, 任务与授权状态机及存储错误传播). |

## 构建与测试

```bash
mise run chaincode:build
mise run test:race -- -v grad/chaincode/...
```

变更登记行为时核对[部署与链上登记契约](../docs/IMPLEMENTATION.md#2-部署与链上登记).
