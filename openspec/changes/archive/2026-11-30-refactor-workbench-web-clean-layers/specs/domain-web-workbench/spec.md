# Spec Delta

## ADDED Requirements

### Requirement: 前端分层架构与 OpenAPI 单源契约

工作台前端 (`web/`) SHALL 按 `api/` (纯 HTTP 传输), `domain/` (纯协议证据/委托图/轨迹/校验规则), `hooks/` (异步加载与轮询), `features/` (高内聚业务模块) 与 `pages/` (薄布局组合) 单向分层, 严禁在纯传输层混入中文 UI 文案, `sessionStorage` 或模块级可变全局回调. 前端 DTO, 按业务域区分的状态词典, 商品目录与错误码映射 SHALL 以 `openapi.json` 为单一事实源同步核对, 消除手工漂移与多处硬编码.

#### Scenario: 前端契约与后端 OpenAPI 保持单源同步

- **WHEN** 运行前端契约与领域单元测试 (`mise run web:test`)
- **THEN** 前端类型, 端点路径与规范错误码清单与 `platform/service/api/workbench/openapi.json` 一致, 委托图分析, 限额计算与输入校验均在零 React 依赖的 `src/domain/` 中独立通过测试

### Requirement: 请求取消安全轮询与根级异常聚合

工作台前端所有异步加载与状态轮询 SHALL 统一绑定 `AbortController`, 在组件卸载或参数切换时取消在途请求, 禁止 `setInterval` 重叠并发轮询覆盖新状态, 手动刷新时保留已有内容而非整页回退骨架屏. 应用根层 SHALL 配置 React `ErrorBoundary` 兜底渲染异常, 统一错误与通知策略使单次失败不重复弹出内联告警与多重 toast, 并在错误展示组件中可核对 `code`, `requestId` 与 `decisionId`.

#### Scenario: 页面切换与轮询期间取消在途请求且无重叠覆盖

- **WHEN** 用户在运行详情页或操作追踪页频繁切换 ID, 手动刷新或离开页面, 且后端响应存在乱序延迟
- **THEN** 离开或切参时自动中止旧请求 (`AbortSignal`), 轮询仅在前一次请求完成后调度下一次, 过时响应不得覆盖当前视图或触发重复终态通知
- **AND** 手动刷新已加载视图时保持原内容可见并展示轻量刷新态, 不整屏回退至骨架屏

#### Scenario: 渲染异常兜底与单次失败不重复报错

- **WHEN** 某后端返回异常结构触发渲染期错误, 或接口返回 `401` / 业务拒绝码 (附带 `decisionId`)
- **THEN** 根级 `ErrorBoundary` 呈现可恢复的错误界面而非白屏崩溃
- **AND** `401` 与业务拒绝按统一错误聚合规则仅做一次清晰反馈, 错误态完整展示 `code`, `requestId` 与可用的 `decisionId`

## MODIFIED Requirements

### Requirement: 工作台前端组件体系, 双主题与完整交互状态

工作台 Web 前端 SHALL 遵循 `web/AGENTS.md` 的 "Quiet Tool / Modern SaaS" 工程与视觉基线, 基于强类型组件体系与语义 Design Tokens 构建浅色与暗色双模式界面, 保持 L3 后端与 L4 智能体客户端分离. 界面 SHALL 提供无认证 props 逐层透传的 `AppShell`, 承载登录, 管理, 采购对话与五类拆分解耦的证据视图, 保证完整状态反馈, 筛选重置后正确的表格分页与 WCAG 2.2 AA 可访问性; 通用 pattern 组件 SHALL 不硬编码协议状态字符串.

#### Scenario: 浅色与暗色主题切换且无首屏闪烁

- **WHEN** 用户首次访问工作台或手动切换浅色/暗色主题后刷新页面
- **THEN** 页面在首屏渲染前通过符合严格 CSP 的外链初始化脚本应用 `dark` 类与 `color-scheme`, 无白屏闪烁
- **AND** 浅色与暗色模式下所有文本, 边框, 徽章与表格行均使用语义 token, 保持对比度与视觉层级清晰

#### Scenario: 完整状态矩阵, 响应式布局与键盘可访问性

- **WHEN** 用户在 320px, 768px, 1024px 与 1440px 视口宽度下分别经历数据加载, 空数据, 请求错误, 表格筛选分页切换, 表单提交与危险操作确认流程, 或仅使用键盘 (Tab / Enter / Esc) 操作主流程
- **THEN** 数据页面依次呈现 Skeleton 加载态, 含下一步引导的 EmptyState 空态与含原因, `requestId`/`decisionId` 及重试按钮的错误态, 筛选条件变化时分页正确重置至第 1 页, 异步按钮展示 pending 并防重复提交, 危险操作 (如暂停委托或变更域资格) 提供二次确认弹窗
- **AND** 各视口宽度下零横向溢出, 所有交互控件具备清晰的 `focus-visible` 焦点环与语义 HTML/ARIA 属性
