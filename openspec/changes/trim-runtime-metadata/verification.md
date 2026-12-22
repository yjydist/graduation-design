# 运行环境核验

| 维度 | 结果 |
| --- | --- |
| 完整性 | 4/4 项任务. 核对 2 项修改. |
| 正确性 | 对照 12 项场景检查代码路径与回归依据. 真实运行范围见下文. |
| 一致性 | 按实际目录和进程识别归属, 保留锁与分配复核. |

## 验证依据与边界

- `internal/workspace/root.go` 的 FindRoot 由两个入口直接调用. TestCheckoutSpellingPreservesOwnership 和 TestFindRootOutsideProject 检查别名, 大小写与无关目录.
- `internal/lifecycle/process.go` 和 `internal/workspace/service.go` 保留启动退出通知及发信号前二次核验. TestStopDemoRetriesLiveInspection, TestResetDiscoversManagedServiceAndIgnoresReusedPID 和 TestServiceOwnershipInCLocale 覆盖取消, 探测失败重试, 错误 PID 和中文路径. reset_test.go 继续核验挂载, 替换, 标签冲突和旧资料保护.
- 临时实例 verify-a0ecbcc4d491 启动四域和 Fabric, 无 serve.pid, 盘点可见. 定向回收后实例目录与盘点记录均消失. 未重置常用演示. 中断和异常归属由离线测试覆盖.
- mise run test, mise run build, 变更和主规范严格验证, git diff --check 通过.

## 结论

本阶段未发现阻塞项. 保留活动变更, 不归档.
