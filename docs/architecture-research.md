# Sub2API 账号质量监控插件：官方仓库深度调研与零源码侵入架构设计

> **调研基准**：`Wei-Shaw/sub2api` `main` 分支最新提交 `0f66714`（`VERSION = 0.2.25`，252+ SQL Migrations）  
> **红线约束**：100% 零修改 Sub2API 源码，不 Fork / 不 Patch / 不重新编译 Sub2API，插件支持独立安装、启用、停用、卸载。  
> **文档定位**：本报告同时作为架构调研结论（Architecture Research）与前后端并行研发的接口契约（Interface Contract）。

---

## 1. Sub2API 最新版本与整体架构调研

### 1.1 版本与技术栈

通过只读检视官方仓库 `/tmp/sub2api-ref` 核实：

| 维度 | 实测版本 / 实现 | 代码证据 |
| :--- | :--- | :--- |
| 最新版本 | `v0.2.25`（提交 `0f66714`） | `git log -n 1` |
| 后端语言与框架 | Go `1.27.4` + Gin `v1.9.1` + Wire DI | `backend/go.mod` |
| ORM 与数据库 | Ent `v0.14.5` + 原生 `database/sql`（Ops 监控层），PostgreSQL `18-alpine` | `backend/go.mod`, `deploy/docker-compose.yml` |
| 缓存与并发 | Redis `8-alpine` (`go-redis/v9`) | `backend/go.mod`, `deploy/docker-compose.yml` |
| 原生插件运行时 | HashiCorp `go-plugin v1.8.0` (gRPC) | `backend/go.mod`, `backend/pkg/pluginapi/v1/plugin.proto` |
| 前端技术栈 | Vue `3.5.43` + TypeScript `5.6` + Vite `5` + Pinia + Vue Router `4` + Tailwind CSS `3.4` (`darkMode: 'class'`) + `@tanstack/vue-virtual v3.13` | `frontend/package.json`, `frontend/tailwind.config.js` |

### 1.2 前端静态资源托管与 CSP 策略

1. **嵌入式打包 (`go:embed`)**：
   - 前端构建产物编译进 Go 二进制的 `frontendFS`（`backend/internal/web/embed_on.go:29-30`：`//go:embed all:dist`）。
   - `FrontendServer.Middleware()`（`embed_on.go:87-118`）跳过 `/api/`、`/v1/`、`/v1beta/`、`/responses` 等 API 路由，对所有 SPA 路由返回动态注入配置后的 `index.html`。
   - `overrideDir`（`data/public`）**仅**对 `distFS` 中已存在的非 `index.html` 静态文件生效，`index.html` 与 SPA 路由永远走 `serveIndexHTML()`（`embed_on.go:103-106`），因此无法通过 `data/public/index.html` 覆盖首页 HTML。
2. **站点设置中无自定义 JS/CSS/Head 注入能力**：
   - 完整核查了 `backend/internal/handler/dto/settings.go`（`SystemSettings` 与 `PublicSettings` 全量字段）：官方**没有**提供自定义 `<head>`、自定义 `<script>` 或自定义 CSS 配置项；仅提供 `custom_menu_items`（侧边栏独立外链/页面）和 `home_content`。
3. **内容安全策略（CSP）实测结论（关键利好）**：
   - `DefaultCSPPolicy`（`backend/internal/config/config.go:38`）与 `SecurityHeaders` 中间件（`backend/internal/server/middleware/security_headers.go:111-152`）：
     ```text
     script-src 'self' __CSP_NONCE__ https://challenges.cloudflare.com ...;
     style-src 'self' 'unsafe-inline' ...;
     connect-src 'self' ... https:;
     frame-ancestors 'none';
     ```
   - `SecurityHeaders` 在每个 HTML 请求上生成随机 nonce 并替换 `__CSP_NONCE__`，同时 `embed_on.go:214` 将该 nonce 填入 `window.__APP_CONFIG__` 内联脚本。
   - **关键架构发现**：`DefaultCSPPolicy` 的 `script-src` 包含 `'self'` 且**未启用** `'strict-dynamic'`。这意味着由反向代理在同源路径下注入的外部脚本标签：
     ```html
     <script defer src="/plugins/account-quality/assets/loader.js?v=..."></script>
     ```
     **无需任何内联脚本、无需弱化或修改 Sub2API 的 CSP 策略即可直接合法执行**！并且为了防御极少数运维人员自定义了包含 `'strict-dynamic'` 的严格 CSP，反向代理层还可以自动从上游响应头 `Content-Security-Policy` 中提取当次请求的 `'nonce-<val>'` 并附加到注入的 `<script nonce="...">` 标签上。

---

## 2. Sub2API 原生插件机制评估（实事求是结论）

### 2.1 官方原生插件系统现状

`v0.2.25` **确实内置了一套原生插件系统**（`docs/PLUGIN_DEVELOPMENT.md`、`backend/pkg/pluginapi/v1/plugin.proto`、`backend/internal/service/plugin_manager.go`、`backend/internal/handler/admin/plugin_handler.go`、`frontend/src/views/admin/PluginsView.vue`）：
- 插件打包为带 Ed25519 签名的 `.s2plugin` ZIP 包（含 `manifest.json`、目标平台 Go 二进制、静态 `ui/` 目录）。
- 宿主通过 `hashicorp/go-plugin` 启动插件子进程，提供 `TransportPlugin` gRPC 接口与 `HostService`（KV 存储、`ListAccounts`、`ResolveOutboundIdentity`）。
- 管理端提供 `/admin/plugins` 页面，支持上传安装、灰度启用、停用、卸载，以及点击「配置」弹出独立模态框。

### 2.2 原生机制为何**无法**满足本项目需求（硬性代码边界）

逐行核查宿主代码后确认存在 **3 个不可逾越的硬性限制**：

| 需求项 | 原生 `.s2plugin` 能力现状 | 代码证据 | 结论 |
| :--- | :--- | :--- | :--- |
| **全平台账号遥测（Claude / OpenAI / Gemini / Grok / Antigravity / API Key 等）** | 清单校验硬编码**仅允许** `openai.oauth.outbound_transport.v1`（`platform == "openai"` 且 `account_type == "oauth"`），其他任何能力声明在安装阶段即报错拒绝。 | `backend/internal/service/plugin_manifest.go:171-175` | **不支持** |
| **捕获真实 TTFT 与错误率** | gRPC `TransportPlugin` 仅是 OpenAI OAuth 的出站 HTTP 传输替代，不接收全局请求回调，也无数据库或 Ops 遥测访问接口。 | `backend/pkg/pluginapi/v1/plugin.proto:7-39` | **不支持** |
| **在「账号管理」表格中注入新列** | 插件 UI 被强制隔离在 `PluginsView.vue` 的弹窗 `<iframe sandbox="allow-scripts" referrerpolicy="no-referrer">` 中，opaque origin (`null`)、`connect-src 'none'`，仅能通过 `postMessage` Bridge 调用 `config.load/save/test`、`plugin.status`、`ui.resize`、`ui.notify`。 | `frontend/src/views/admin/PluginsView.vue:315-326, 600-695`, `backend/internal/handler/admin/plugin_handler.go:254` | **完全不可能** |

> **诚实结论**：Sub2API 当前原生 `.s2plugin` 机制仅面向「OpenAI OAuth 出站传输层替换 + 隔离配置页」，**不具备**全局质量遥测 Hook 或扩展「账号管理」表格列的能力。因此，在不修改 Sub2API 任何源码的前提下，必须采用 **独立 Sidecar 插件网关 + 无侵入边缘注入（Edge Injector）** 架构。

---

## 3. 后端数据与遥测现实核查（核心突破发现）

经深度核查 Sub2API 的数据库 Schema、Migrations 及全部网关转发代码，得出一个**极其关键的架构利好结论**：

> **Sub2API 在其 PostgreSQL 数据库中已经原生、准确、全平台地记录了 TTFT、耗时、成功数、失败请求（4xx/5xx/超时）以及多账号 Failover 过程中的每一次上游失败尝试！**

### 3.1 成功请求与 TTFT：`usage_logs` 表

- **Schema 证据**：`backend/ent/schema/usage_log.go:32-193`
- **关键字段**：
  - `account_id` (`BIGINT NOT NULL`) — 精确归因到实际服务该请求的账号
  - `model` / `requested_model` / `upstream_model` — 支持按模型下钻分析
  - `stream` (`BOOLEAN`)、`request_type` (`SMALLINT`) — 区分流式 / 非流式 / WS v2 / 图片
  - `first_token_ms` (`INT NULL`) — 真实首字延迟（TTFT），已覆盖 Claude/Anthropic、OpenAI Chat/Responses/WS/Images/Grok、Gemini、Antigravity、Bedrock 全网关路径（例如 `openai_gateway_cc_pipeline.go:341-343` 严格排除 usage-only chunk，仅记录首个实际输出 token 到达耗时）
  - `duration_ms` (`INT NULL`) — 端到端请求总耗时
  - `input_tokens`, `output_tokens`, `cache_creation_tokens`, `cache_read_tokens`, `created_at`
- **写入语义**：`usage_logs` **只记录成功的请求**，失败请求**不会**写入 `usage_logs`。
- **已有复合索引（免建索引，零侵入）**：
  - `idx_usage_logs_account_created_at ON usage_logs(account_id, created_at)`（`migrations/010_add_usage_logs_aggregated_indexes.sql:2`）
  - `idx_usage_logs_created_at ON usage_logs(created_at)`（`migrations/001_init.sql:171`）

### 3.2 失败请求与 Failover 归因：`ops_error_logs` 表（关键核查）

- **Schema 证据**：`migrations/033_ops_monitoring_vnext.sql:69-134`、`migrations/034_ops_upstream_error_events.sql`、`migrations/036_ops_error_logs_add_is_count_tokens.sql`、`migrations/038_*`、`migrations/079_*`。
- **采集机制**：`OpsErrorLoggerMiddleware`（`backend/internal/handler/ops_error_logger.go:1077-1265`）通过异步批量队列将错误持久化到 `ops_error_logs`。
- **默认开关**：`ops_monitoring_enabled` **默认开启**（fail-open，`backend/internal/service/ops_service.go:181, 207`）。
- **覆盖三类完整失败场景**：
  1. **客户端可见错误（`status_code >= 400`）**：包括上游 429 限流、401/403 鉴权失败、500/502/503/529 上游故障、超时/网络错误等，记录 `account_id`, `status_code`, `upstream_status_code`, `error_phase`, `error_type`, `error_owner` (`provider` / `client` / `platform`), `severity`, `is_business_limited`, `is_count_tokens`, `error_message`, `upstream_error_message`, `network_error_type`, `duration_ms`, `time_to_first_token_ms`。
  2. **已通过 Failover 恢复的上游失败（`status_code < 400`，如 200）**：`logOpsRecoveredUpstream`（`ops_error_logger.go:1134, 1291-1404`）在请求对客户端返回 HTTP 200、但中途发生过账号失败切流（如账号 A 429 → 切到账号 B 成功）时，**依然会在 `ops_error_logs` 写入一条 `status_code=200`、`error_owner='provider'` 且带有完整 `upstream_errors` 数组的记录**！
  3. **流式 HTTP 200 已提交后的带内错误（In-band SSE Error）**：`logOpsStreamError`（`ops_error_logger.go:1127-1133, 1427`）补记流中断/流内失败。
- **核心技术洞察 — 避免多账号 Failover 漏统计**：
  - `ops_error_logs.upstream_errors` 是 `JSONB` 数组，每个元素对应一次真实的上游账号尝试（`OpsUpstreamErrorEvent`，`ops_upstream_context.go:424-480`）：
    ```json
    {
      "at_unix_ms": 1732450000123,
      "platform": "anthropic",
      "account_id": 42,
      "account_name": "claude-pro-01",
      "upstream_status_code": 429,
      "kind": "failover",
      "stage": "upstream",
      "message": "rate_limit_error: ..."
    }
    ```
  - 如果一次客户端请求先在账号 A 失败（429）、再在账号 B 失败（502）、最后在账号 C 成功或失败，**顶层 `ops_error_logs.account_id` 只记录最后一个失败账号**，而 `upstream_errors` JSONB 数组完整保留了 A、B（以及 C）的每一次尝试！
  - 因此，插件统计单账号错误数与错误类型分布时，必须采用 Sub2API 自身在 `ops_repo_trends.go:66-70` 验证过的 `CROSS JOIN LATERAL jsonb_array_elements(...)` 展开策略：
    - 当 `jsonb_typeof(upstream_errors) = 'array' AND jsonb_array_length(upstream_errors) > 0` 时，按数组元素中的 `(ev->>'account_id')::bigint` 逐条归因到对应账号（同时记录其是否属于已恢复的 failover 错误）；
    - 当 `upstream_errors` 为空/`NULL` 且顶层 `account_id IS NOT NULL` 时，回退到顶层 `account_id` + `COALESCE(upstream_status_code, status_code)`；
    - 默认口径剔除客户端自身业务限制（`is_business_limited = true` 且 `error_owner = 'client'`）及 `is_count_tokens = true`，防止用户余额不足或参数错误污染账号自身质量分（详情抽屉中仍可查看明细）。
- **已有复合索引（免建索引，零侵入）**：
  - `idx_ops_error_logs_account_time ON ops_error_logs(account_id, created_at DESC)`（`migrations/033_ops_monitoring_vnext.sql:481`）
  - `idx_ops_error_logs_created_at ON ops_error_logs(created_at DESC)`（`migrations/033_ops_monitoring_vnext.sql:471`）

### 3.3 账号实时状态：`accounts` 表

- `backend/ent/schema/account.go:116-184` 已持久化：`status` (`active` / `error` / `disabled`), `error_message`, `schedulable`, `rate_limited_at`, `rate_limit_reset_at`, `overload_until`, `temp_unschedulable_until`, `temp_unschedulable_reason`, `last_used_at`。插件可结合这些实时状态与时间窗口遥测，给出更准确的账号健康度诊断。

### 3.4 数据采集方案对比与选型结论

| 方案 | 精度（TTFT + 失败 + Failover） | 对推理热路径影响 | 零改源码 | 运维复杂度 | 结论 |
| :--- | :--- | :--- | :---: | :---: | :--- |
| **A. 只读 PostgreSQL 遥测聚合引擎（`usage_logs` + `ops_error_logs` + `accounts`）** | **最高**：100% 覆盖全部平台、SSE/WS、所有 4xx/5xx/超时及 Failover 中间尝试，精确 `account_id` 归因 | **0 ms**（完全旁路，只读查询 + 短 TTL 缓存） | 100% | 极低（只需只读 PG 连接） | **推荐主方案** |
| B. 上游出站代理劫持（改每账号 `proxy_id`/`base_url`） | 中：难以覆盖 OAuth/WS/TLS 指纹 | 高：增加网络跳数、破坏 `utls` 指纹与单点故障风险 | 需改动所有账号配置 | 极高 | 否决 |
| C. 客户端入口反向代理抓取指标 | 低：入口无法知道 Sub2API 内部调度了哪个 `account_id`，也看不到被 Failover 掩盖的账号失败 | 中 | 是 | 中 | 否决 |
| D. 解析 Docker stdout 日志 | 低：格式不稳定，缺少全量 `first_token_ms`，需挂载 `docker.sock` 安全风险大 | 低 | 是 | 高 | 否决 |

> **边界兜底处理**：若运维人员在 Sub2API 系统设置中手动关闭了 `ops_monitoring_enabled = false`，插件通过读取 `settings` 表即时感知，在 API 响应中返回 `data_completeness.ops_monitoring_enabled = false` 与清晰提示，前端展示「运维监控未开启，错误率数据暂缺」警示，**绝不误导为 0% 错误率**。

---

## 4. 前端「账号管理」页面 DOM 与接口分析

### 4.1 路由与组件结构

- **页面路由**：`/admin/accounts`（`frontend/src/router/index.ts:540`，组件 `frontend/src/views/admin/AccountsView.vue`）。
- **数据接口**：`GET /api/v1/admin/accounts?page=1&page_size=20&...`（`frontend/src/api/admin/accounts.ts:45-73`），标准信封 `{ code: 0, message: "success", data: { items: [...], total, page, page_size, pages } }`。
- **鉴权机制**（`frontend/src/api/client.ts:43-47` & `backend/internal/server/middleware/admin_auth.go:29-91`）：
  - 浏览器端将 JWT 存储在 `localStorage.getItem('auth_token')`，每次请求携带 `Authorization: Bearer <token>`。
  - 也支持 `x-api-key: <admin-api-key>`。
  - **免共享密钥的零侵入鉴权设计**：插件后端收到管理端请求时，直接将请求头中的 `Authorization`（或 `x-api-key`）透传给内网 Sub2API 的 `GET /api/v1/auth/me`（校验 `data.role === "admin"`）或对 `x-api-key` 校验 `GET /api/v1/admin/accounts?page=1&page_size=1`，并以 `SHA-256(credential)` 为键在内存中缓存鉴权结果 30 秒。**无需共享 `JWT_SECRET`，原生兼容 Sub2API 令牌撤销与管理员权限体系**。

### 4.2 表格 DOM 契约（`DataTable.vue` 关键实测）

检视 `frontend/src/components/common/DataTable.vue`（第 1-262 行）和 `AccountsView.vue`（第 195-450、1839-1879 行）：

1. **天然行标识 `data-row-id`（重大利好）**：
   - `AccountsView.vue:200` 传入 `row-key="id"`。
   - `DataTable.vue:210-215` 在桌面端渲染的每一行 `<tr>` 上都自带：
     ```html
     <tr data-row-id="123" data-index="0" class="hover:bg-gray-50 dark:hover:bg-dark-800">
     ```
   - 插件**无需**解析名称或猜测行号，直接从 `tr.getAttribute('data-row-id')` 读取精确的 `account_id`！
2. **列顺序与粘性列约束**：
   - 首列为 `select`（复选框），第二列为 `name`（左侧固定），**最后一列永远是 `actions`（右侧粘性固定列）**，其余列可通过用户的 `hiddenColumns` 动态隐藏/显示。
   - 因此，插件注入的列（`<th>` 与 `<td>`）**必须插入在最后一列 `actions` 之前**（即 `insertBefore(..., tr.lastElementChild)`），避免破坏右侧粘性操作列与 `DataTable.vue:329` 对 `td:last-child` 的测量逻辑！
3. **虚拟滚动兼容（`virtualize-threshold="50"`）**：
   - 当每页条数 ≥ 50 时，`DataTable.vue` 启用 `@tanstack/vue-virtual`，在 `<tbody>` 顶部/底部插入 `<tr aria-hidden="true"><td colspan="..."></td></tr>` 占位行，并在滚动时动态挂载/卸载 `<tr data-row-id="...">`。
   - 插件必须：
     - 忽略带 `aria-hidden="true"` 或无 `data-row-id` 的占位/空态/骨架行（并对 `td[colspan]` 动态增加注入列数以保持表格对齐）；
     - 通过 `MutationObserver` 监听 `<tbody>` 的 `childList` 变化，配合 `requestAnimationFrame` 批量将新滚动出来的行从内存缓存中 O(1) 渲染，绝不因滚动触发重复 API 请求。
4. **移动端卡片视图（`< 768px`）**：
   - 窄屏下 `DataTable.vue:2-91` 渲染卡片列表而非 `<table>`，每张卡片内含 `[data-field="id"]`（内容为 `#123`）及操作区边框；插件可据此识别 `account_id` 并在操作区上方注入紧凑的「账号质量摘要条」。
5. **明暗主题同步**：
   - Sub2API 使用 Tailwind `darkMode: 'class'`（`<html class="dark">`），主色 `#14b8a6`，深色背景 `#0f172a` / `#1e293b`。插件所有样式采用独立前缀 `s2p-aq-*` 并监听 `<html>` 的 `class` 属性变化或直接利用 `.dark .s2p-aq-*` 选择器，零冲突无缝适配明暗主题。

---

## 5. 零源码侵入插件系统架构设计

### 5.1 架构总览

本方案构建一个 **100% 独立仓库、零修改 Sub2API 源码** 的插件平台（`sub2api-plugin-host`）及首个官方级业务插件 `account-quality`。

```mermaid
flowchart LR
    Browser["Admin Browser\n(/admin/accounts)"]
    Client["LLM API Clients\n(/v1/messages, /v1/chat/completions, /responses)"]

    subgraph Edge["Edge Layer (Zero-Mod Entry)"]
        Host["sub2api-plugin-host\n(Go Single Binary / Sidecar)\n1. Reverse Proxy & HTML Injector\n2. Plugin Lifecycle Manager\n3. Account Quality Telemetry API"]
    end

    subgraph Stock["Unmodified Official Sub2API Stack"]
        S2A["weishaw/sub2api:latest\n(Stock Binary, Zero Patch)"]
        PG[("PostgreSQL 18\nusage_logs / ops_error_logs / accounts")]
        Redis[("Redis 8")]
    end

    subgraph PluginData["Plugin Isolated Storage"]
        State["plugin-state.json / plugins/<id>/\n(Install/Enable/Config/Assets)"]
    end

    Browser -->|"HTTPS/HTTP"| Host
    Client -->|"Zero-copy Pass-through (SSE/WS)"| Host
    Host -->|"Upstream Proxy"| S2A
    Host -->|"Read-Only SQL\n(default_transaction_read_only=on)"| PG
    Host -->|"Admin Auth Verify (/api/v1/auth/me)"| S2A
    Host <-->|"Plugin Registry & Config"| State
    S2A <--> PG
    S2A <--> Redis
```

### 5.2 两种部署模式（均 100% 零修改 Sub2API）

1. **模式一：一体化 Sidecar 网关模式（默认推荐，一键 `docker compose` 开箱即用）**
   - `sub2api-plugin-host` 对外监听（如 `:8088` 或前置接管 `:8080`），透传所有请求到 `SUB2API_UPSTREAM_URL`（支持 SSE 零缓冲流式 `FlushInterval: -1` 与 WebSocket 透传）。
   - **关键性能保护**：仅拦截响应为 `text/html` 且非 API 路径的 SPA 首页，在 `</body>` 前动态注入已启用插件的 `<script defer src="/plugins/<id>/assets/loader.js?v=<hash>">`；所有 `/v1/*`、`/responses` 等 LLM 流量零缓冲直通。
   - **独立生命周期即刻生效**：插件被 `disable` 或 `uninstall` 后，HTML 注入立即停止，无需重启 Sub2API，也无需重启插件进程。
2. **模式二：已有 Nginx / Caddy 反代集成模式（LLM 流量零额外跳数）**
   - 如果用户已有 Nginx/Caddy 放在 Sub2API 前面，只需将 `/api/plugins/*` 与 `/plugins/*` 路由转发给 `sub2api-plugin-host`，并在 Nginx/Caddy 中对 HTML 路由配置一行 `sub_filter '</body>' '<script defer src="/plugins/bootstrap.js"></script></body>'`。
   - `/plugins/bootstrap.js` 由 `sub2api-plugin-host` 动态生成（仅列出当前 `enabled` 的插件脚本；若全部停用则返回空注释 `/* no active plugins */`），同样实现热插拔启用/停用/卸载，同时 LLM 推理流量完全不经过插件容器！

> **两种模式共享同一份 `sub2api-plugin-host` 二进制与前端插件包，彻底消除架构分歧。**

### 5.3 插件包结构与独立生命周期（Install / Enable / Disable / Uninstall）

插件以独立目录或 `.tar.gz` / `.zip` 压缩包形式分发，遵循统一清单契约 `plugin.json`：

```text
plugins/
└── account-quality/
    ├── plugin.json              # 插件清单（ID、版本、兼容范围、挂载点、默认配置）
    ├── assets/
    │   ├── loader.js            # 前端注入入口（IIFE/ESM，自包含）
    │   └── loader.css           # 独立前缀 s2p-aq-* 样式表
    └── README.md
```

**`plugin.json` 清单契约**：
```json
{
  "schema_version": 1,
  "id": "account-quality",
  "name": "账号质量监控 (Account Quality)",
  "version": "1.0.0",
  "description": "在账号管理页面实时展示各账号 TTFT、错误率、健康等级与错误明细诊断。",
  "author": "sub2api-plugin-team",
  "compatible_sub2api": ">=0.2.0",
  "capabilities": [
    "telemetry.postgres.readonly",
    "ui.route.inject:/admin/accounts"
  ],
  "frontend": {
    "entry_js": "assets/loader.js",
    "entry_css": "assets/loader.css",
    "mount_routes": ["/admin/accounts"]
  },
  "default_config": {
    "default_window": "1h",
    "auto_refresh_seconds": 30,
    "include_recovered_failovers": true,
    "auth_error_immediate_unhealthy": true,
    "min_sample_count": 5,
    "thresholds": {
      "ttft_p95_good_ms": 2000,
      "ttft_p95_warn_ms": 5000,
      "error_rate_good_pct": 2.0,
      "error_rate_warn_pct": 10.0
    }
  }
}
```

**生命周期状态机与操作接口**：

| 操作 | CLI 命令 (`s2pctl`) | HTTP API（管理员鉴权） | 行为保证 |
| :--- | :--- | :--- | :--- |
| **安装 (Install)** | `s2pctl install ./account-quality.tar.gz` | `POST /api/plugins/install` | 校验清单与 SHA-256，解压到插件目录，初始状态 `disabled`，不触碰 Sub2API |
| **启用 (Enable)** | `s2pctl enable account-quality` | `POST /api/plugins/account-quality/enable` | 状态切为 `enabled`；立即激活 API 路由与 `/plugins/bootstrap.js` / HTML 注入 |
| **停用 (Disable)** | `s2pctl disable account-quality` | `POST /api/plugins/account-quality/disable` | 状态切为 `disabled`；API 返回 `404`；HTML 停止注入；保留配置，已打开页面收到停用信号后自动卸载 DOM |
| **卸载 (Uninstall)** | `s2pctl uninstall account-quality [--purge]` | `DELETE /api/plugins/account-quality` | 必须先停用（或自动停用），移除插件包与状态记录，Sub2API 恢复 100% 原始状态 |
| **状态查询 (List)** | `s2pctl list` | `GET /api/plugins` | 返回所有已安装插件的元数据、状态、健康检查与配置 |

---

## 6. 核心接口契约（架构师 × 运维 PM 共同定稿 · Single Source of Truth）

所有 API 响应统一遵循 Sub2API 风格信封：`{ "code": 0, "message": "success", "data": ... }`，错误时返回标准 HTTP 状态码与 `{ "code": <http_status>, "message": "...", "reason": "..." }`。

### 6.1 鉴权约定

- 所有 `/api/plugins/*`（除 `/api/plugins/health` 与公开静态资源 `/plugins/*`）均需管理员认证：
  - 请求头携带 `Authorization: Bearer <sub2api_jwt>`（前端直接读取 `localStorage.getItem('auth_token')`）或 `x-api-key: <sub2api_admin_key>`。
  - 插件后端通过内网请求 Sub2API `GET /api/v1/auth/me` 验证 `role === "admin"`（或对 `x-api-key` 校验 `GET /api/v1/admin/accounts?page=1&page_size=1`），30s LRU 缓存，key = `SHA256(credential)`。

### 6.2 批量获取账号质量指标（表格主接口）

- **Endpoint**：`POST /api/plugins/account-quality/metrics/batch`
- **Request Body**：
  ```json
  {
    "account_ids": [101, 102, 103],
    "window": "1h",
    "include_recovered_failovers": true
  }
  ```
  - `window` 允许枚举：`15m` | `1h` | `6h` | `24h` | `7d`（缺省时取配置 `default_window`）。
  - `account_ids` 单次上限 200（匹配分页最大页大小），自动去重并过滤非正整数。
- **Response `data`**：
  ```json
  {
    "window": "1h",
    "window_start": "2026-11-24T13:30:00Z",
    "window_end": "2026-11-24T14:30:00Z",
    "generated_at": "2026-11-24T14:30:02Z",
    "cache_hit": false,
    "data_completeness": {
      "ops_monitoring_enabled": true,
      "warning": ""
    },
    "thresholds": {
      "min_sample_count": 5,
      "auth_error_immediate_unhealthy": true,
      "ttft_p95_good_ms": 2000,
      "ttft_p95_warn_ms": 5000,
      "error_rate_good_pct": 2.0,
      "error_rate_warn_pct": 10.0
    },
    "items": {
      "101": {
        "account_id": 101,
        "health_grade": "healthy",
        "health_score": 96,
        "health_reasons": [],
        "total_requests": 248,
        "success_count": 245,
        "error_count": 3,
        "recovered_failover_count": 2,
        "client_visible_error_count": 1,
        "error_rate_pct": 1.21,
        "success_rate_pct": 98.79,
        "error_429_count": 2,
        "error_auth_count": 0,
        "error_5xx_count": 1,
        "error_timeout_count": 0,
        "error_other_4xx_count": 0,
        "error_other_count": 0,
        "ttft_sample_count": 230,
        "ttft_avg_ms": 612,
        "ttft_p50_ms": 540,
        "ttft_p95_ms": 1380,
        "ttft_p99_ms": 1820,
        "duration_p50_ms": 4120,
        "duration_p95_ms": 11850,
        "last_error_at": "2026-11-24T14:22:10Z",
        "last_error_age_sec": 472,
        "last_error_status": 429,
        "last_error_type": "rate_limit_error",
        "last_error_recovered": true,
        "last_error_summary": "rate_limit_error: Too many requests",
        "account_runtime_status": "active",
        "is_rate_limited_now": false,
        "is_overloaded_now": false,
        "is_temp_unsched_now": false,
        "runtime_recover_at": null
      }
    }
  }
  ```
- **可空字段约定（严防 0 值误导）**：
  - `error_rate_pct`、`success_rate_pct`：`*float64`；当 `total_requests == 0` 或 `ops_monitoring_enabled == false` 时恒为 `null`；可计算时 `error_rate_pct = round(error_count * 100 / total_requests, 2)`，`success_rate_pct = round(100 - error_rate_pct, 2)`（二者之和恒为 `100.00`）。
  - `health_score`：`*int`（0~100）；当 `health_grade` 为 `idle` 或 `insufficient` 时可为 `null`。
  - `ttft_avg_ms` / `ttft_p50_ms` / `ttft_p95_ms` / `ttft_p99_ms` / `duration_p50_ms` / `duration_p95_ms`：`*int`；无有效样本时为 `null`。
  - `last_error_at` (`*string`, RFC3339)、`last_error_age_sec` (`*int64`, 由服务端 `generated_at - last_error_at` 计算)、`last_error_status` (`*int`)、`runtime_recover_at` (`*string`, RFC3339，取当前仍未过期的 `rate_limit_reset_at` / `overload_until` / `temp_unschedulable_until` 最晚值)。
- **MECE 错误分桶恒等式**：
  - `error_timeout_count + error_429_count + error_auth_count + error_5xx_count + error_other_4xx_count + error_other_count === error_count`
- **5 级健康度 `health_grade` 判定优先级与原因码 `health_reasons`**：
  1. **`unhealthy`（红）**：命中以下任一条件（并记录全部命中原因码）：
     - `account_runtime_status == 'error'` → `"account_status_error"`
     - `auth_error_immediate_unhealthy && error_auth_count >= 1` → `"auth_error_detected"`（即使样本 `< min_sample_count` 也立即标红预警）
     - `ops_monitoring_enabled && total_requests >= min_sample_count && error_rate_pct >= error_rate_warn_pct` → `"high_error_rate"`
     - `ttft_sample_count >= min_sample_count && ttft_p95_ms >= ttft_p95_warn_ms` → `"high_ttft_p95"`
  2. **`degraded`（黄）**：非 `unhealthy`，且命中以下任一条件：
     - `is_rate_limited_now` → `"rate_limited_now"`
     - `is_overloaded_now` → `"overloaded_now"`
     - `is_temp_unsched_now` → `"temp_unsched_now"`
     - `ops_monitoring_enabled && total_requests >= min_sample_count && error_rate_pct >= error_rate_good_pct` → `"elevated_error_rate"`
     - `ttft_sample_count >= min_sample_count && ttft_p95_ms >= ttft_p95_good_ms` → `"elevated_ttft_p95"`
  3. **`idle`（灰）**：非 `unhealthy`/`degraded`，且 `total_requests == 0` → `["no_traffic"]`。
  4. **`insufficient`（浅灰）**：非 `unhealthy`/`degraded`，且命中：
     - `!ops_monitoring_enabled` → `["ops_monitoring_disabled"]`（错误率盲区绝不显示绿色健康）
     - 或 `0 < total_requests < min_sample_count` → `["low_sample_count"]`。
  5. **`healthy`（绿）**：其余情况（`health_reasons: []`）。

### 6.3 单账号质量详情下钻（抽屉面板接口）

- **Endpoint**：`GET /api/plugins/account-quality/accounts/:id/detail?window=1h&include_recovered_failovers=true`
- **时间分桶规则 (`timeseries`)**：`15m`→1m×15、`1h`→5m×12、`6h`→30m×12、`24h`→1h×24、`7d`→6h×28（服务端补齐空桶，保证前端折线/柱图时间轴连续）。
- **Response `data`**：
  ```json
  {
    "window": "1h",
    "window_start": "2026-11-24T13:30:00Z",
    "window_end": "2026-11-24T14:30:00Z",
    "generated_at": "2026-11-24T14:30:02Z",
    "data_completeness": {
      "ops_monitoring_enabled": true,
      "warning": ""
    },
    "account_meta": {
      "id": 101,
      "name": "claude-pro-us-01",
      "platform": "anthropic",
      "type": "oauth",
      "status": "active",
      "schedulable": true,
      "error_message": null,
      "rate_limit_reset_at": null,
      "overload_until": null,
      "temp_unschedulable_until": null,
      "temp_unschedulable_reason": null,
      "last_used_at": "2026-11-24T14:29:55Z"
    },
    "summary": { "...同 Batch 单条 AccountQualityMetric..." },
    "timeseries": [
      {
        "bucket": "2026-11-24T14:00:00Z",
        "success_count": 42,
        "error_count": 1,
        "recovered_failover_count": 1,
        "error_rate_pct": 2.33,
        "ttft_avg_ms": 580,
        "ttft_p50_ms": 520,
        "ttft_p95_ms": 1290
      }
    ],
    "error_breakdown": [
      { "category": "429", "status_code": 429, "error_type": "rate_limit_error", "count": 2, "recovered_count": 2 },
      { "category": "5xx", "status_code": 502, "error_type": "upstream_error", "count": 1, "recovered_count": 0 }
    ],
    "model_breakdown": [
      {
        "model": "claude-sonnet-4-5",
        "total_requests": 180,
        "success_count": 178,
        "error_count": 2,
        "error_rate_pct": 1.11,
        "ttft_sample_count": 175,
        "ttft_avg_ms": 560,
        "ttft_p50_ms": 510,
        "ttft_p95_ms": 1310
      }
    ],
    "recent_errors": [
      {
        "occurred_at": "2026-11-24T14:22:10Z",
        "request_id": "req_01abc...",
        "model": "claude-sonnet-4-5",
        "status_code": 429,
        "error_category": "429",
        "error_type": "rate_limit_error",
        "recovered_by_failover": true,
        "message": "Too many requests (upstream 429)"
      }
    ]
  }
  ```
  - `model_breakdown`：窗口内 Top 10 模型（按 `total_requests DESC`）。
  - `recent_errors`：窗口内最近 20 条错误，`error_category` 取值枚举 `429` | `auth` | `5xx` | `timeout` | `4xx` | `other`，`message` 服务端截断至 300 字符。

### 6.4 插件配置读写接口

- `GET /api/plugins/account-quality/config` — 获取当前配置（默认窗口、自动刷新周期、是否计入已恢复 Failover、`auth_error_immediate_unhealthy`、`min_sample_count` 及各项阈值）
- `PUT /api/plugins/account-quality/config` — 校验范围并原子保存配置到本地持久化文件（不写入 Sub2API DB）

### 6.5 关键 SQL 聚合设计（高性能 + 源码实证精度 + 只读安全）

1. **连接约束**：数据库连接池初始化显式设置 `default_transaction_read_only=on` 与 `statement_timeout=3000ms`，杜绝任何意外写操作或慢查询拖垮 Sub2API 主库。
2. **成功与 TTFT 聚合**（命中复合索引 `idx_usage_logs_account_created_at(account_id, created_at)`）：
   - 源码核实：`stream = false`（非流式）与部分图片请求 `first_token_ms` 为 `NULL`（`openai_gateway_forward.go:1246,1293`、`gemini_messages_compat_service.go:1313`），极端毫秒级截断可能写入 `0`；因此 TTFT 统计统一过滤 `first_token_ms IS NOT NULL AND first_token_ms > 0`，`duration_ms` 过滤 `duration_ms IS NOT NULL AND duration_ms > 0`。
   - 已知边界说明：SSE 流已下发 `message_start` 计量 token 后中途失败且未 failover 时，Sub2API 为防漏计费会同时写部分用量至 `usage_logs`（`gateway_upstream_response.go:692-721`）并写错误至 `ops_error_logs`。沿用 Sub2API 官方 Ops 看板口径（`ops_repo_dashboard.go:128`：`total = success + error`），不做高开销跨表反连接，避免主库性能退化。
   ```sql
   SELECT
     account_id,
     COUNT(*) AS success_count,
     COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
     ROUND(AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT AS ttft_avg_ms,
     ROUND(percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT AS ttft_p50_ms,
     ROUND(percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT AS ttft_p95_ms,
     ROUND(percentile_cont(0.99) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT AS ttft_p99_ms,
     ROUND(percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::INT AS duration_p50_ms,
     ROUND(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::INT AS duration_p95_ms
   FROM usage_logs
   WHERE account_id = ANY($1)
     AND created_at >= $2 AND created_at < $3
   GROUP BY account_id;
   ```
3. **错误、多账号 Failover 归因与 MECE 状态分桶**（命中 `idx_ops_error_logs_created_at`）：
   - 源码核实要点：`ops_error_logs.network_error_type` 在当前 v0.2.25 Go 代码中**从未赋值**；真实传输/超时错误写入 `upstream_errors` 时携带 `kind IN ('request_error', 'first_output_timeout')`（`upstream_status_code = 0`）或 HTTP `408`/`504`；账号 OAuth/凭证刷新失败可能 `upstream_status_code = 0` 但携带 `stage = 'account_auth'` / `kind = 'credential_failover'` / `error_phase = 'account_auth'`。
   - **MECE `CASE WHEN` 分类逻辑**（先匹配显式超时与 429/Auth，避免 "OAuth token timeout" 这类消息把 401 误判为网络超时）：
   ```sql
   WITH raw_events AS (
     -- 路径 1：存在 upstream_errors JSONB 数组时，逐条展开每个失败账号尝试（覆盖多跳 Failover 与已恢复 Failover）
     SELECT
       (ev->>'account_id')::BIGINT AS account_id,
       COALESCE(NULLIF(ev->>'upstream_status_code', '')::INT, o.upstream_status_code, o.status_code, 0) AS err_status,
       COALESCE(NULLIF(ev->>'kind', ''), '') AS err_kind,
       COALESCE(NULLIF(ev->>'stage', ''), '') AS err_stage,
       COALESCE(o.error_phase, '') AS err_phase,
       COALESCE(o.error_type, 'upstream_error') AS err_type,
       COALESCE(NULLIF(ev->>'message', ''), o.upstream_error_message, o.error_message, '') AS err_msg,
       (COALESCE(o.status_code, 0) < 400) AS is_recovered,
       COALESCE(o.network_error_type, '') AS net_err_type,
       o.model,
       o.request_id,
       o.created_at
     FROM ops_error_logs o
     CROSS JOIN LATERAL jsonb_array_elements(o.upstream_errors) AS ev
     WHERE o.created_at >= $2 AND o.created_at < $3
       AND o.upstream_errors IS NOT NULL
       AND jsonb_typeof(o.upstream_errors) = 'array'
       AND jsonb_array_length(o.upstream_errors) > 0
       AND COALESCE(o.is_count_tokens, false) = false
       AND NOT (COALESCE(o.is_business_limited, false) = true AND COALESCE(o.error_owner, '') = 'client')
       AND (ev->>'account_id') ~ '^[0-9]+$'

     UNION ALL

     -- 路径 2：无 upstream_errors 数组时，回退顶层 account_id
     SELECT
       o.account_id,
       COALESCE(o.upstream_status_code, o.status_code, 0) AS err_status,
       '' AS err_kind,
       '' AS err_stage,
       COALESCE(o.error_phase, '') AS err_phase,
       COALESCE(o.error_type, 'error') AS err_type,
       COALESCE(o.upstream_error_message, o.error_message, '') AS err_msg,
       (COALESCE(o.status_code, 0) < 400) AS is_recovered,
       COALESCE(o.network_error_type, '') AS net_err_type,
       o.model,
       o.request_id,
       o.created_at
     FROM ops_error_logs o
     WHERE o.created_at >= $2 AND o.created_at < $3
       AND o.account_id = ANY($1)
       AND (o.upstream_errors IS NULL OR jsonb_typeof(o.upstream_errors) <> 'array' OR jsonb_array_length(o.upstream_errors) = 0)
       AND COALESCE(o.status_code, 0) >= 400
       AND COALESCE(o.is_count_tokens, false) = false
       AND NOT (COALESCE(o.is_business_limited, false) = true AND COALESCE(o.error_owner, '') = 'client')
   ),
   classified AS (
     SELECT
       *,
       CASE
         WHEN err_status IN (408, 504)
           OR err_kind IN ('request_error', 'first_output_timeout')
           OR net_err_type <> ''
           THEN 'timeout'
         WHEN err_status = 429 OR err_type = 'rate_limit_error'
           THEN '429'
         WHEN err_status IN (401, 403)
           OR err_stage = 'account_auth'
           OR err_kind = 'credential_failover'
           OR err_phase = 'account_auth'
           OR err_type IN ('authentication_error', 'permission_error', 'forbidden_error')
           THEN 'auth'
         WHEN err_status IN (0, 502, 503)
           AND lower(err_msg) ~ '(timeout|deadline exceeded|unexpected eof|connection reset|connection refused|tls handshake|dial tcp)'
           THEN 'timeout'
         WHEN (err_status >= 500 AND err_status < 600)
           OR err_type IN ('overloaded_error', 'service_unavailable', 'service_unavailable_error')
           THEN '5xx'
         WHEN err_status >= 400 AND err_status < 500
           THEN '4xx'
         ELSE 'other'
       END AS err_category
     FROM raw_events
     WHERE account_id = ANY($1)
       AND ($4::BOOL = true OR is_recovered = false)
   )
   SELECT
     account_id,
     COUNT(*) AS error_count,
     COUNT(*) FILTER (WHERE is_recovered) AS recovered_failover_count,
     COUNT(*) FILTER (WHERE NOT is_recovered) AS client_visible_error_count,
     COUNT(*) FILTER (WHERE err_category = 'timeout') AS error_timeout_count,
     COUNT(*) FILTER (WHERE err_category = '429') AS error_429_count,
     COUNT(*) FILTER (WHERE err_category = 'auth') AS error_auth_count,
     COUNT(*) FILTER (WHERE err_category = '5xx') AS error_5xx_count,
     COUNT(*) FILTER (WHERE err_category = '4xx') AS error_other_4xx_count,
     COUNT(*) FILTER (WHERE err_category = 'other') AS error_other_count
   FROM classified
   GROUP BY account_id;
   ```
4. **缓存与防雪崩**：
   - 使用 `singleflight.Group` + 分窗口内存 TTL 缓存（`15m`/`1h`: 5s，`6h`/`24h`: 15s，`7d`: 30s），按 `(sorted_account_ids_hash, window, include_recovered)` 缓存批量结果；`accounts` 实时状态查询走主键 `WHERE id = ANY($1)`（< 2ms）。

### 6.6 前端插件挂载契约（`window.__SUB2API_PLUGINS__`）

为支持未来多插件协同以及干净停用/卸载，前端注入脚本统一实现如下轻量运行时契约：

```ts
interface Sub2APIPluginRuntime {
  version: '1.0';
  register(plugin: {
    id: string;
    routes: string[]; // e.g. ['/admin/accounts']
    mount(ctx: { route: string; rootEl: HTMLElement }): void;
    unmount(): void;
  }): void;
  unmount(pluginId: string): void;
  unmountAll(): void;
}
```

- **稳定 DOM 挂载锚点（已核实 `TablePageLayout.vue` & `DataTable.vue`）**：
  1. **顶部单行「质量监控工具栏」锚点**：以 `prepend` 方式插入 `.table-scroll-container`（`TablePageLayout.vue:15`）作为其**首个子节点**（位于 Vue `AccountBulkActionsBar` 注释锚点之前，设置 `flex-shrink: 0` + 底部分割线）。该位置不触发 `.table-page-layout` 的 `gap-6` 垂直浪费、不受表格横向滚动影响、且绝不干扰 Vue 3 对 `AccountBulkActionsBar` 或 `<tr>` 的虚拟 DOM Patch。
  2. **表格 3 个注入列（约 384px，插入于右侧粘性 `actions` 列 `lastElementChild` 之前）**：
     - **列 1 — `TTFT 延迟` (~120px)**：主值 `P50 / P95`，副信息样本数；
     - **列 2 — `错误率 / 成功率` (~132px)**：主值错误率（或未开监控/无流量占位），副信息成功率与 429/Auth/5xx/超时 迷你标签；
     - **列 3 — `质量状态` (~132px)**：5 级健康徽章（`healthy`/`degraded`/`unhealthy`/`insufficient`/`idle`）+ 实时受限恢复倒计时/最近错误摘要；点击任一单元格打开右侧「账号质量诊断抽屉」。
  3. **虚拟滚动 / 空态 / 骨架行保护**：对 `tr[aria-hidden="true"] td[colspan]` 与空态行 `td[colspan]` 记录原始值于 `data-s2p-orig-colspan` 并动态 `+3`；加载骨架阶段（`[aria-busy="true"]`）暂缓注入；**严禁**对 Vue 管理的 `<tr>` 做 DOM 节点重排（本页汇总过滤仅通过 CSS 类高亮/视觉置灰或侧边异常速览抽屉实现）。
- **零侵入清理保障**：所有插件创建的 DOM 节点均携带 `data-s2p-plugin="account-quality"` 属性；路由切离 `/admin/accounts` 或插件停用时，`unmount()` 一键移除全部节点、断开 `MutationObserver`、清理定时器并恢复所有 `colspan`。

---

## 7. 关键风险与缓解措施

| 风险点 | 影响 | 架构缓解措施 |
| :--- | :--- | :--- |
| Sub2API 未来小版本调整 `AccountsView` 表格样式 | 列插入错位或样式不协调 | 仅依赖稳定语义锚点（`table thead tr`, `tbody tr[data-row-id]`, `lastElementChild` 操作列）；独立 CSS 前缀 `s2p-aq-*`；若找不到锚点则优雅降级不报错不破坏原页面 |
| 超大流量实例查询 `usage_logs` / `ops_error_logs` 耗时增加 | 接口变慢或影响主库 | 强制只读连接 + `statement_timeout=3s` + `singleflight` + 5s~15s 内存缓存 + 仅查当前页可见 `account_ids`（默认 20 条） |
| 运维关闭了 Sub2API 的 `ops_monitoring_enabled` | `ops_error_logs` 停止写入 | 查询 `settings` 表实时检测该开关，响应带 `data_completeness.ops_monitoring_enabled=false`，前端显式提示而非误报 0% 错误率 |
| 反向代理对压缩 HTML 做注入导致乱码 | 页面无法加载 | 仅对 `Accept: text/html` 非 API 路由上游请求移除 `Accept-Encoding`（或显式解压/重算 `Content-Length` 并移除冲突的 `ETag`），API 与静态资源原样零拷贝透传 |
| 管理员 Token 过期或非管理员访问插件接口 | 越权风险 | 每次调用透传验证 Sub2API `/api/v1/auth/me` 且校验 `role === "admin"`；401 时前端静默暂停轮询 |
