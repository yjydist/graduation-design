# 变更核验

| 维度 | 核对结果 |
| --- | --- |
| 完整性 | 4/4 项任务, 4 项新增, 4 项修改, 15 项旧条款从主规范移除, 无重命名. |
| 正确性 | 8/8 项有实现及检查. 身份与交付见 internal/procurement, 事件与准入见 internal/fabric 和 internal/framework, 查账及风控见 internal/exp 与 internal/web 的回归. |
| 一致性 | 旧的草稿恢复, 维护重签和管理 HTTP 已移除. 原有签名隔离, 事件失效, 修订检查与准入语义由会话内接口继续保证. |

## 完整性

同步四项主规范. 一次性引导, 按域签名, 改派与受控交付, 事件和审计均已切换. 协议和框架仍受架构测试约束.

## 正确性

- mise run build, mise run test 和 22 项前端测试通过. procurement, framework, lifecycle, store, workspace 和 exp 全包竞态测试通过.
- 首次组网时 Docker 无响应, 中断本次命令并确认回收. 引擎恢复后在 s-cc83c7024e840dde 通过真实双模式验证. 新增组网时限.
- run-147157541 在 Exp-2 发现证明与采购输入共享属性, 篡改用例影响下一次正常报价. 增加 TestEvidenceDoesNotSharePurchaseInputs 并修复.
- 重新执行 ./build/grad exp --suite all --samples 3 --revocation-rounds 2. 批次 run-152268827 核对通过, 4 条功能, 36 条安全, 10 步动态调整, 2 轮撤权无漏放, 24 条性能样本, 1/2/4/8 跳全部放行.

## 一致性与边界

OpenSpec 全量严格校验, 架构守卫和差异检查通过. 测试使用同一进程中的逻辑域隔离. 部署故障后重新创建会话, 不提供跨进程恢复. 冒烟数据不替代正式实验.

## 后续交叉核对

本阶段批次的 delegate-cross-role 虽返回预期错误, 复查发现调用方提前拒绝, 不足以证明 A 实际执行了角色检查. 在[演示与整体验收](../2026-12-22-streamline-agent-demo/verification.md)中将检查移回 A 的本域钱包, 增加错接域回归并重跑完整实验. 请以 run-2066929063 作为该项的回归依据.
