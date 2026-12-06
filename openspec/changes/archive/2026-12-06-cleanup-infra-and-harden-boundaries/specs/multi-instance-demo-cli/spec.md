# multi-instance-demo-cli Spec Delta

## MODIFIED Requirements

### Requirement: 托管实例盘点与按标签彻底清理
系统 SHALL 提供实例列表命令 (`grad ps`) 与清理命令 (`grad down`, `grad destroy`, `grad clean`), 通过实例目录与 Docker 托管标签准确识别运行中, 已停止与异常中断遗留的孤立容器/卷, 支持按名称, 仅临时实例或全部实例一键彻底销毁. 销毁实例时 SHALL 在不破坏并发文件锁语义的前提下同步清理对应的实例本地锁文件, 且 `infra/` 目录 SHALL 仅保存环境引导资产而不提交运行时证据文件.

#### Scenario: 清理异常中断遗留的临时验证实例
- **WHEN** 某临时实例进程异常退出但容器仍残留, 用户执行 `grad clean --ephemeral`
- **THEN** 系统依据 Docker 标签停止并删除全部临时实例的容器, 网络, 卷, 本地实例目录与对应实例锁文件, 同时保持默认 `demo` 实例正常运行

#### Scenario: 并发销毁与重建不残留失效锁文件
- **WHEN** 某实例执行 `grad destroy --name <instance>` 完成销毁
- **THEN** 对应的 `.local/locks/instance-<instance>` 锁文件被安全移除, 且后续针对同名实例的并发 `grad up` 仍保持互斥安全
