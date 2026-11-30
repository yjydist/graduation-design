# Tasks

## 1. 建立 `src/domain/` 与 OpenAPI 单源契约层

- [x] 1.1 在 `web/src/api/` 重构 `ApiClient` 实例替代模块级可变全局 `csrfProvider`/`unauthorizedHandler` 回调, 将中文错误文案与 `sessionStorage` 幂等逻辑迁出纯传输层, 合并 `Draft`/`DraftEdit` 重复类型并收窄 `RunStep`/`Run` 状态与 `allowedActions` 联合类型, 增加对照 `platform/service/api/workbench/openapi.json` 的契约测试覆盖接口路径, 字段与全量规范错误码, 运行 `mise run web:test` 验证 `api.test.ts` 通过
- [x] 1.2 新建 `web/src/domain/` (`evidence.ts`, `run.ts`, `traces.ts`, `validation.ts`, `catalog.ts`, `idempotency.ts`), 将委托层级/环检测/单调收缩/有效限额计算, 轮询判定, 工具轨迹分类, 草稿/对话校验 (修复过去时间戳与含空格 DID 校验漏洞), 规范化幂等键缓存与失效边界, 按域拆分的状态词典及单一 `P1`/`P2` 目录元数据迁入纯 TS 层, 清理 `src/api/agent.ts` 中的中文文案与 `src/lib/format.ts` 中的业务校验规则, 编写纯域单元测试并运行 `mise run web:test` 验证通过

## 2. 建立 `src/hooks/` 安全异步加载与轮询抽象

- [x] 2.1 新建 `web/src/hooks/useAsyncResource.ts` 与 `web/src/hooks/usePollingResource.ts`, 统一接线 `AbortController` 在卸载或参数变化时取消在途请求, 使用串行递归 `setTimeout` 彻底消除 `setInterval` 重叠并发竞态, 支持保留旧数据的轻量刷新态与统一 `FormattedApiError` 返回, 使用 Vitest fake timers 编写单测覆盖乱序延迟, 切参取消与卸载清理并通过 `mise run web:test`
- [x] 2.2 重构 `AuthContext.tsx` 消除渲染期修改 `sessionRef.current`, 改为通过 Context 向 `ApiClient` 提供 CSRF 与单次 401 处理; 新建 `web/src/lib/notify.ts` 集中管理 toast 默认时长与去重策略, 在 `web/src/App.tsx` 包裹根级 React `ErrorBoundary` 并修正无权时的 `homePath` 回退逻辑, 运行 `mise run web:test` 验证异常边界与单次 401 提示测试通过

## 3. 拆解巨型业务组件并消除透传与通用组件污染

- [x] 3.1 拆解 913 行 `RunEvidencePanel.tsx` 为 5 个高内聚视图组件 (`PurchaseView`, `IdentityView`, `DisclosuresView`, `DelegationsView`, `DecisionsTimelineView`) 与薄壳容器, 在 `PurchaseView` 复用 `DataTable`, 将 `canAuditDecisions` 由父层注入 `DecisionsTimelineView` 解耦 `useAuth`, 消除所有 `eslint-disable react-refresh/only-export-components`, 运行 `mise run web:check` 验证通过
- [x] 3.2 拆解 739 行 `RunDetailPage.tsx` (抽离 `RunStepsList` 与 `ToolTracesList`) 与 605 行 `DraftEditor.tsx` (改为 keyed reducer 表单状态, 消除 13 个 `useState` 与 `useEffect([draft])` prop 镜像), 全部页面 (`RunDetailPage`, `RunsListPage`, `DecisionsAuditPage`, `ManagementPage`, `ChatPage`, `OperationTracker`) 切换至 `useAsyncResource`/`usePollingResource` 并抽出共用的 `IdLookupForm` 组件, 修复 `ChatPage` 同 `draftId` 跳过刷新问题与重复弹窗问题, 运行 `mise run web:check` 验证通过
- [x] 3.3 清理通用组件与模式层: 消除 `AppShell.tsx` 透传 5 个认证 props 给 `Topbar`, 剥离 `StatusBadge.tsx` 中的协议状态字符串硬编码 (改为显式 semantic tone), 为 `KeyValueList.tsx` 增加 `omitEmpty` 过滤选项并修复 `CopyButton` 卸载期 `clearTimeout`, 为 `ErrorState.tsx` 增加 `decisionId` 展示, 修复 `DataTable.tsx` 筛选变更后分页未重置至第 1 页, 更新 `web/AGENTS.md` 目录分层说明并运行 `mise run web:check` 验证通过

## 4. 构建与端到端浏览器回归验证

- [x] 4.1 运行 `mise run web:check`, `mise run web:build` 与 `mise run web:test:browser` 验证类型检查, ESLint, 全量单测, 严格 CSP 构建产物及浏览器端到端回归全部通过
