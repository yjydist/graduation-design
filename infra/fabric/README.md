# Fabric 网络与集成验收

要求 arm64 macOS 或 Linux, Docker Engine 与 Compose, curl, shasum, OpenSSL, 以及 `mise.toml` 锁定的 Go 工具链. Fabric 原始工具验证发布归档 SHA-256, Peer, Orderer, 链码 baseos 和 PostgreSQL 镜像按 OCI digest 锁定. [历史证据索引](evidence/README.md)

## 1 部署与核对

从仓库根为本轮部署设置隔离实例路径和未占用的连续端口. 下面用采购演示的批准清单举例.

```sh
export FABRIC_INSTANCE="$PWD/.local/fabric-deployment"
export FABRIC_PORT=17000
mise run fabric:config
mise run fabric:up
mise run fw:deploy -- --manifest infra/demo/deployment.json
mise run procurement:seed
mise run fw:check
```

网络默认通道名为 `authchannel`. `fabric:up` 安装创世块, 启动四个排序节点和 A/B/C 的 Peer. `fw:deploy` 构建和登记通用链码, 用批准清单固定资源方, 任务创建者与授权模式. 私有材料保存在 `<instance>/private/`, 公开 DID 文档, CA 和部署登记保存在 `<instance>/registry/`. `procurement:seed` 为三域登记采购所需的身份和凭证, 在线夹具有效期为 24 小时.

部署中断后, 用同一实例和批准清单重跑 `fw:deploy`. 原初始化交易已生效时, 命令核对原交易和根记录后恢复清单. 原提案确定被拒且从未生成已签交易时, 可按诊断使用 `--retry-initialization` 提交关联原交易的新操作键.

```sh
mise run fw:build
mise run fw:inspect -- --block "$FABRIC_APPLIED_BLOCK"
mise run fw:operation -- --key seed/domain-A
```

`fw:check` 从 C 的可信 Peer 续读. 就绪要求本次进程发送的有效探针已入块且视图已应用, 默认探针间隔 1 秒, 原期限 5 秒. `fw:inspect` 在已应用的显式高度重建登记快照. 将 `FABRIC_APPLIED_BLOCK` 设为不早于登记初始化块的已应用高度, 可用 `--grant` 选择授权路径. `fw:invoke` 需要管理角色, 登记方法, 规范 JSON 文件以及操作键. 命令和 `fw:operation` 从持久化日志查原提案和原交易, 可恢复待定操作. 结果区分 `PENDING`, `CONFIRMED` 和 `FAILED`. [提交与恢复契约](../../docs/IMPLEMENTATION.md#221-提交确认与恢复)

## 2 停机和新实例

`mise run fabric:stop` 停机并保留容器和数据. `mise run fabric:down` 移除容器和网络, 保留实例目录与命名卷. 再次运行 `fabric:up` 时沿用原通道和数据. 新的实例目录生成新创世块, 根及角色密钥, 容器和持久化卷.

## 3 Fabric 实机回归

通道治理, BFT, 角色边界, 原交易重试, 固定高度视图和探针回归使用独立实例. 第二业务的文档读取验收使用另一套网络. `fabric:verify` 要求同时设置两个实例路径. 两套测试会写入登记, 部分用例会暂时停止节点. 初始化恢复及重建回归另建临时网络并在完成后清理其容器和卷.

```sh
FABRIC_INSTANCE="$PWD/.local/fabric-framework-check" FABRIC_PORT=17100 mise run fabric:up
FABRIC_INSTANCE="$PWD/.local/fabric-document-check" FABRIC_PORT=17200 mise run fabric:up
FABRIC_INSTANCE="$PWD/.local/fabric-framework-check" \
  FABRIC_DOCUMENT_INSTANCE="$PWD/.local/fabric-document-check" mise run fabric:verify
```

同机容器测量的是节点级故障与连续恢复. 机构层隔离使用各机构独立的宿主和运维控制. [三域工作台实机流程](../demo/README.md)

## 4 管理与核账服务

宿主使用 `framework/identity` 执行注册, 生命周期变更及管理账户双证明恢复. Fabric 适配器保存原签名提案, 交易和可信 Peer 提交证据. 注册与恢复挑战由受信服务受理, 重启使用已核验的挑战与原操作恢复. [管理账户恢复契约](../../docs/IMPLEMENTATION.md#23-身份状态与管理账户恢复)

核账经有角色绑定的 mTLS 服务登记原案. C 保存原核账和待送回执, 重启按原代次和序号续送. 历史定案复核使用保存在受控边界内的原证据及固定高度记录. [网关和核账接口](../../docs/IMPLEMENTATION.md#62-rest-接口)

离线测试用 `mise run test:unit`, PostgreSQL 集成测试用 `mise run test:db`. 后者默认创建隔离 PostgreSQL 容器, 也可由 `TEST_POSTGRES_DSN` 提供专用库的连接.
