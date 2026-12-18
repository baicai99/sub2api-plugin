# Sub2API 账号质量监控插件：运维指标体系与 UI/UX 产品规格说明书

> [!NOTE]
> **历史基线冻结声明（Initial Monitor → v1.4 Product Spec Baseline）**
> 本文档正文冻结于初版监控至 **v1.4** 产品规格基线（4 列监控布局与早期阈值设定），保留供指标定义与 MECE 分类口径追溯。当前线上实现已演进以下重要变化，现行权威规范与界面说明请以 [AGENTS.md](../AGENTS.md)、[README.md](../README.md) 及 [plugins/account-quality/README.md](../plugins/account-quality/README.md) 为准：
> - **5 列监控表格与校准默认阈值**：`/admin/accounts` 已在原有 4 列基础上新增第 2 列 **输出速度（TPS, `Tok/s`）**，形成「TTFT 延迟 / 输出速度 / 错误率与成功率 / 缓存命中率 / 质量状态」5 列；默认校准阈值调整为 `min_sample_count: 8`、TTFT P95 `8000 / 20000ms`、错误率 `5% / 15%`；
> - **860px 智能调度与周期评估面板**：在 560px 单账号诊断抽屉之外，新增 860px 侧滑面板，整合 `period.go` 多日周期报告（单日 / 近 7 天 / 本周 / 近 30 天 / 本月 / 自定义，支持逐日明细展开）与 Engine v2 实时评分调度；
> - **Engine v2 与严重 TTFT 熔断**：实时调度默认运行 Engine v2（`T1–T6` 组内分位分档、强制 `>10s` TTFT 与低 TPS 扣分、金丝雀与冷启动探索），并支持经由 `POST /api/v1/admin/accounts/{id}/schedulable` 执行受保护的严重 TTFT 熔断与渐进恢复（默认 `dry_run`）。

> **文档状态**：已定稿（网关运维产品经理 × 系统架构与插件调研专家联合 Sign-Off；v1.4 同步第 5 维「缓存命中率」口径、`/admin/accounts` 第 4 个扩展列与 `/admin/settings` Card 4 可视化规格）  
> **技术基线**：Sub2API `v0.2.25`（零源码修改，Sidecar / 边缘注入架构）  
> **接口与数据真相源**：[architecture-research.md](./architecture-research.md)（第 3、4、6 节）  
> **适用对象**：后端研发、前端研发、QA 测试与网关运维人员

---

## 1. 产品定位与运维核心场景

### 1.1 面向的真实运维痛点

在运营 Claude Pro/Max、OpenAI Plus/Team/Codex、Gemini、Grok、Antigravity 等多平台订阅中转号池时，运维人员在 `/admin/accounts`（「账号管理」）页面临 5 个核心盲区：

1. **「静默慢死」账号难发现**：账号在 Sub2API 中仍显示 `active`，但每次请求频繁触发 429/502 后被 Failover 自动切流到其他账号——客户端虽然收到 HTTP 200，实际首字延迟（TTFT）却因多次切流暴涨。
2. **「致命鉴权错」与「常规限流」混为一谈**：`401/403`（Token 失效、OAuth 过期、账号被封）即使只出现 1 次也需立刻人工处置；而高负载下的零星 `429` 属于正常限流波动，二者告警级别截然不同。
3. **首字延迟（TTFT）无直观感知**：在 Claude Code、Cursor 等流式交互场景，TTFT P95 才是用户体感的核心指标，但原生账号列表未展示延迟分布。
4. **排障链路长**：发现账号异常后，需来回跳转日志页手动按 `account_id` 排查「到底报了什么错」「是全账号挂了还是单个模型被限」「什么时候能自动恢复限流」。
5. **「偷缓存 / 缓存零命中」高成本渠道隐形失血**：部分上游中转或异常渠道在大上下文会话中缓存命中率接近 `0%`，导致 Token 账单成本成倍飙升且响应变慢；同时又不能把天然不支持缓存的短 Prompt（`< 1024` tokens）误判为差账号。

### 1.2 核心设计目标

- **3 秒扫描定位**：在「账号管理」表格中通过 **4 个紧凑高信息密度列（TTFT 延迟、错误率/成功率、缓存命中率、质量状态）+ 顶部单行汇总工具栏（含本页加权平均缓存命中率）**，一眼锁定「异常（红）」「降级（黄）」「高 TTFT」「低缓存命中」「401/403 鉴权告警」账号。
- **15 秒下钻定因**：悬停查看分位与错误速览，点击任意质量单元格打开右侧「账号质量诊断抽屉」，直接定位时序波动、错误分布、模型维度对比及最近 20 条错误明细。
- **100% 真实可测、绝不误导**：所有指标均来自 Sub2API PostgreSQL 原生持久化数据（`usage_logs` + `ops_error_logs` + `accounts` + `settings`），对「无流量」「样本不足」「非流式无 TTFT」「`ops_monitoring_enabled=false`」做严格区分，**绝不用 `0%` 或绿灯掩盖数据盲区**。
- **零侵入与热插拔**：不改动 Sub2API 源码，不干扰 Vue 3 虚拟 DOM 与 `DataTable` 虚拟滚动，插件停用/卸载后页面 100% 还原无残留。

---

## 2. 核心指标体系与精确计算口径

所有指标均以 `(account_id, window, include_recovered_failovers)` 为统计维度。

### 2.1 TTFT 与请求耗时指标

- **数据来源**：`usage_logs`（仅记录成功请求，命中现有复合索引 `idx_usage_logs_account_created_at`）。
- **源码实证边界**：
  - 在 Sub2API `v0.2.25` 中，非流式请求（`stream = false`）与部分图片请求的 `first_token_ms` 写入 `NULL`（不会拷贝 `duration_ms`）；
  - 流式请求采用 `int(time.Since(startTime).Milliseconds())`，极快响应或 mock 场景可能截断为 `0`。
- **精确计算公式**：

| 指标字段 | 含义 | SQL / 计算口径 | 可空规则 |
| :--- | :--- | :--- | :--- |
| `ttft_sample_count` | 有效 TTFT 样本数 | `COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0)` | 非空，无样本为 `0` |
| `ttft_avg_ms` | 平均首字延迟 | `ROUND(AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT` | `ttft_sample_count == 0` 时为 `null` |
| `ttft_p50_ms` | 首字延迟中位数 | `ROUND(percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT` | `ttft_sample_count == 0` 时为 `null` |
| `ttft_p95_ms` | 首字延迟 P95（核心 SLO 指标） | `ROUND(percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT` | `ttft_sample_count == 0` 时为 `null` |
| `ttft_p99_ms` | 首字延迟 P99（极端毛刺） | `ROUND(percentile_cont(0.99) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::INT` | `ttft_sample_count == 0` 时为 `null` |
| `duration_p50_ms` | 端到端总耗时 P50 | `ROUND(percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::INT` | 无有效 `duration_ms` 时为 `null` |
| `duration_p95_ms` | 端到端总耗时 P95 | `ROUND(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::INT` | 无有效 `duration_ms` 时为 `null` |

- **特殊场景展示口径**：
  - **纯非流式账号**（`success_count > 0` 且 `ttft_sample_count == 0`）：TTFT 列主行显示 `非流式`（中性灰），副行兜底展示 `总耗时 P50 {duration_p50}`（若 `duration_p50_ms` 非空）或 `共 {success_count} 次成功`；不参与 TTFT 阈值降级/标红。
  - **混合流量账号**（`0 < ttft_sample_count < success_count`）：正常展示 TTFT 分位，副行与 Tooltip 明确标出有效样本数（如 `流式样本 180 / 245`）。
- **延迟时间格式化规则（前端统一函数 `formatLatency(ms)`）**：
  - `ms === null || ms === undefined` → `—`
  - `ms < 1000` → `{ms}ms`（整数，如 `540ms`）
  - `1000 <= ms < 10000` → `{(ms / 1000).toFixed(2)}s`（保留 2 位小数，如 `1.38s`）
  - `10000 <= ms < 60000` → `{(ms / 1000).toFixed(1)}s`（保留 1 位小数，如 `12.4s`）
  - `ms >= 60000` → `{Math.floor(ms / 60000)}m{Math.round((ms % 60000) / 1000)}s`（如 `1m15s`）

### 2.2 请求量、成功率、错误率与 Failover 归因口径

- **数据来源**：
  - 成功请求：`usage_logs` 按 `account_id` 计数（`success_count`）。
  - 失败尝试：`ops_error_logs` 展开 `upstream_errors` JSONB 数组逐条归因到 `(ev->>'account_id')::BIGINT`；无 `upstream_errors` 数组且 `status_code >= 400` 时回退顶层 `account_id`。
  - **默认噪音剔除**：统一排除 `is_count_tokens = true`（计费预估接口）以及 `is_business_limited = true AND error_owner = 'client'`（用户自身余额不足/配额限制），避免客户端业务限制污染账号自身质量分。
- **Failover 归因模式开关（`include_recovered_failovers`）**：
  - **`true`（默认开启 — 账号真实健康视角）**：统计该账号作为上游尝试时产生的**全部失败**，包含「账号 A 报错 → 自动切流账号 B 返回 200」的已恢复 Failover 错误（`is_recovered = (status_code < 400)`）。该模式可立刻暴露躲在 Failover 背后不断报错拖慢全局响应的病号账号。
  - **`false`（关闭 — 仅客户端可见视角）**：仅统计最终导致客户端收到 `status_code >= 400` 的失败事件（`is_recovered = false`），用于评估对终端用户的直接冲击面。
- **精确计算公式**：

| 指标字段 | 精确公式 | 边界与可空规则 |
| :--- | :--- | :--- |
| `success_count` | 窗口内 `usage_logs` 命中该 `account_id` 的条数 | 非空整数，`>= 0` |
| `recovered_failover_count` | 当 `include_recovered_failovers=true` 时，窗口内归因该账号且 `is_recovered=true` 的失败尝试数；当 `false` 时恒为 `0` | 非空整数，`>= 0` |
| `client_visible_error_count` | 窗口内归因该账号且 `is_recovered=false` 的失败尝试数 | 非空整数，`>= 0` |
| `error_count` | `client_visible_error_count + recovered_failover_count` | 非空整数，`>= 0` |
| `total_requests` | `success_count + error_count`（即该账号在窗口内承担的总上游尝试次数） | 非空整数，`>= 0` |
| `error_rate_pct` | `ROUND(error_count * 100.0 / total_requests, 2)` | 当 `total_requests == 0` **或** `ops_monitoring_enabled == false` 时恒返回 `null` |
| `success_rate_pct` | `ROUND(100.0 - error_rate_pct, 2)` | 与 `error_rate_pct` 同为 `null`；非空时恒满足 `success_rate_pct + error_rate_pct === 100.00` |

> [!NOTE]
> **已知源码边界透明说明（In-band SSE 部分用量双计）**：核查 Sub2API `gateway_upstream_response.go:692-721`（`partialStreamUsageResult`）确认，若流式响应在已收到 `message_start` 并产出部分 token 后发生流中断且未触发 failover，Sub2API 为防漏计费会同时将部分用量写入 `usage_logs` 并将错误写入 `ops_error_logs`。本插件沿用 Sub2API 官方 Ops 看板口径（`ops_repo_dashboard.go:128`：`total = success + error`），不做高开销跨表反连接（实际占比极低 `< 0.1%`），确保主库只读查询始终处于毫秒级。

### 2.3 错误状态码与类型 MECE 分类体系

为了做到**互斥且完备（MECE）**且贴合 Sub2API `v0.2.25` 真实写入字段（源码实证：`network_error_type` 在 Go 代码中未赋值，传输/超时错误写入 `upstream_errors` 时使用 `kind IN ('request_error', 'first_output_timeout')`，鉴权/凭证刷新失败可能 `status=0` 但携带 `stage='account_auth'` / `kind='credential_failover'`），错误按以下 **严格优先级顺序（1 → 7）** 归入 6 个计数桶：

| 优先级 | `error_category` | Batch 计数字段 | SQL 精确匹配条件（互斥顺序） | 覆盖典型错误 | 运维处理优先级与语义 |
| :---: | :---: | :--- | :--- | :--- | :--- |
| 1 | `timeout` | `error_timeout_count` | `err_status IN (408, 504)` OR `err_kind IN ('request_error', 'first_output_timeout')` OR `net_err_type <> ''` | 网关超时、首字超时、显式网络传输失败 | **P1 高**：多为出口代理节点抖动/失效或上游建连超时，需检查绑定代理 |
| 2 | `429` | `error_429_count` | `err_status = 429` OR `err_type = 'rate_limit_error'` | RPM/TPM 限流、并发上限、订阅周期配额耗尽 | **P2 中**：负载或配额触顶，需降低并发/权重或扩充号池 |
| 3 | `auth` | `error_auth_count` | `err_status IN (401, 403)` OR `err_stage = 'account_auth'` OR `err_kind = 'credential_failover'` OR `err_phase = 'account_auth'` OR `err_type IN ('authentication_error', 'permission_error', 'forbidden_error')` | OAuth 令牌失效、Cookie 过期、API Key 吊销、账号封禁/风控 | **P0 紧急**：不会自愈！默认触发 `auth_error_immediate_unhealthy`，需立刻刷新凭证或摘除账号 |
| 4 | `timeout` | `error_timeout_count`（合并入第 1 桶） | `err_status IN (0, 502, 503)` AND `lower(err_msg) ~ '(timeout\|deadline exceeded\|unexpected eof\|connection reset\|connection refused\|tls handshake\|dial tcp)'` | 代理断流、EOF、TLS 握手超时、连接重置（放于 `auth` 之后防 OAuth 超时误判） | **P1 高**：同上，排查代理与网络链路 |
| 5 | `5xx` | `error_5xx_count` | `(err_status >= 500 AND err_status < 600)` OR `err_type IN ('overloaded_error', 'service_unavailable', 'service_unavailable_error')` | 上游 `500/502/503`、Anthropic `529 Overloaded` | **P1/P2**：上游官方波动或过载，观察同平台多账号是否共现 |
| 6 | `4xx` | `error_other_4xx_count` | `err_status >= 400 AND err_status < 500` | `400` Bad Request、`404` 模型不存在、`413/422` 上下文超限 | **P3 低**：通常为模型映射或客户端入参问题，结合模型下钻确认 |
| 7 | `other` | `error_other_count` | `ELSE` | 未知状态码（如 `0` 且无明确特征） | 兜底归类，点击抽屉查看原始错误信息 |

- **恒等校验约束**：
  $$\text{error\_timeout\_count} + \text{error\_429\_count} + \text{error\_auth\_count} + \text{error\_5xx\_count} + \text{error\_other\_4xx\_count} + \text{error\_other\_count} \equiv \text{error\_count}$$

### 2.4 最近错误与账号实时运行态字段

| 类别 | 字段名 | 类型 | 来源与说明 |
| :--- | :--- | :--- | :--- |
| 最近错误 | `last_error_at` | `*string` (RFC3339) | 窗口内最近一次归因该账号的错误时间（受 `include_recovered_failovers` 过滤） |
| 最近错误 | `last_error_age_sec` | `*int64` | 服务端按 `max(0, generated_at - last_error_at)` 计算的秒数，彻底消除客户端时钟偏差 |
| 最近错误 | `last_error_status` | `*int` | 最近一次错误的上游/网关 HTTP 状态码（超时无状态码时可为 `0`） |
| 最近错误 | `last_error_type` | `string` | 最近一次错误类型（如 `rate_limit_error`、`authentication_error`、`first_output_timeout`） |
| 最近错误 | `last_error_recovered` | `bool` | 最近一次错误是否已通过 Failover 恢复 |
| 最近错误 | `last_error_summary` | `string` | 最近一次错误摘要（服务端脱敏/清洗空白并截断至 200 字符） |
| 实时状态 | `account_runtime_status` | `string` | `accounts.status`：`active` \| `error` \| `disabled` |
| 实时状态 | `is_rate_limited_now` | `bool` | `accounts.rate_limit_reset_at > NOW()` |
| 实时状态 | `is_overloaded_now` | `bool` | `accounts.overload_until > NOW()` |
| 实时状态 | `is_temp_unsched_now` | `bool` | `accounts.temp_unschedulable_until > NOW()` |
| 实时状态 | `runtime_recover_at` | `*string` (RFC3339) | 当前未过期的 `rate_limit_reset_at`、`overload_until`、`temp_unschedulable_until` 三者中的最晚时间，用于展示「预计 X 分钟后恢复」 |

- **相对时间格式化规则（`formatRelativeAge(sec)`）**：
  - `< 60s` → `刚刚` 或 `{sec}秒前`
  - `60s .. 3599s` → `{Math.floor(sec/60)}分钟前`
  - `3600s .. 86399s` → `{Math.floor(sec/3600)}小时前`
  - `>= 86400s` → `{Math.floor(sec/86400)}天前`
- **恢复倒计时格式化规则（基于 `runtime_recover_at - generated_at`）**：
  - `<= 60s` → `即将恢复`
  - `61s .. 3599s` → `{Math.ceil(sec/60)}分钟后恢复`
  - `>= 3600s` → `{Math.floor(sec/3600)}小时{Math.ceil((sec%3600)/60)}分后恢复`

### 2.5 统计时间窗口规范

| 窗口枚举 | 界面文案 | 运维适用场景 | 抽屉时序分桶 (`timeseries`) | 后端缓存 TTL |
| :---: | :---: | :--- | :---: | :---: |
| `15m` | `近 15 分钟` | 突发故障抢修、刚刚切代理/换凭证后的即时验证 | `1m × 15 桶` | `5s` |
| **`1h`**（默认） | **`近 1 小时`** | **日常值班巡检与主力排障窗口（灵敏度与样本量最佳平衡）** | **`5m × 12 桶`** | **`5s`** |
| `6h` | `近 6 小时` | 观察半日高峰期限流规律与上游周期性波动 | `30m × 12 桶` | `15s` |
| `24h` | `近 24 小时` | 日级账号稳定性复盘、筛选慢账号降权/淘汰 | `1h × 24 桶` | `15s` |
| `7d` | `近 7 天` | 周级号池质量对比与供应商/代理线路评估 | `6h × 28 桶` | `30s` |

> 服务端对 `timeseries` 自动补齐空桶（零请求桶的 `success_count=0, error_count=0, error_rate_pct=null, ttft_*=null, cache_hit_rate_pct=null`），确保前端时间轴连续、柱状图与折线图断点真实准确。

### 2.6 缓存命中率与跨平台 Token 构成口径（第 5 评分维 · Opt-In）

- **数据来源（零额外索引扫描）**：复用 `usage_logs` 既有单次索引扫描读取 `input_tokens`、`cache_creation_tokens`、`cache_read_tokens`（均为 `INTEGER NOT NULL DEFAULT 0`；在 Sub2API 全平台 `openai` / `anthropic` / `grok` / `gemini` 中，`input_tokens` 均代表**未缓存输入 Token**）。
- **统一可加公式与双口径设计**：
  - **单请求总 Prompt 输入**：$T_i = \text{input}_i + \text{cache\_creation}_i + \text{cache\_read}_i$
  - **展示 / 账单缓存命中率（`cache_hit_rate_pct`）**：$100 \times \sum \text{cache\_read}_i / \sum T_i$（分母为 `0` 时返回 `null`）。
  - **协议级可缓存资格谓词（$E_i$）**：$T_i \ge 1024 \lor \text{cache\_read}_i > 0 \lor \text{cache\_creation}_i > 0$。
  - **评分口径可缓存命中率（`cache_eligible_hit_rate_pct`）**：$100 \times \sum \text{cache\_read}_i / \sum_{i \in E} T_i$（分母为 `0` 时返回 `null`）。自动保护 `< 1024` token 短 Prompt 账号不被误罚，同时精准捉出大上下文 `0%` 缓存的“偷缓存”渠道。
- **反转着色语义（越高越优 · 4 档阈值相对色阶）与低量中性保护**：
  - 与错误率/TTFT 相反，缓存命中率采用**深翠极佳 / 青绿优良 / 琥珀观察 / 告警红偏低** 4 档反转色阶，默认面向编程/Agent 高缓存场景校准 `scoring.cache_rate`（`good_pct = 90%`、`warn_pct = 80%`、`min_input_tokens = 16384`、`min_requests = 8`），并动态派生 `eliteCutoff = (good_pct + 100) / 2`（默认 `95%`）与 `midWarnCutoff = (good_pct + warn_pct) / 2`（默认 `85%`）：
    - **无输入 Token**（`cache_total_input_tokens == 0`）：显示 `—`（弱灰）；
    - **低量中性保护**（`cache_total_input_tokens < min_input_tokens` 或有效资格样本不足）：如实展示百分比但强制使用**中性灰**并标注 `低量`，严禁误标红；
    - `>= eliteCutoff`（默认 `>= 95%`）：深翠绿（`极佳 (S)`）；
    - `[good_pct, eliteCutoff)`（默认 `90% ~ 95%`）：青绿（`优良 (A)`）；
    - `[warn_pct, good_pct)`（默认 `80% ~ 90%`）：表格列呈琥珀黄，Tooltip/抽屉进一步细分 `良好 (B)`（`>= midWarnCutoff`）与 `临界 (C)`（`< midWarnCutoff`）；
    - `< warn_pct`（默认 `< 80%`）：告警红（`偏低`），并在 Tooltip 与诊断抽屉输出 1 行根因提示（高写入预热/切流 vs 零写入疑似剥离/短对话 vs 会话前缀波动）。
  - **动态评分 Opt-In 原则**：`scoring.dimensions.cache_rate` 默认关闭（`false`），开启后以默认相对权重 `0.15` 参与 5 维动态评分（评分核 `engCacheRateScore(r; good_pct, warn_pct)` 对齐 `good=85 / warn=45` 锚点），不破坏既有 4 维配置及每日充值决策树（`daily.go`）。

---

## 3. 健康度分级模型、得分公式与异常高亮规则

### 3.1 默认阈值与配置校验约束

所有阈值支持通过插件配置页或 `PUT /api/plugins/account-quality/config` 实时修改（持久化到插件本地配置，不修改 Sub2API 数据库）：

| 配置键 | 默认值 | 允许范围 / 校验规则 | 运维设定依据 |
| :--- | :---: | :--- | :--- |
| `default_window` | `"1h"` | `15m` \| `1h` \| `6h` \| `24h` \| `7d` | 兼顾时效性与样本统计意义 |
| `auto_refresh_seconds` | `30` | `0`（关闭）或 `10 ~ 300` | 默认 30 秒自动轮询，页面不可见（`document.hidden`）时自动暂停 |
| `include_recovered_failovers` | `true` | `boolean` | 默认纳入已恢复 Failover，防止病号账号隐身 |
| `auth_error_immediate_unhealthy` | `true` | `boolean` | 出现 ≥1 次 `auth`（401/403/凭证失效）即标红，不受 `min_sample_count` 豁免 |
| `min_sample_count` | `5` | 整数 `1 ~ 1000` | 防止冷启动 1 次偶发波动（如 1/1 = 100%）误报 |
| `thresholds.ttft_p95_good_ms` | `2000` | 整数 `100 ~ 60000`，且 `< ttft_p95_warn_ms` | 2s 内流式首字交互体感优秀 |
| `thresholds.ttft_p95_warn_ms` | `5000` | 整数 `200 ~ 120000`，且 `> ttft_p95_good_ms` | ≥5s 首字延迟在编程/对话场景明显卡顿 |
| `thresholds.error_rate_good_pct` | `2.0` | 浮点 `0.0 ~ 100.0`，且 `< error_rate_warn_pct` | ≤2% 属于号池正常偶发抖动范围 |
| `thresholds.error_rate_warn_pct` | `10.0` | 浮点 `0.1 ~ 100.0`，且 `> error_rate_good_pct` | ≥10% 表明账号明显劣化，需排查或降权 |

### 3.2 5 级健康度判定决策树（确定性优先级）

为了避免「账号已经进入 `error` 停摆状态导致窗口内 0 流量，却被误标为灰色 `idle`」或「关闭 Ops 监控导致错误率未知，却被误标为绿色 `healthy`」，后端按以下严格顺序判定 `health_grade` 并收集全部命中原因码至 `health_reasons`：

```mermaid
flowchart TD
    Start["输入: 单账号窗口聚合 + 实时状态 + ops_monitoring_enabled"]
    Start --> CheckUnhealthy{"命中任一 P0/异常条件?\n1. runtime_status == 'error'\n2. auth_immediate && error_auth >= 1\n3. ops_on && total >= min && err_rate >= warn\n4. ttft_samples >= min && ttft_p95 >= warn"}
    CheckUnhealthy -- "是" --> Unhealthy["unhealthy (红 · 异常)"]
    CheckUnhealthy -- "否" --> CheckDegraded{"命中任一降级/波动条件?\n1. rate_limited / overloaded / temp_unsched\n2. ops_on && total >= min && err_rate >= good\n3. ttft_samples >= min && ttft_p95 >= good"}
    CheckDegraded -- "是" --> Degraded["degraded (黄 · 降级)"]
    CheckDegraded -- "否" --> CheckIdle{"total_requests == 0?"}
    CheckIdle -- "是" --> Idle["idle (灰 · 无流量)"]
    CheckIdle -- "否" --> CheckInsuff{"!ops_monitoring_enabled\nOR total_requests < min_sample_count?"}
    CheckInsuff -- "是" --> Insuff["insufficient (浅灰 · 样本不足 / 监控未开)"]
    CheckInsuff -- "否" --> Healthy["healthy (绿 · 健康)"]
```

**`health_reasons` 原因码与前端展示文案映射表（唯一映射源）**：

| `health_reasons` 枚举值 | 对应等级 | 中文简短标签（Badge/Chip） | 详尽提示文案（Tooltip / Drawer） |
| :--- | :---: | :--- | :--- |
| `account_status_error` | `unhealthy` | 账号异常 | 账号当前处于 `error` 停摆状态，已被调度器暂停 |
| `auth_error_detected` | `unhealthy` | 鉴权失败 | 窗口内检测到 {n} 次 401/403 或凭证异常，请立即检查凭据/封禁状态 |
| `high_error_rate` | `unhealthy` | 高错误率 | 错误率 {x}% 达到异常阈值（≥ {warn}%） |
| `high_ttft_p95` | `unhealthy` | 高首字延迟 | TTFT P95 为 {x}，达到异常阈值（≥ {warn}） |
| `rate_limited_now` | `degraded` | 限流冷却中 | 账号当前正处于上游限流冷却期 |
| `overloaded_now` | `degraded` | 过载保护中 | 账号当前处于过载退避期 |
| `temp_unsched_now` | `degraded` | 临时不可调度 | 账号当前处于临时不可调度状态 |
| `elevated_error_rate` | `degraded` | 错误率偏高 | 错误率 {x}% 高于健康阈值（≥ {good}%） |
| `elevated_ttft_p95` | `degraded` | 首字偏慢 | TTFT P95 为 {x}，高于健康阈值（≥ {good}） |
| `no_traffic` | `idle` | 无流量 | 所选时间窗口内暂无请求记录 |
| `ops_monitoring_disabled` | `insufficient` | 监控未开启 | Sub2API 已关闭 Ops 监控，错误率数据暂缺，无法判定为健康 |
| `low_sample_count` | `insufficient` | 样本不足 | 窗口内仅 {total} 次请求（少于最小样本数 {min}），暂不触发阈值告警 |

### 3.3 `health_score`（0~100 综合健康分）计算公式

为保证抽屉排序、质量概览与健康等级单调一致，后端按以下确定性公式计算 `health_score`（`*int`）：

1. **空值条件**：当 `health_grade` 为 `idle` 或 `insufficient` 时，`health_score = null`。
2. **基准扣分计算**（初始 `score = 100.0`）：
   - **错误率扣分 `penalty_err`（最高 60 分，仅在 `ops_monitoring_enabled && error_rate_pct != null` 时生效）**：
     - `error_rate_pct <= good`：`penalty_err = (error_rate_pct / good) * 10`（0~10 分）
     - `good < error_rate_pct <= warn`：`penalty_err = 10 + ((error_rate_pct - good) / (warn - good)) * 30`（10~40 分）
     - `error_rate_pct > warn`：`penalty_err = min(60, 40 + ((error_rate_pct - warn) / max(warn, 10)) * 20)`（40~60 分）
   - **TTFT P95 扣分 `penalty_ttft`（最高 30 分，仅在 `ttft_sample_count >= min_sample_count && ttft_p95_ms != null` 时生效）**：
     - `ttft_p95_ms <= good`：`penalty_ttft = (ttft_p95_ms / good) * 8`（0~8 分）
     - `good < ttft_p95_ms <= warn`：`penalty_ttft = 8 + ((ttft_p95_ms - good) / (warn - good)) * 14`（8~22 分）
     - `ttft_p95_ms > warn`：`penalty_ttft = min(30, 22 + ((ttft_p95_ms - warn) / max(warn, 5000)) * 8)`（22~30 分）
   - **实时受限扣分 `penalty_rt`**：若 `is_rate_limited_now || is_overloaded_now || is_temp_unsched_now`，扣 `15` 分。
   - **合并得分**：`raw = round(clamp(100 - penalty_err - penalty_ttft - penalty_rt, 0, 100))`
3. **等级区间护栏（确保分值与红黄绿严格对齐）**：
   - 若命中 `account_status_error` → `score = 0`
   - 若命中 `auth_error_detected` → `score = min(raw, 25)`
   - 若 `health_grade == 'unhealthy'` → `score = min(raw, 49)`
   - 若 `health_grade == 'degraded'` → `score = clamp(raw, 50, 79)`
   - 若 `health_grade == 'healthy'` → `score = clamp(raw, 80, 100)`

### 3.4 异常视觉高亮规则（扫描优先级）

| 严重级别 | 触发条件 | 视觉表现（Light / Dark） |
| :--- | :--- | :--- |
| **L1 紧急高亮（红）** | `health_grade == 'unhealthy'` 或 `error_auth_count >= 1` | 行最左侧注入 `3px` 红色指示条（通过注入单元格样式或给 `tr` 附加独立类 `s2p-aq-row-unhealthy` 实现，浅红淡底 `rgba(239,68,68,0.04)`）；若含 `401/403`，`Auth:N` 芯片带轻微红色边框 + 实心红点（不滥用刺眼闪烁，仅静态高对比红底白字/深红字） |
| **L2 预警高亮（黄）** | `health_grade == 'degraded'` | 质量状态徽章呈琥珀黄；超阈值的具体数值（如 `TTFT P95` 或 `错误率`）单独着色为琥珀黄，未超阈值的列保持中性色，做到「哪项差亮哪项」 |
| **L3 正常/弱化** | `healthy` / `insufficient` / `idle` | `healthy` 呈翡翠绿徽章，数值保持清晰中性深色（避免整页一片绿造成视觉疲劳）；`idle` / `insufficient` 低饱和灰，零干扰 |

---

## 4. 「账号管理」页面 UI/UX 详细规格

### 4.1 整体布局与零侵入 DOM 挂载锚点

经与架构师核实 Sub2API `TablePageLayout.vue` 与 `DataTable.vue` DOM 结构，插件在 `/admin/accounts` 注入 3 处界面元素，全部带有 `data-s2p-plugin="account-quality"` 与独立 CSS 前缀 `s2p-aq-*`：

1. **顶部单行「质量监控工具栏」**：以 `prepend` 方式插入 `.table-scroll-container` 作为其首个子节点（`flex-shrink: 0` + 底部分割线）。不浪费外层 `gap-6` 垂直空间，不随表格横向滚动，不干扰 Vue 3 对 `AccountBulkActionsBar` 的条件渲染。
2. **表格 4 个注入列（约 500px）**：插入于 `<thead> tr` 与每个 `<tbody> tr[data-row-id]` 的 `lastElementChild`（右侧粘性 `actions` 列）之前，同时对虚拟滚动占位行与空态行 `td[colspan]` 记录原始值并 `+4`。
3. **全局浮层（挂载至 `document.body` 末尾独立容器 `#s2p-aq-portal`）**：Hover Tooltip、本页异常速览 Popover、右侧「账号质量诊断抽屉」、阈值设置弹窗。

> [!IMPORTANT]
> **严禁重排 Vue 管理的 `<tr>` DOM 节点**：`DataTable.vue` 在 ≥50 条时启用 `@tanstack/vue-virtual` 动态计算偏移量并由 Vue 3 维护 `<tr>` Key 映射。因此，本页按健康度筛选采用**无破坏视觉聚焦模式**（非匹配行附加 `s2p-aq-row-dimmed` 置淡至 `opacity: 0.32`，点击可取消），跨账号按错误率/TTFT 排序诊断则通过工具栏中的**「本页异常速览」排序列表**实现，点击列表项直接平滑滚动定位并打开对应账号的诊断抽屉。

### 4.2 顶部「质量监控工具栏」规格

单行高密度布局（高度 `42px`，窄屏允许优雅折行），从左到右分为 **左侧控制区** 与 **右侧本页质量概览区**：

```text
+-------------------------------------------------------------------------------------------------------------------+
| [● 账号质量] [15m|1h*|6h|24h|7d] [✓ 含切流失败] | 本页: [异常 2] [降级 3] [健康 12] [其他 3] [缓存 68.4%] | [排行] [⚙] [↻ 24s] |
+-------------------------------------------------------------------------------------------------------------------+
| (仅当 ops_monitoring_enabled=false 时展开的 32px 琥珀色警示条)                                                       |
| ⚠ Sub2API 当前已关闭 Ops 监控，错误率数据暂缺（TTFT 延迟仍正常统计）。请前往「系统设置 → 运维监控」开启。              |
+-------------------------------------------------------------------------------------------------------------------+
```

| 控件 | 交互与行为规范 | 状态存储 |
| :--- | :--- | :--- |
| **窗口分段选择器** (`15m` / `1h` / `6h` / `24h` / `7d`) | 点击立即取消旧请求（`AbortController`）并发起新一轮 Batch 查询，重置自动刷新倒计时；若抽屉已打开则同步刷新抽屉 | `localStorage` 记住用户当前会话偏好（缺省读服务端 `config.default_window`） |
| **Failover 计入开关** (`含切流失败`) | Checkbox/Toggle，悬停说明：「开启后将账号触发 Failover 切流后已恢复的失败也计入错误率，便于发现隐性故障账号」 | `localStorage`（缺省读服务端 `config.include_recovered_failovers`） |
| **本页健康汇总 Pills** (`异常 N` / `降级 N` / `健康 N` / `其他 N`) | 实时统计当前页可见账号各等级数量；点击任一 Pill 切换「仅聚焦该等级」（再次点击取消），非匹配行优雅置淡（`opacity: 0.32`），`异常 0` 时置灰不可点 | 页面内存态（翻页自动重置或保持当前过滤） |
| **本页加权平均缓存率 Pill** (`缓存 68.4%`) | 按当前页所有可见账号的 `sum(cache_read_tokens) / sum(cache_total_input_tokens)` 加权计算展示；按反转色阶（绿/黄/红）着色，悬停展示本页命中/总输入 Token 汇总；全页无输入 Token 时呈中性灰 `缓存 —` | 页面内存态 |
| **「本页质量排行」按钮 (`排行`)** | 打开轻量浮层，提供 **3 个排序 Tab**：① `按异常/错误率`（健康严重度 → 错误率降序 → TTFT P95 降序）、② `按 TTFT P95`（降序）、③ **`按缓存率`**（达标低命中率优先升序暴露低缓存渠道，未达低量门槛账号置底）；点击任意行直接打开其「账号质量诊断抽屉」并高亮对应表格行 | 页面内存态 |
| **「阈值设置」按钮 (`⚙`)** | 打开配置弹窗，修改后调用 `PUT /api/plugins/account-quality/config` 持久化并立刻刷新指标 | 服务端配置文件 |
| **「手动刷新 + 倒计时」按钮 (`↻ 24s`)** | 展示距下次自动刷新的秒数（若 `auto_refresh_seconds=0` 显示 `↻ 刷新`）；点击立即强制刷新（请求带绕过前端节流）；浏览器标签页切后台时自动暂停计时，切回前台若已过期则立即刷新一次 | `config.auto_refresh_seconds` |

### 4.3 桌面端 4 个注入列详细设计

4 列合计宽度约 `500px`，所有数据单元格设置 `cursor: pointer` 与微妙悬停底色，点击任一单元格即打开该账号的「账号质量诊断抽屉」。

#### 列结构 ASCII 预览

```text
| ... 原生列 ... | TTFT 延迟 (120px)      | 错误率 / 成功率 (132px)   | 缓存命中率 (116px)     | 质量状态 (132px)         | 操作 (粘性) |
|----------------|------------------------|---------------------------|------------------------|--------------------------|-------------|
| claude-pro-01  | 540ms / 1.38s          | 1.2%  (98.8%)             | 71.4% [绿] ███████░░░  | ● 健康                   | ...         |
|                | 均值 612ms · 230样本    | 3/248  [429:2] [5xx:1]    | 1.2M / 1.8M            | 8分钟前 429 (已切流)      |             |
|----------------|------------------------|---------------------------|------------------------|--------------------------|-------------|
| openai-team-04 | 1.12s / 6.42s [黄/红]  | 18.5% (81.5%) [红]        | 8.2%  [红] █░░░░░░░░░  | ● 异常                   | ...         |
|                | 均值 1.85s · 54样本     | 12/65  [Auth:2] [429:10]  | 42K / 512K             | 2分钟前 401 鉴权失败      |             |
|----------------|------------------------|---------------------------|------------------------|--------------------------|-------------|
| gemini-key-09  | 820ms / 2.65s [黄]     | 3.1%  (96.9%) [黄]        | 42.5% [黄] ████░░░░░░  | ● 降级 · 限流中           | ...         |
|                | 均值 950ms · 96样本     | 3/96   [429:3]            | 320K / 753K            | 预计 4 分钟后恢复         |             |
|----------------|------------------------|---------------------------|------------------------|--------------------------|-------------|
| grok-test-02   | 非流式                  | 0.0%  (100%)              | 12.0% [灰·低量]        | ○ 样本不足                | ...         |
|                | 总耗时 P50 3.20s        | 0/3                       | 360 / 3.0K             | 仅 3 次请求               |             |
|----------------|------------------------|---------------------------|------------------------|--------------------------|-------------|
| claude-idle-08 | —                      | —                         | —                      | ○ 无流量                  | ...         |
|                | 窗口内无请求            | 0 次请求                   | 0 tokens               | —                        |             |
```

#### 逐列精确排版规则

1. **列 1：`TTFT 延迟`（`min-width: 116px; width: 120px`，表头副标 `P50 / P95`）**
   - **主行（12.5px，等宽数字 `tabular-nums`，`font-weight: 600`）**：
     - 正常流式样本：`{P50} / {P95}`，其中 `P50` 始终为常规前景色，`P95` 根据阈值动态着色（`< good` 常规色，`[good, warn)` 琥珀黄，`>= warn` 告警红；样本 `< min_sample_count` 时不高亮告警）。
     - `success_count > 0 && ttft_sample_count == 0`：`非流式`（中性灰）。
     - `total_requests == 0`：`—`（弱灰）。
   - **副行（11px，弱前景色）**：
     - 正常：`均值 {ttft_avg} · {ttft_sample_count}次`
     - 纯非流式：`总耗时 P50 {duration_p50}`（若 `duration_p50_ms` 非空）
     - 无流量：`窗口内无请求`

2. **列 2：`错误率 / 成功率`（`min-width: 128px; width: 132px`）**
   - **主行（12.5px，`tabular-nums`）**：
     - 正常：`{error_rate_pct}%`（加粗，按阈值着色：`>= warn` 红、`>= good` 黄、`< good` 中性深色或绿）+ 弱色括号 `({success_rate_pct}%)`（小数展示规则：`0` 显示 `0%`，`100` 显示 `100%`，其余保留 1 位小数如 `1.2%`，极小非零 `< 0.1%` 显示 `<0.1%`，Hover/抽屉展示精确 2 位小数）。
     - `ops_monitoring_enabled == false`：琥珀色 `监控未开` + `?` 提示图标。
     - `total_requests == 0`：`—`。
   - **副行（11px，高密度错误迷你芯片，最多展示优先级最高的 2 个非零桶，超出显示 `+N`）**：
     - 左端显示 `{error_count}/{total_requests}`（弱灰），紧跟非零错误芯片（严格按危急度排序：`Auth` > `5xx` > `超时` > `429` > `4xx` > `其他`）：
       - `Auth:{n}`（红底红字高警示）
       - `5xx:{n}`（红/橙色浅底）
       - `超时:{n}`（橙色浅底）
       - `429:{n}`（琥珀浅底）
       - `4xx:{n}`（中性灰底）
     - 若 `error_count == 0` 且 `total_requests > 0`：副行显示 `0/{total_requests} · 零错误`。

3. **列 3：`缓存命中率`（`min-width: 112px; width: 116px`）**
   - **主行（12.5px，`tabular-nums`，`font-weight: 600`）+ 迷你进度条**：
     - 展示总缓存命中率 `{cache_hit_rate_pct}%`（如 `71.4%`），下方紧跟 `4px` 高迷你进度条（宽度按 `0~100%` 比例填充）；
     - **4 档反转色阶（越高越优）与低量中性保护**（表格列不塞入额外等级文字，保持高密度清晰扫描）：
       - 当 `cache_total_input_tokens == 0`（无输入 Token）：显示 `—`（弱灰），不渲染进度条；
       - 当 `cache_total_input_tokens < min_input_tokens`（默认 `16384`）：命中率与进度条均保持**中性灰**并附 `低量`（保护短 Prompt / 稀疏流量不被误标红）；
       - 达到有效门槛后按 4 档反转阈值着色：`>= (good_pct + 100)/2`（默认 `>= 95%`）呈**深翠绿**、`[good_pct, elite)`（`90% ~ 95%`）呈**青绿**、`[warn_pct, good_pct)`（`80% ~ 90%`）呈**琥珀黄**、`< warn_pct`（`< 80%`）呈**告警红**。
   - **副行（11px，弱前景色，`tabular-nums`）**：
     - 紧凑 Token 比率：`{formatTokens(cache_read_tokens)} / {formatTokens(cache_total_input_tokens)}`（自动格式化为 `K` / `M` / `B`，如 `1.2M / 1.8M`）；无输入时显示 `0 tokens`。

4. **列 4：`质量状态`（`min-width: 128px; width: 136px`）**
   - **主行**：
     - 5 级健康胶囊徽章（圆点 + 文案）：`● 健康` / `● 降级` / `● 异常` / `○ 样本不足` / `○ 无流量`。
     - 若存在实时受限态，右侧紧跟紧凑标签：`限流中` / `过载` / `暂不可调` / `已停摆`（`account_runtime_status=='error'`）。
   - **副行（11px，单行省略 `text-overflow: ellipsis`）**：
     - 优先展示**实时恢复倒计时**（若 `runtime_recover_at != null`）：如 `预计 4 分钟后恢复`（琥珀色）。
     - 其次展示**最近一次错误**（若 `last_error_at != null`）：如 `8分钟前 · 429`（若 `last_error_recovered == true` 追加弱灰小字 `(切流)`；若 `last_error_status IN (401,403)` 标红 `2分钟前 · 401 鉴权`）。
     - 若窗口内无错误且状态正常：
       - `healthy`：`窗口内无异常`（或 `评分 {health_score}`）
       - `insufficient`：`仅 {total_requests} 次请求` 或 `Ops 监控未开`
       - `idle`：`—`

#### 明暗双主题色值 Token 表（对齐 Sub2API Tailwind 配置）

Sub2API 使用 Tailwind `darkMode: 'class'`（`<html class="dark">`），主色 `#14b8a6`，浅色卡片 `#ffffff`，深色背景 `#0f172a` / `#1e293b`。插件 CSS 变量统一定义在 `:root` 与 `html.dark` 下：

| 语义 Token | Light Mode | Dark Mode (`html.dark`) | 用途 |
| :--- | :--- | :--- | :--- |
| `--s2p-bg-toolbar` | `#f8fafc` | `#0f172a` | 顶部工具栏背景 |
| `--s2p-bg-surface` | `#ffffff` | `#1e293b` | 抽屉、弹窗、Tooltip 卡片背景 |
| `--s2p-border` | `#e2e8f0` | `#334155` | 边框与分割线 |
| `--s2p-text-primary` | `#0f172a` | `#f1f5f9` | 主数值、标题 |
| `--s2p-text-muted` | `#64748b` | `#94a3b8` | 副信息、样本数、单位 |
| `--s2p-accent` | `#0d9488` | `#2dd4bf` | 激活态窗口按钮、链接（呼应 `#14b8a6`） |
| `--s2p-healthy-fg / bg` | `#047857` / `#ecfdf5` | `#34d399` / `rgba(16,185,129,0.16)` | `healthy` 绿 |
| `--s2p-degraded-fg / bg` | `#b45309` / `#fffbeb` | `#fbbf24` / `rgba(245,158,11,0.16)` | `degraded` 琥珀黄 / 429 芯片 |
| `--s2p-unhealthy-fg / bg` | `#b91c1c` / `#fef2f2` | `#f87171` / `rgba(239,68,68,0.18)` | `unhealthy` 红 / Auth & 5xx 芯片 |
| `--s2p-neutral-fg / bg` | `#475569` / `#f1f5f9` | `#94a3b8` / `rgba(148,163,184,0.14)` | `idle` / `insufficient` 灰 |
| `--s2p-row-unhealthy-bg` | `rgba(239,68,68,0.035)` | `rgba(239,68,68,0.08)` | 异常行微弱警示底色 |

### 4.4 移动端卡片视图（`< 768px`）规格

在窄屏卡片列表中，插件通过卡片内 `[data-field="id"]` 识别 `account_id`，并在卡片底部操作区边框正上方注入一条高度约 `44px` 的「账号质量摘要条」（点击打开全屏诊断抽屉）：

```text
+-----------------------------------------------------------------+
| ● 健康 (96)   TTFT 540ms/1.38s   错率 1.2%   缓存 71.4%  [详情›] |
| 3/248 · 429:2 · 5xx:1 · 命中 1.2M/1.8M · 最近 8分钟前 429         |
+-----------------------------------------------------------------+
```

### 4.5 悬停快速提示（Hover Tooltip）规格

- **触发时机**：鼠标悬停于 4 个注入列任一单元格 `200ms` 后浮现，移出单元格 `120ms` 后消失；自动避让视口边界（Smart Flip）。
- **信息结构（宽 `312px`，紧凑高可读）**：
  1. **头部**：健康等级徽章 + 得分（如有）+ 当前窗口标签（如 `近 1 小时`）
  2. **命中异常原因**（若 `health_reasons` 非空）：逐条列出中文原因（红/黄圆点）
  3. **延迟分位矩阵**：`TTFT Avg / P50 / P95 / P99` + `总耗时 P50 / P95` + `流式样本数 / 成功数`
  4. **请求与错误构成**：`总尝试` / `成功` / `错误率`（精确 2 位小数）+ `客户端可见错误` vs `已恢复 Failover` + 非零错误桶计数
  5. **缓存命中、动态等级徽章与 3 段式 Token 构成条**：
     - 展示阈值参考（如 `阈值 90% / 80%`）、阈值相对等级徽章（`极佳 (S)` / `优良 (A)` / `良好 (B)` / `临界 (C)` / `偏低` / `低量`），并同时展示`全量口径`与`可缓存口径 (评分基准)`；
     - 渲染 **3 段式比例条**：**缓存命中 `cache_read_tokens`（翡翠绿）** + **缓存写入 `cache_creation_tokens`（青/蓝）** + **未缓存输入 `cache_input_tokens`（中性灰）**，并列出三项紧凑数值；当达量且命中 `< warn_pct` 时附加 1 行根因诊断提示（高写入预热/切流 vs 近零写入疑似剥离/短请求 vs 会话前缀波动）。
  6. **最近一次异常**：时间、状态码、是否切流恢复、截断摘要（最多 2 行）
  7. **页脚微提示**：`点击单元格查看完整趋势、模型拆分与错误日志 →`

### 4.6 右侧「账号质量诊断抽屉」规格

点击任意账号的质量单元格、移动端摘要条或「本页质量排行」中的条目，滑出右侧抽屉（桌面宽度 `560px`，最大 `92vw`；移动端 `100vw`；支持点击遮罩或 `ESC` 关闭）。打开时调用 `GET /api/plugins/account-quality/accounts/:id/detail`。

#### 抽屉信息架构（自上而下 5 大模块）

1. **Header（固定吸顶）**：
   - 左：账号名称（`account_meta.name`）+ `#id` + 平台/类型标签（`anthropic · oauth`）+ 5 级健康徽章与得分（`96 分`）
   - 右：抽屉内时间窗切换器 + 关闭按钮 `×`
   - 若账号当前处于 `error` / `rate_limited` / `overloaded` / `temp_unsched` 状态，在 Header 下方展示一条**实时状态横幅**（包含 `error_message` / `temp_unschedulable_reason` 与 `runtime_recover_at` 恢复倒计时）。

2. **模块 1：核心 KPI 概览卡（2×2 网格 + 全宽缓存命中率 KPI 卡）**：
   - **卡 1 — 请求与成功率**：主值 `success_rate_pct%`（错误率 `error_rate_pct%`），副值 `成功 {success} / 错误 {error} / 总计 {total}`
   - **卡 2 — TTFT 延迟分位**：主值 `P95 {ttft_p95}`，副值 `P50 {ttft_p50} · 均值 {ttft_avg} · P99 {ttft_p99}`（若非流式展示总耗时 P50/P95）
   - **卡 3 — Failover 与影响面**：主值 `客户端可见 {client_visible}`，副值 `切流已恢复 {recovered_failover}`（清晰解释开关口径）
   - **卡 4 — 实时调度态**：`account_meta.status` + `schedulable`（可调度/已暂停）+ 最近使用时间 `last_used_at`
   - **卡 5（全宽横跨 2 列）— 缓存命中率与 Token 构成**：主值展示总命中率 `cache_hit_rate_pct%`（4 档反转着色 + 阈值相对等级徽章，低量中性保护），头部并列展示阈值参考、`全量口径` 与 `可缓存口径 (评分基准)`，内嵌 3 段式 Token 比例条（`命中 cache_read` 绿 / `写入 cache_creation` 青蓝 / `未缓存 input` 灰）与精确构成，并在达量低于 `warn_pct` 时展示 1 行根因诊断提示。

3. **模块 2：窗口内时序趋势图（纯原生 SVG，零外部图表库依赖）**：
   - 顶部提供视图模式切换（`请求与延迟` 双轨默认视图 / **`缓存率`** 图表模式）：
     - **上轨 — 请求量与错误分布柱状图**：每时间桶展示成功（浅青/绿）与错误（红，若含已恢复 Failover 用琥珀分段区分），一眼看清故障是否集中在某个时间段。
     - **下轨 — TTFT P50 / P95 趋势折线图**：实线为 `P95`、虚线为 `P50`，叠加浅黄/浅红阈值参考虚线（`ttft_p95_good_ms` / `ttft_p95_warn_ms`）。
     - **`缓存率` 模式 — 缓存命中率趋势折线图**：纵轴 `0% ~ 100%`，折线展示各时间桶 `cache_hit_rate_pct`（无输入桶断点留空），叠加反转阈值参考虚线：**`good_pct`（默认 `90%` 绿色虚线，线上优）**与 **`warn_pct`（默认 `80%` 红色虚线，线下告警）**。
   - 鼠标悬停任一时间桶显示精确数值 Tooltip（时间段、成功/错误/切流数、错误率、TTFT Avg/P50/P95、缓存命中率与命中/总输入 Token）。

4. **模块 3：错误状态码分布（`error_breakdown`）**：
   - 若窗口内 `error_count == 0`：展示绿色空态「当前时间窗口内无错误记录」。
   - 否则：先展示 6 类 MECE 占比条，再展示明细列表（`状态码`、`类别徽章`、`error_type`、`总次数`、`已恢复 Failover 数`），按 `count DESC` 排序。

5. **模块 4：按模型质量下钻（`model_breakdown`，Top 10）**：
   - 紧凑表格：`模型名称` | `请求数` | `错误率` | `TTFT P50` | `TTFT P95` | **`缓存命中率`**（反转着色 + 紧凑命中/总输入提示）。
   - 运维价值：一眼区分「账号全局故障/全模型零缓存」还是「仅单一模型触发限流或未命中缓存」。

6. **模块 5：最近错误明细（`recent_errors`，最多 20 条）**：
   - 每条错误为紧凑可展开卡片：
     - 顶行：发生时间（绝对时间 `HH:mm:ss` + 相对时间）+ 状态码 & MECE 类别徽章 + 模型名 + `Failover 已恢复`（琥珀标）或 `客户端可见`（红标）+ `request_id`（点击一键复制）。
     - 内容：错误摘要（默认显示 2 行，点击展开完整 300 字符原文）。

### 4.7 阈值配置弹窗（Config Modal）规格

点击工具栏 `⚙` 按钮打开模态框，读取 `GET /api/plugins/account-quality/config`：
- 分组 1 — **采集与展示偏好**：默认时间窗、自动刷新秒数（`0` 表示关闭）、默认计入已恢复 Failover 开关、401/403 立即标红开关、最小样本数 `min_sample_count`。
- 分组 2 — **健康度阈值**：`TTFT P95 健康上限 (ms)` / `异常阈值 (ms)`、`错误率健康上限 (%)` / `异常阈值 (%)`。
- 实时前端校验（如 `good < warn`，数值边界），底部提供「恢复默认值」「取消」「保存并应用」按钮，保存后触发当前页面立即重新拉取指标并刷新阈值着色。

### 4.8 调度总览、每日评估面板与 `/admin/settings` Card 4 评分配置规格

1. **调度总览与每日评估面板增量展示**：
   - **调度总览面板（`/scoring/overview`）**：账号列表展示实时缓存命中率与第 5 维子分拆解（当 `cache_rate` 开启时显示有效归一化权重与得分；默认关闭时标注「未参与评分」并保留只读观测值）。
   - **每日质量评估面板（`/daily`）**：在全池汇总卡、4 时段概览、24 小时桶明细与单账号列表中以只读列优先展示可缓存口径 `cache_eligible_hit_rate_pct`（Tooltip 同时对比全量口径与 Token 构成），沿用同一 4 档反转色阶；严格只读，不影响 `scoring_scope: "full_daily_baseline"` 与 C0–C5 充值决策树。

2. **`/admin/settings` Card 4（动态评分与非线性优先级映射配置）第 5 维交互规格**：
   - **5 维自由组合开关与预设快捷栏**：在原有 4 维开关（可靠性 / TTFT / 测速延迟 / 抖动稳定）旁新增第 5 维 **`缓存命中率 (cache_rate)`** 独立开关（默认关闭 Opt-In，权重默认 `0.15`；开启后自动触发已启用维度相对权重归一化并实时展示有效占比）；同步提供一键维度组合预设（含经典 4 维与启用缓存率的 5 维预设）。
   - **缓存命中率 3 档场景预设与参数表单**：顶部提供 3 个一键场景预设按钮——**`编程 / Agent 高缓存（推荐）`**（`90% / 80% / 16384 / 8`）、**`综合均衡场景`**（`75% / 45% / 8192 / 5`）、**`通用短对话 / 低缓存`**（`50% / 20% / 4096 / 3`），选中后即时填充 4 项数值并高亮对应场景；支持自定义 `good_pct`（默认 `90%`）、`warn_pct`（默认 `80%`）、`min_input_tokens`（默认 `16384`）、`min_requests`（默认 `8`），前端实时校验 `0 < warn_pct < good_pct < 100` 并触发 `POST /scoring/preview-curve` 实时预览。
   - **4 段反转区间进度条（Reversed 4-Zone Bar）**：在阈值输入框下方渲染 4 段反转色带——**`偏低 < warn%`（告警红）** → **`观察 warn ~ good%`（琥珀黄）** → **`优良 good ~ (good+100)/2%`（青绿）** → **`极佳 ≥ (good+100)/2%`（深翠绿）**（默认 `90/80` 下自动呈现 `偏低 < 80%` · `观察 80% ~ 90%` · `优良 90% ~ 95%` · `极佳 ≥ 95%`）。

---

## 5. 边界态、降级态、性能与洁净卸载规范

### 5.1 全场景边界态矩阵

| 场景 | 后端响应特征 | 前端确定性表现 |
| :--- | :--- | :--- |
| **首次加载 / 切页 / 切窗口** | 请求进行中 | 4 个注入列显示轻量等宽骨架条（`s2p-aq-skeleton`，与文字行高严格一致避免表格高度抖动）；切窗口刷新已有数据时保留旧值并给刷新按钮加旋转态，**不清空闪烁** |
| **账号无流量 (`idle`)** | `total_requests == 0`, `error_rate_pct: null`, `ttft_*: null`, `health_grade: "idle"` | TTFT 列 `—`，错误率列 `—`，状态列 `○ 无流量`；若账号同时为 `error` 态，则按优先级直接升级为 `● 异常 · 已停摆` |
| **样本不足 (`insufficient`)** | `0 < total_requests < min_sample_count` 且无 Auth/Runtime 故障 | 如实展示已有 TTFT 和错误率数值（不标红/标黄），状态列显示 `○ 样本不足` + `仅 N 次请求` |
| **纯非流式/图片流量** | `success_count > 0`, `ttft_sample_count == 0` | TTFT 列显示 `非流式` + `总耗时 P50 Xs`；错误率与健康度照常基于错误率/运行态评估 |
| **Sub2API 关闭 Ops 监控** | `data_completeness.ops_monitoring_enabled == false`, `error_rate_pct: null` | 工具栏展开琥珀警示条；错误率列显示 `监控未开`；TTFT 与运行态若触发异常/降级仍正常告警，否则健康度封顶为 `○ 样本不足（监控未开）`，**严禁亮绿灯** |
| **管理员 Token 过期 (401/403)** | 插件接口返回 `401` 或 `403` | 静默暂停自动轮询，不弹窗打扰（由 Sub2API 自身鉴权跳转登录），单元格保留占位 `—` |
| **插件被停用/卸载 (404)** | `/api/plugins/account-quality/*` 返回 `404` | 前端立即执行 `window.__SUB2API_PLUGINS__.unmount('account-quality')`，一键清除所有注入列、工具栏、浮层与定时器，页面无缝恢复为原生「账号管理」 |
| **插件服务暂不可用 (5xx/超时)** | 网络错误或 `>= 500` | 绝不抛出未捕获异常、绝不阻断原页面操作；工具栏右侧显示轻量琥珀提示 `遥测暂不可用 · 点击重试`，自动刷新退避至 `max(auto_refresh, 60s)` |
| **原表格处于骨架加载或空列表** | `tbody` 含 `[aria-busy="true"]` 或无 `tr[data-row-id]` | 暂缓行注入；仅在表头与空态行存在时维护 `colspan + 4`，避免破坏原表格布局 |
| **虚拟滚动（每页 ≥50 条）** | `DataTable.vue` 动态卸载/挂载 `tr[data-row-id]` | `MutationObserver` + `requestAnimationFrame` 批处理：已缓存的 `account_id` 在 O(1) 内从内存缓存渲染，仅对未命中缓存的新 `account_id` 防抖 `80ms` 发起单次批量查询 |
| **用户切换 `hiddenColumns` 列显示** | `thead` 与 `tbody` 列动态增减 | 监听 `thead tr` 变化，确保 4 个注入列始终位于 `lastElementChild`（`actions` 列）之前，且不重复插入 |

### 5.2 性能与主库保护红线

- **按需分页采集**：前端仅收集当前页可见 `tr[data-row-id]` 的 `account_id` 发起 Batch 请求（通常 20 条，单次上限 200 条），绝不拉取全库几千个账号。
- **后台静默节流**：监听 `document.visibilitychange`，标签页隐藏时暂停轮询定时器。
- **后端防雪崩**：PostgreSQL 只读连接（`default_transaction_read_only=on`）+ `statement_timeout=3000ms` + `singleflight` + 分窗口内存 TTL 缓存（5s / 15s / 30s）。

### 5.3 零残留卸载保障（`unmount()` 验收约束）

当用户路由切离 `/admin/accounts`、或在插件管理中执行 `disable` / `uninstall` 时，`unmount()` 必须同步完成：
1. 断开全部 `MutationObserver` 与 `ResizeObserver`；
2. 清除自动刷新定时器、`AbortController` 取消在途请求、移除全局 `visibilitychange` / `keydown` 监听；
3. 移除所有带 `data-s2p-plugin="account-quality"` 的 DOM 节点（顶部工具栏、表头 `<th>`、数据行 `<td>`、移动端摘要条、`#s2p-aq-portal` 浮层容器）；
4. 移除挂载在原有 `<tr>` 上的所有 `s2p-aq-*` 样式类；
5. 将所有记录了 `data-s2p-orig-colspan` 的占位/空态 `<td>` 还原为原始 `colspan` 值并删除该属性。

---

## 6. 研发与 QA 验收检查清单（Acceptance Criteria）

- [ ] **AC-1 指标精确性**：抽样比对 PostgreSQL 原始 `usage_logs` 与 `ops_error_logs`（含多跳 Failover 恢复记录），验证 `success_count`、`recovered_failover_count`、`client_visible_error_count`、6 桶 MECE 总和、`error_rate_pct + success_rate_pct === 100.00`、`ttft_p50/p95/p99` 误差为 0。
- [ ] **AC-2 401/403 立即标红**：构造仅有 1 次 `401`（`< min_sample_count`）的账号，验证 `health_grade === "unhealthy"`、`health_reasons` 含 `"auth_error_detected"`、表格立刻出现红徽章与 `Auth:1` 标签。
- [ ] **AC-3 `error` 态 0 流量不误标空闲**：构造窗口内 0 请求但 `accounts.status === "error"` 的账号，验证 `health_grade === "unhealthy"` 而非 `"idle"`。
- [ ] **AC-4 `ops_monitoring_enabled=false` 防误导**：关闭 Sub2API Ops 监控后，验证接口返回 `ops_monitoring_enabled: false`、`error_rate_pct: null`，工具栏出现警示条，错误率列显示 `监控未开`，账号绝不亮绿灯。
- [ ] **AC-5 表格兼容与虚拟滚动**：验证 20 条普通模式、100 条虚拟滚动模式、切换 `hiddenColumns`、筛选搜索、分页切换、移动端 `<768px` 卡片视图下均无错位、无重复列、无原生操作按钮遮挡。
- [ ] **AC-6 明暗主题无缝适配**：切换 Sub2API 浅色/深色主题，验证工具栏、4 列徽章与缓存率进度条、Tooltip（含 3 段式 Token 条）、抽屉 SVG 图表（含缓存率模式）及 `/admin/settings` Card 4 反转区间条对比度清晰无白块/暗字。
- [ ] **AC-7 热插拔零残留**：启用插件 → 刷新页面指标正常 → 停用插件 → 无需重启 Sub2API，已打开页面收到 404 或刷新后 100% 恢复原生表格，DOM 检查 `document.querySelectorAll('[data-s2p-plugin="account-quality"]').length === 0`。
- [ ] **AC-8 缓存命中率口径与 Opt-In 兼容**：验证 `cache_hit_rate_pct` 与 `cache_eligible_hit_rate_pct` 严格按跨平台可加公式与 $E_i$ 谓词计算；低量账号保持中性灰不误标红；`scoring.dimensions.cache_rate` 默认关闭时既有 4 维评分与 `ScoringProfileHash` 零变化，开启后正确参与 5 维归一化并通过 `/scoring/preview-curve` 实时预览。
