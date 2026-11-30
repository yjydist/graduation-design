# Design

## Context

详见 `proposal.md`. `web/` 已建立清晰的视觉 Token 和 shadcn/ui 基础组件, 但缺少业务抽象层 (`src/domain/`, `src/hooks/`), 导致视图组件膨胀 (`RunEvidencePanel.tsx` 913 行, `RunDetailPage.tsx` 739 行, `DraftEditor.tsx` 605 行), API 层混入中文文案与全局可变状态, `AbortSignal` 几乎未接线, 以及前端类型/错误码与 `platform/service/api/workbench/openapi.json` 发生手工漂移.

## Goals / Non-Goals

**Goals:**

- 落地清晰的前端五层单向依赖: `api/` -> `domain/` -> `hooks/` -> `features/` -> `pages/` (共用无业务耦合的 `components/ui`, `components/patterns`, `components/app` 与 `lib/`).
- 实现零重叠竞态, 自动取消在途请求 (`AbortController`) 的通用异步数据与轮询 hooks.
- 拆解巨型证据/运行/草稿组件, 消灭 `AppShell` 认证 props 透传与 `DraftEditor` `useEffect` prop 镜像反模式.
- 以 `openapi.json` 为单一事实源同步 DTO, 按域区分状态枚举与全量错误码, 建立根级 `ErrorBoundary` 与唯一错误通知策略.

**Non-Goals:**

- 不改动 `web/AGENTS.md` 规定的视觉设计系统, 颜色 Token, 字体或路由语义.
- 不引入重型外部状态管理库 (如 Redux) 或第二套 UI 组件库, 优先以 React 19 内置能力与精简自定义 hooks 实现深模块.

## Decisions

### 决策 1: 前端清晰目录分层与职责边界

```text
web/src/
  api/          <-- 纯 HTTP 传输与 OpenAPI 对齐契约 (无中文文案, 无 sessionStorage, 无可变全局回调)
    client.ts   <-- ApiClient 实例 (通过 Context/工厂注入 CSRF 与 401 处理, 取代模块级全局变量)
    types.ts    <-- 与 platform/service/api/workbench/openapi.json 严格对齐并经校验脚本核对
    backend.ts  <-- L3 工作台 REST 接口
    agent.ts    <-- L4 对话/草稿/运行接口 (移除 classifyToolTrace 中文 UI 逻辑)
  domain/       <-- 纯 TypeScript 领域规则 (零 React 依赖, 可直接高覆盖率单测)
    evidence.ts <-- resolveHopLevel, resolveEffectiveCeilingMinor, findInvalidAncestor, narrowing checks
    run.ts      <-- shouldPollRun, allowedActions 强类型枚举, 幂等键规范化构造
    traces.ts   <-- 工具轨迹结构化分类 (返回强类型 kind + payload, 由 UI 层映射本地化文案)
    validation.ts <-- 草稿/对话输入校验 (从 lib/format.ts 迁出, 修复过期时间戳与含空格 DID 校验)
    catalog.ts  <-- 单一商品目录/域标签/按域拆分的状态词典与全量错误码映射
  hooks/        <-- 通用 React 生命周期与异步数据封装
    useAsyncResource.ts   <-- 统一 AbortController, loading/refreshing 分离与 FormattedApiError
    usePollingResource.ts <-- 串行递归 setTimeout (杜绝 setInterval 并发重叠) + 卸载取消 + 终态边沿回调
  features/     <-- 按业务域拆分的高内聚视图组件
    evidence/   <-- 拆分为 PurchaseView, IdentityView, DisclosuresView, DelegationsView, DecisionsTimelineView 与薄壳 RunEvidencePanel
    procurement/<-- DraftEditor (keyed state/reducer), RunStepsList, ToolTracesList
    management/ <-- OperationTracker (复用共享 IdLookupForm 与 usePollingResource)
  components/   <-- 纯展示原语与 pattern (StatusBadge 仅接受显式 semantic tone, 去掉领域状态字符串分支)
  pages/        <-- 薄布局与路由编排
```

### 决策 2: 消除模块级可变全局状态与双重错误提示

- **选择**:
  - 将 `src/api/http.ts` 中模块级可变 `csrfProvider` 与 `unauthorizedHandler` 改为封装在 `ApiClient` 实例/React Context 中 (消除渲染期 `sessionRef.current` 修改与并发测试串扰); 将幂等键 `sessionStorage` 管理迁入 `src/domain/idempotency.ts` (使用稳定键排序序列化, 区分真实 `grantRevision` 与缺失值, 并在终态成功或确定性 4xx 拒绝后清理/轮换).
  - 建立 `src/lib/notify.ts` 集中管理 toast 默认时长与去重策略: 401 会话失效统一由 `AuthContext` 处理并跳转登录 (单次提示), 页面级表单/加载错误优先走内联 `ErrorState` 或单次 toast, 彻底消除双弹窗; `ErrorState.tsx` 增加可选 `decisionId` 展示.
  - 在 `App.tsx` 顶层包裹 React `ErrorBoundary`, 并修正 `homePath` 计算逻辑 (仅在用户具备对应权限时回退至 `/management`, 否则落至合法默认页或 `/forbidden`).

### 决策 3: OpenAPI 单源契约核对与组件减负

- **选择**:
  - 增加轻量契约校验脚本/单测 (在 `web/src/api/` 单测中直接读取 `platform/service/api/workbench/openapi.json` 或由其生成类型清单), 自动核对所有接口路径, DTO 必填/枚举字段与错误码集合, 防止 `KNOWN_ERROR_MESSAGES` 和 `types.ts` 再次与后端漂移.
  - 合并 `Draft` 与 `DraftEdit` 为基础字段组合 (`DraftFields`). 从 OpenAPI 生成运行与步骤状态, 委托控制动作, 身份/披露/委托证据状态, 决策结果与订单状态的联合类型, 由 TypeScript 检查各状态词典的覆盖范围.
  - 给 `KeyValueList` 增加 `omitEmpty` 选项消除 ~200 行重复的条件展开样板; 给 `DataTable` 在筛选/行集变更时自动重置 `page` 至 1; 给 `CopyButton` 补齐卸载期 `clearTimeout`; 让 `AppShell` 通过 `topbar` slot (或 `Topbar` 直接消费 `useAuth()`) 消除 5 个透传 props; `DecisionsTimelineView` 改由父层传入 `canAuditDecisions: boolean` 解耦 `useAuth()`.
  - 运行详情刷新时, 证据读取失败则保留同一运行最近成功加载的证据与所选标签页, 并展示可重试的内联错误. ID 查询表单对在途 ID 展示查询中状态并阻止重复提交, 允许提交新 ID 以取消旧请求.

## Risks / Trade-offs

- [拆分 `RunEvidencePanel` 与重构 `DraftEditor` 涉及较多测试选择器或导入路径] -> 保留 `RunEvidencePanel` 公开 props 契约并同步更新单测与 `web:test:browser` 浏览器回归用例, 确保所有五类证据视图与操作交互零回归.
- [从 `setInterval` 改为串行递归 `setTimeout` 轮询需适配 Vitest fake timers 测试] -> 在 `usePollingResource.test.ts` 中使用 `vi.useFakeTimers()` 显式验证慢响应无并发重叠, 切换 ID 取消旧请求及卸载清理定时器.
