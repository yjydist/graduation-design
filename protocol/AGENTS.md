# protocol/AGENTS.md

`protocol/` 为独立 Go 模块 `grad/protocol`, 负责 `grad-auth-v1` 协议的纯密码学原语, 规范化编解码, 凭证/委托/证据包验证, 跨边界线协议 DTO 以及链上登记共享模型. 本模块保持零网络/HTTP/TLS 传输副作用.

## 目录结构

| 路径 | 说明 |
| --- | --- |
| `go.mod`, `go.sum` | `grad/protocol` 模块定义与依赖锁定. |
| `registry/` | 链上登记共享数据结构, 零第三方依赖严格 JSON 解码原语, 实体/角色/键前缀常量, 规范错误码 (`67` 项, 支持单层 `AliasCodes`) 与基础校验原语. |
| `errors.go` | 重导出 `registry.Error` 类型别名, 规范错误码/实体/模式/资源常量及规范资源 URI 校验. |
| `wire.go` | 跨边界线协议共享 DTO (`ChallengeRequest/Response`, `QuotePayload`, `OrderPayload`, `ExecuteResponse`, `OrderOutcomeCaseRequest/Response`, `AuditOrderOutcomeRequest/Response`, `OrderOutcomeReceipt/Response`). |
| `codec.go` | 复用 `registry` 严格 I-JSON 校验与解码原语, 提供 RFC 8785 JCS 规范化与摘要计算. |
| `crypto.go` | P-256 密钥与公钥编码, RFC 7638 JWK 指纹, DID 文档结构与悬空密钥引用校验, 43 字符 nonce 与 ES256 JWS 签验. |
| `didweb.go` | 纯协议 `DIDResolver` 抽象接口, `ParseDIDWebURL`, 离线预置根文档校验 (`VerifyPreseededRootDID`), 文档期望校验 (`VerifyResolvedDIDDocument`) 与并发安全深拷贝 `ArchivedDIDResolver` (HTTPS/mTLS 传输适配与 `TestCA`/`DIDWebServer` 位于 `platform/internal/didweb`). |
| `credential.go` | 一次初始化缓存的离线 W3C VC v2 上下文校验, 域认证 (`vc+jwt`) 与企业身份 SD-JWT (`vc+sd-jwt`) 签验. |
| `grant.go` | 委托声明 (`grad-delegation+jwt`) 签验与单调缩权链校验. |
| `request.go` | `TaskSpec`, `AccessRequest`, 部署绑定, 统一双证明核心的注册/恢复管理双证明与双域关联双证明. |
| `evidence.go` | 访问证据包无副作用组装, 绑定摘要复算, 固定高度 `SnapshotView` 分阶段校验与容量有界的静态验签缓存. |
| `contexts/vc-v2.json` | 离线固定 SHA-256 的 W3C VC v2 基础上下文副本. |

## 模块边界与不变量

- `grad/protocol/registry` 必须保持**零第三方依赖** (仅导入 Go 标准库), 以便 `chaincode/` 在 Fabric 链码容器中直接复用严格 JSON 解码器, 常量与类型而无需拉入 `go-jose` 或测试框架.
- `grad/protocol` 仅通过 `DIDResolver` 抽象接口消费 DID 文档, 严禁引入 `net/http`, `crypto/tls`, `TestCA` 或本地服务实现; 所有 HTTPS/mTLS `did:web` 传输适配由外围 `platform/internal/didweb` 实现并注入.
- 根包 `grad/protocol` 复用 `registry.Management`, `registry.DeploymentFields`, `registry.IssuerScope` 等共享类型, 禁止重复定义同类结构或引入历史短资源别名 (`"quotes"`, `"urn:grad:resource:quotes"` 等).
- 校验逻辑坚持 fail-closed: 拒绝重复 JSON 键, 未知或大小写变形字段, 超过 `2^53-1` 的数值, 超过 `256 KiB` 的载荷, 非规范 base64url, 非曲线点, 悬空 DID 密钥引用及非规范资源 URI.
- 静态验签缓存 (`SignatureCache`) 容量有界且并发安全, 仅缓存静态 JWS 数学验签结果, 绝不缓存或跳过任何动态链上状态 (`Status`, `KeyVersion`, `Certification`, `ClaimNames`, `Interval`, KB-JWT 绑定).

## 验证命令

从仓库根目录运行协议检查.

```bash
mise run test:vet
mise run test:race -- -v -count=1 grad/protocol/...
mise run test:arch
```

`test:arch` 核对 `grad/protocol/registry` 的传递依赖均为 Go 标准库.
