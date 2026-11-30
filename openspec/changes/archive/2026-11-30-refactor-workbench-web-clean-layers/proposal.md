# Proposal

## Why

当前三域工作台前端 (`web/`) 虽已遵循视觉与组件 Token 基线, 但在软件架构层面缺失 `src/hooks/` 与 `src/domain/` 分层, 导致多项工程缺陷: `RunEvidencePanel.tsx` (913 行), `RunDetailPage.tsx` (739 行) 与 `DraftEditor.tsx` (605 行) 混写委托图环检测, 限额计算, 轮询状态机, 13 个 `useState` prop 镜像与大段 JSX; `src/api/agent.ts` 与 `src/api/http.ts` 混入中文 UI 文案, `sessionStorage` 幂等状态与模块级可变全局回调; 9 个带 `AbortSignal` 参数的 GET API 仅 1 处传入, 导致页面卸载/切参和 2.5s `setInterval` 轮询存在竞态与刷新闪烁; 缺少根级 React `ErrorBoundary`, 401 时出现内联告警与全局 toast 双重弹窗; 前端手动维护的 DTO, 状态词典与错误码已与 `openapi.json` 发生漂移, `P1`/`P2` 目录价格在 5 个文件重复硬编码. 需依据 `AGENTS.md` 工程准则完成前端分层解耦, 契约单源对齐与异步/异常治理.

## What Changes

- **BREAKING**: 建立清晰的 `web/src/domain/` 与 `web/src/hooks/` 分层:
  - 将纯协议/业务规则移入 `src/domain/` (`evidence.ts` 委托树层级/环检测/单调收缩/有效限额计算, `run.ts` 轮询判定与动作权限枚举, `traces.ts` 工具轨迹结构化分类, `validation.ts` 草稿与对话输入校验), 清除 `src/api/agent.ts` 中的中文 UI 文案与 `src/lib/format.ts` 中的业务校验规则, 消除全部 `eslint-disable react-refresh/only-export-components`.
  - 在 `src/hooks/` 抽象通用异步资源与安全轮询 hooks (`useAsyncResource`, `usePollingResource`), 全站接入 `AbortController` 取消在途请求, 彻底消除 `OperationTracker`/`RunDetailPage` 重叠轮询竞态与手动刷新白屏闪烁.
- **BREAKING**: 拆解巨型组件并消除透传 props:
  - 将 `RunEvidencePanel.tsx` 拆分为 5 个独立高内聚视图组件并复用 `DataTable`, 将 `RunStepsList`/`ToolTracesList` 移出 `RunDetailPage.tsx`, 用 keyed state/reducer 重构 `DraftEditor.tsx` (消除 `useEffect([draft])` prop 镜像与过去时间戳/非法 DID 空格校验漏洞), 抽出共用的 ID 查询表单与 `KeyValueList` 空项过滤能力;
  - 消除 `AppShell` 透传 5 个认证 props 至 `Topbar`, 解除 `DecisionsTimelineView` 对 `useAuth()` 的隐式耦合, 清理 `StatusBadge` 中的领域状态硬编码.
- **BREAKING**: 单源契约与全局异常治理:
  - 以 `platform/service/api/workbench/openapi.json` 作为单一事实源建立类型/错误码对齐机制 (补齐缺失的后端规范错误码, 按领域拆分状态枚举替代单一扁平小写 map, 合并 `Draft`/`DraftEdit` 重复定义, 将 `P1`/`P2` 目录标签收敛为单一元数据表);
  - 在 `App.tsx` 引入根级 React `ErrorBoundary`, 统一错误/toast 通知模块 (消除 18+ 处硬编码 duration 与 401 双重弹窗, 统一 `FormattedApiError` 并在 `ErrorState` 支持展示 `decisionId`), 消除 `src/api/http.ts` 模块级可变全局回调与 `AuthContext` 渲染期 ref 赋值, 修复 `App.tsx` 无权 `homePath` 回退, `DataTable` 筛选分页未重置, `CopyButton` 定时器未清理及幂等键 `sessionStorage` 规范化/失效边界.

## Capabilities

### New Capabilities

无.

### Modified Capabilities

- `domain-web-workbench`: 强化工作台前端的分层解耦 (`api` / `domain` / `hooks` / `features` / `pages`), 请求取消与无重叠安全轮询, 根级错误边界与单一错误提示策略, 以及基于 OpenAPI 单一事实源的类型/状态/错误码契约一致性.

## Impact

- 推荐在第 2 阶段 (`enforce-domain-dip-and-decompose-services`) 稳定 `service/api/workbench/openapi.json` 与统一 HTTP 错误码映射后实施 (也可并行开发大部分纯前端分层重构).
- 受影响路径: `web/src/api/`, `web/src/domain/`, `web/src/hooks/`, `web/src/features/`, `web/src/pages/`, `web/src/components/`, `web/src/lib/`, `web/src/App.tsx`, `web/AGENTS.md` 及前端单测与浏览器回归套件 (`mise run web:check`, `mise run web:test:browser`).
