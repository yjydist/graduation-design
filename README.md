# 基于区块链的智能体跨域认证与委托授权方法研究

系统把跨域身份, 任务授权和资源侧准入绑定到同一个 Fabric 固定高度视图. 通用框架通过 `did:web`, W3C VC, SD-JWT, 多跳委托和持有者绑定验证跨域请求. 独立智能体经标准 MCP 调用业务工具. 私钥, 披露材料, 签名和发送前意图锁由隔离钱包管理.

采购示范包含采购企业 A, 协作服务方 B 和供应商 C. A 的采购员用结构化表单确认任务. A1 向 B 域交付收缩后的委托, B 域执行智能体据此向 C 询价和下单. C 基于当前授权, 可信报价和 OPA 策略决定准入. 采购支持资源方预授权 (`RESOURCE_PREAUTH`) 和域权威授权 (`DOMAIN_AUTHORITY`).

```mermaid
flowchart TB
    U["A 域采购员"] -->|"表单确认"| A["A 域采购应用"]
    Agent["独立 Agent 或外部 MCP 客户端"] -. "Scoped MCP" .-> A
    Agent -. "Scoped MCP" .-> B["B 域采购应用"]
    A -->|"签名委托与派单"| B
    B -->|"挑战, 访问出示"| C["C 域资源网关"]
    D["受控文档读取"] --> F["通用身份, 委托, 钱包与网关框架"]
    C --> F
    F -->|"固定高度登记状态"| L["Fabric SmartBFT"]
    F -->|"业务事务与审计"| P["PostgreSQL"]
```

## 构建和离线验证

从仓库根安装 `mise` 管理的 Go, Node.js 和 Python, 再执行构建与测试.

```sh
mise install
mise run build
mise run test
```

产物为 `build/authregistry`, `build/fwctl`, `build/procurement-node`, `build/grad-agent`, `build/exp` 和 `web/dist/`. 离线构建和测试无需 Docker 或模型凭据. 公开操作由 `mise tasks` 列出.

- `mise run test:db` 在隔离 PostgreSQL 数据库中测试框架, 采购和实验基线.
- `mise run fabric:verify` 使用两个运行中的隔离实例验收框架和第二业务. [Fabric 运行手册](infra/fabric/README.md#3-fabric-实机回归)
- `mise run web:test:browser` 执行浏览器回归. 修改采购 OpenAPI 后运行 `mise run web:api:generate` 更新前端契约.

## 三域演示

在 arm64 主机启动 Docker 后运行 `mise run demo:up`. 该命令启动 Fabric 和三域工作台. 登录后进入 Agent 页. 配置模型后, 在对话中提出采购或授权操作并确认服务端卡片. 助手不可用时仍可登录, 查询运行, 派单, 域治理, 审计及 MCP 接入信息.

| 域 | 默认入口 | 账号 |
| --- | --- | --- |
| A | `https://a.localhost:18441` | `admin`, `u` |
| B | `https://b.localhost:18442` | `admin` |
| C | `https://c.localhost:18443` | `admin`, `auditor` |

浏览器需信任各域的公开根证书. 口令文件和证书位置随启动结果输出. 要挂载或更新独立 Agent, 按手册准备 `.local/agent.yaml` 后执行 `mise run demo:agent`. `demo:down` 停机并保留现场. [演示运行手册](infra/demo/README.md) [Agent 配置与 MCP 接入](docs/AGENT.md)

## 论文实验

`build/exp` 支持 C0/B0/B1 对照基线, `Exp-1` 功能闭环, `Exp-2` 安全回归, `Exp-3` 动态授权, `Exp-4` 性能与开销. 从仓库根用 `mise run experiment:baseline -- --help`, `mise run experiment:run -- --help` 和 `mise run experiment:analyze -- --help` 查看参数. [实验方法和证据索引](experiments/README.md)

## 模块与文档

| 目录 | 职责 |
| --- | --- |
| `protocol/` | 协议编码, 密码学, 签名与证据核验 |
| `chaincode/` | Fabric 登记链码 |
| `framework/` | 通用认证, 委托, 状态源, 网关, 钱包和运维 CLI |
| `apps/procurement/` | 三域采购领域, REST, MCP 和 `procurement-node` |
| `agent/` | 独立 MCP 客户端, 模型调用和 `grad-agent` |
| `experiments/` | 对照基线, 实验驱动和离线复算 |
| `web/`, `infra/` | 前端工作台, Fabric 与演示编排 |

- [毕设任务书](毕设要求.md)
- [系统设计](docs/DESIGN.md)与[实现契约](docs/IMPLEMENTATION.md)
- [毕业进度](TODO.md)与[论文工作区](paper/README.md)
