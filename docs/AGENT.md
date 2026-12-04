# Agent 配置与 MCP 接入

三域工作台助手可准备采购, G1 授权控制, 改派, 本域采购权威和核账卡片. 买方确认采购后, A1 从本域 MCP 收件箱认领任务并委派 G2, B1 在协作域认领派单并询价, 下单或核账. 工作台助手通过当前用户的短命令牌调用同一套 MCP 工具.

## 启用内置 Agent

从仓库根目录复制配置, 在 `llm.default` 填写模型名和服务地址, 然后从已有的密钥文件或环境变量提供模型凭据.

```sh
mkdir -p .local
cp -n agent/agent.example.yaml .local/agent.yaml
mise run demo:up
```

演示会为 A1, B1 和 B2 各自签发 ACTOR Token, 并启动三个工作进程和一个助手进程. 买方批准改派后, B2 认领新的执行派单. 开始新演示或手动操作时可省略 `.local/agent.yaml`. 工作台的 MCP 接入中心仍可签发外部客户端所需的 Token.

运行中修改模型配置或密钥后, 从同一个终端刷新 Agent 服务. 如果模型凭据来自环境变量, 在运行命令前更新该终端中的值.

```sh
mise run demo:agent
mise run demo:logs -- agent b1
```

演示将模型配置和 ACTOR Token 投影到独立的 Agent 私有挂载. 仅使用改动配置的 Agent 进程会重新创建. 移除本机 Agent 配置后执行 `mise run demo:agent` 可停止 Agent. 浏览器入口, Fabric 和数据库沿用原实例.

## 模型示例

OpenAI 兼容接口的根地址可省略末尾 `/v1`. 将 `model` 替换为模型服务上已启用且支持 Tool Calling 的模型.

```yaml
llm:
  default:
    provider: openai
    base_url: https://api.openai.com
    model: gpt-4.1-mini
    api_key_env: OPENAI_API_KEY
    timeout: 30s
```

Anthropic 可作为默认提供方, 也可以单独覆盖助手角色. 使用 API Key 时填写对应的环境变量或文件. 使用支持 Bearer 的 Anthropic 代理时, 用 `auth_header: bearer` 选择请求头.

```yaml
llm:
  default:
    provider: anthropic
    base_url: https://api.anthropic.com
    model: YOUR_ANTHROPIC_MODEL
    api_key_env: ANTHROPIC_API_KEY
    max_tokens: 2048
```

例如, 在 Docker 中接入宿主机上的 OpenAI 兼容代理:

```yaml
llm:
  default:
    provider: openai
    base_url: http://host.docker.internal:4000/v1
    model: YOUR_PROXY_MODEL
    api_key_file: secrets/proxy-key
    timeout: 30s
  profiles:
    b1:
      max_steps: 12
```

宿主机直接运行 Agent 时, 用 `127.0.0.1` 接入本机代理. 代理地址应可从对应进程访问. 相对密钥和 CA 文件路径以 `.local/agent.yaml` 所在目录为准. 凭据按已配置的 `api_key_env`, `LLM_API_KEY`, `api_key_file`, 提供方环境变量的顺序解析. OpenAI 使用 `OPENAI_API_KEY`, Anthropic 依次使用 `ANTHROPIC_API_KEY` 和 `ANTHROPIC_AUTH_TOKEN`. `llm.profiles.a1`, `b1`, `b2`, `assistant` 可分别覆盖默认配置. 演示未配置 B2 模型时复用 B1 的模型配置. 切换提供方时应为新提供方配置适用的模型和凭据.

## 独立运行与诊断

手工启动工作进程需要对应域签发的 ACTOR Token. 可从 MCP 接入中心签发, 也可在已配置的本域节点上使用 `mise run procurement:issue-actor-token -- --config <节点配置> --subject <本域Agent的DID> --out <私有令牌文件>`. 用私有环境变量或 `token_file` 指向令牌, 并设置该域浏览器导出的 CA. A1 使用 A 域, B1 与 B2 使用 B 域, 并各自使用绑定自身 DID 的令牌.

```yaml
mcp:
  a1:
    url: https://a.localhost:18441/mcp
    token_env: A1_MCP_TOKEN
    ca_cert_file: demo/workbench/a/browser-root.crt
  b1:
    url: https://b.localhost:18442/mcp
    token_env: B1_MCP_TOKEN
    ca_cert_file: demo/workbench/b/browser-root.crt
```

```sh
mise run agent:build
build/grad-agent doctor --role a1
build/grad-agent doctor --role b1
build/grad-agent worker --role b1
```

`doctor` 检查配置, 模型连通性, 一次本地回显工具调用, 以及 MCP 鉴权和 `tools/list`. 模型检查会调用配置的模型 API. 回显工具只返回诊断值, MCP 检查只读工具清单. 如果模型通过诊断但 MCP 失败, 先核对域地址, CA, Token 的有效期和 Scope. 工作进程需有 `claim_task` 和 `finish_task`, 以及对应任务阶段的工具权限.

演示用 `grad-agent doctor --worker-ready --role <角色>` 检查各 worker 的 MCP 鉴权及 `claim_task` 是否可见. 此检查只读工具清单, 不认领任务或调用模型.

独立运行助手时执行 `build/grad-agent serve --listen 127.0.0.1:8080`. `assistant.mcp_endpoints` 只列后端可信回调的 `mcp` 配置项. 工作台后台将短命 USER Token 与回调 URL 传到 `/chat`, 助手只向配置中完全相同的 URL 转发令牌.

当前浏览器会话签发的助手令牌可以查询并准备本角色开放的提议. 买方使用 `propose_purchase` 和 `propose_run_action`, 管理员使用 `propose_domain_authority`, C 域审计员使用 `propose_reconciliation_audit`. 用户补齐必要信息后, 采购服务保存带目标版本的操作卡, 并通过 `POST /api/assistant/chat` 的 `proposals` 字段返回. 浏览器使用同一会话及 CSRF 请求 `POST /api/assistant/proposals/{proposalId}/confirm`, 请求体只含卡片 `version`. 同一确认使用原业务键恢复. 助手回调仅返回 `reply`, 外部长命 USER Token 保持查询权限, ACTOR Token 继续依任务租约执行.

## Claude Code 与 Cursor

登录对应域的工作台, 在 MCP 接入页查看该域 `/mcp` URL 和信任指引, 在 Agent 页的令牌管理中签发或吊销令牌. MCP 工具由令牌绑定的身份和 Scope 决定. 签发界面可复制一次 `mcp.json` 配置, 令牌明文在关闭后不可再次读取.

Claude Code 可在项目的 `.mcp.json` 中使用 `${GRAD_MCP_TOKEN}` 引用专用环境变量. 在启动 Claude Code 前将当前域的 Token 提供给该变量. 加载项目配置后, 在 `/mcp` 查看连接及工具列表. [Claude Code MCP 文档](https://code.claude.com/docs/en/mcp)

```json
{
  "mcpServers": {
    "procurement-a": {
      "type": "http",
      "url": "https://a.localhost:18441/mcp",
      "headers": {
        "Authorization": "Bearer ${GRAD_MCP_TOKEN}"
      }
    }
  }
}
```

Cursor 可把同一入口放入本机 `~/.cursor/mcp.json`. 将上例头字段改为 `"Authorization": "Bearer ${env:GRAD_MCP_TOKEN}"`, 并确保 Cursor 进程能读取该环境变量. [Cursor MCP 配置文档](https://prod.cursor.com/help/customization/mcp)

本地演示使用每域独立的 HTTPS 根证书. MCP 令牌弹窗列出本域 `browser-root.crt` 的位置. 将该证书加入客户端的信任库, 或将客户端支持的 `NODE_EXTRA_CA_CERTS` 或 `SSL_CERT_FILE` 指向它. 多域连接可使用合并后的公开证书文件.
