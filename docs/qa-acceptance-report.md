# Sub2API + `account-quality` 插件 QA 验收测试与零修改代码审计报告

> [!NOTE]
> **历史基线冻结声明（Initial Monitor Release QA Snapshot，2026-11-24）**
> 本报告记录的是初版监控插件发布时的零源码修改审计与全链路验收快照（当时为 3 列只读监控与基础遥测底座），完整保留作历史审计基线。后续版本已持续演进，现行研发红线、功能全貌与验收门禁请查阅 [AGENTS.md](../AGENTS.md)、[README.md](../README.md) 及动态评分回测报告 [scoring-backtest-report.md](./scoring-backtest-report.md)：
> - **Engine v2 与官方 Admin API 双写通道**：新增 `internal/scoring`（含 Engine v2 `T1–T6` 分组分位定档、强制 `>10s` TTFT 与低 TPS 扣分、金丝雀恢复与冷启动探索、`daily.go` 及 `period.go` 周期报告），通过 `PUT /api/v1/admin/accounts/{id}` 与 `POST /api/v1/admin/accounts/{id}/schedulable` 提供受 `dry_run`、双闸门与分组保护约束的可选写通道（仍保持 Sub2API 镜像零修改、主库强制只读）；
> - **前端 5 列与 860px 面板**：`/admin/accounts` 扩展至 5 列（含输出速度 TPS 与缓存命中率），新增 860px 智能调度与周期评估面板、`/admin/settings` 独立配置页签，默认阈值校准为 `min_sample_count: 8`、TTFT `8000 / 20000ms`、错误率 `5% / 15%`；
> - **自动化回归门禁扩展**：前端新增 `node --test plugins/tests/account-quality-loader.test.mjs` 契约测试套件，后端新增 `backtest_test.go`、`replay_v2_test.go` 与 `period_test.go` 场景回归测试。

> **审计日期**：2026-11-24  
> **审计角色**：QA 测试与代码审计专家（QA Testing & Code Audit Expert）  
> **目标环境**：`weishaw/sub2api:0.2.25`（端口 `127.0.0.1:8080`）+ `sub2api-plugin-host:local`（端口 `127.0.0.1:8088`）+ `postgres:18-alpine`（`127.0.0.1:5433`）+ `redis:8-alpine`  
> **规格基线**：[architecture-research.md](./architecture-research.md)、[metrics-product-spec.md](./metrics-product-spec.md)

---

## 0. 执行摘要（Executive Summary）

| 测试套件 | 状态 | 关键证据与结论 |
| :--- | :---: | :--- |
| **Suite 1: 零源码修改代码与容器审计** | **PASS** | `sub2api` 容器运行官方镜像 `weishaw/sub2api:0.2.25`（`sha256:f4dcb7e9cc0f0d4006abb425391c9521331013764720f08b0f111059d6a78e18`），`docker diff sub2api` 为空，仅挂载 `sub2api_data:/app/data`；原生 8080 HTML 零插件痕迹；PG 连接强制 `default_transaction_read_only=on` 且零新增表。 |
| **Suite 2: 真实端到端流量模拟与指标精确性校验** | **PASS** | 通过本地 Mock OpenAI 上游经由 `8088/v1/chat/completions` 发起真实 SSE 流式请求覆盖 8 个账号（A~H）；与 PostgreSQL 原始 `usage_logs`/`ops_error_logs` 逐项比对，TTFT 分位、6 桶 MECE 恒等式、错误率+成功率=100.00%、Failover 归因切换、AC-1/AC-2/AC-3/AC-4 及 5 级健康度评分公式全部精确匹配。 |
| **Suite 3: 插件独立热插拔全生命周期测试** | **PASS** | 完成 `disable` → `uninstall --purge` → 从打包产物 `dist/account-quality.tar.gz` 重新 `POST /api/plugins/install`（初始为 `disabled`）→ `enable` 全闭环；全程 `sub2api` 容器 `StartedAt` 保持不变（零重启），停用期间原生 API 100% 正常。 |
| **Suite 4: 鉴权安全与阈值配置校验测试** | **PASS** | 未认证请求与非法 Bearer Token 全部返回 `401 UNAUTHORIZED`；6 类非法阈值配置全部返回 `400 INVALID_CONFIG`；合法配置更新返回 `200` 并立即失效缓存刷新告警等级（Account #2 即时由 `degraded` 升为 `unhealthy`），恢复默认后还原。 |
| **Suite 5: 性能开销与缓存基准测试** | **PASS** | 50 次 `/health` 对比：Keep-Alive 代理附加延迟 **+0.212ms Avg / +0.214ms P50 / +0.230ms P95**；`metrics/batch`（8 账号）冷缓存 **5.228ms Avg**，热缓存 **0.510ms Avg**（提速约 10×）；`go test ./...` 全部通过。 |

**总体结论**：**PASS（无阻塞性缺陷 / 0 Bugs Found）**。后端逻辑、零修改隔离性、安全鉴权、生命周期热插拔与性能指标均满足上线验收标准；视觉 UI/DOM 交互（AC-5/AC-6/AC-7 浏览器侧）已保留全部 8 个真实流量测试账号与启用态插件供浏览器验收继续核验。

---

## 1. Suite 1: 零源码修改代码与容器审计（Zero-Source-Modification Audit）

### 1.1 官方容器镜像与文件系统零篡改核查

```text
$ docker inspect sub2api --format 'Image={{.Config.Image}}\nImageID={{.Image}}\nEntrypoint={{json .Config.Entrypoint}}\nCmd={{json .Config.Cmd}}\nMounts={{json .Mounts}}'
Image=weishaw/sub2api:0.2.25
ImageID=sha256:f4dcb7e9cc0f0d4006abb425391c9521331013764720f08b0f111059d6a78e18
Entrypoint=["/app/docker-entrypoint.sh"]
Cmd=["/app/sub2api"]
Mounts=[{"Type":"volume","Name":"sub2api_data","Source":"/var/lib/docker/volumes/sub2api_data/_data","Destination":"/app/data","Driver":"local","Mode":"rw","RW":true,"Propagation":""}]

$ docker image inspect weishaw/sub2api:0.2.25 --format 'Id={{.Id}}\nRepoTags={{json .RepoTags}}\nRepoDigests={{json .RepoDigests}}'
Id=sha256:f4dcb7e9cc0f0d4006abb425391c9521331013764720f08b0f111059d6a78e18
RepoTags=["weishaw/sub2api:0.2.25"]
RepoDigests=["weishaw/sub2api@sha256:f4dcb7e9cc0f0d4006abb425391c9521331013764720f08b0f111059d6a78e18"]

$ docker exec sub2api /app/sub2api --version
2026-11-24T23:13:59.551+0800	INFO	stdlog	Sub2API 0.2.25 (commit: 348997267d756eab5729bb6b78a275a15d18796a, built: 2026-11-24T03:14:11Z)

$ docker diff sub2api
(empty — 0 files added, modified, or deleted)
```

- **核验结果**：`sub2api` 容器严格运行 Docker Hub 官方签名摘要 `weishaw/sub2api@sha256:f4dcb7e9cc0f0d4006abb425391c9521331013764720f08b0f111059d6a78e18`，挂载卷仅有 `sub2api_data:/app/data`，容器读写层无任何二进制、前端或配置文件修改。

### 1.2 工作区文件树与 `docker-compose.yml` 审计

- 工作区根目录 `sub2api-plugin/` 仅包含：`Makefile`、`docker-compose.yml`、`.env*`、`deploy/`、`dist/account-quality.tar.gz`、`docs/`、`plugin-host/`、`plugins/account-quality/`，**0 个 Sub2API 源码文件**。
- [docker-compose.yml](../docker-compose.yml#L22-L37) 中 `sub2api` 服务仅声明 `image: ${SUB2API_IMAGE:-weishaw/sub2api:0.2.25}`，无任何 `build:` 覆盖、无任何额外代码卷挂载。

### 1.3 原生 8080 vs 边缘注入 8088 HTML 隔离审计

- `curl -sS -H "Accept: text/html" http://127.0.0.1:8080/admin/accounts | grep -iE '(/plugins/|account-quality|s2p)'` → **`MATCH_COUNT=0`**（原生 Sub2API 100% 洁净）。
- `curl -sS -i -H "Accept: text/html" http://127.0.0.1:8088/admin/accounts` → 在 `</body>` 前精确注入 `<link ... data-s2p-plugin-css="account-quality">` 与 `<script defer ... nonce="OmS+M3fZ+wjJPglhNpaHKg==" data-s2p-plugin-js="account-quality"></script>`，且动态 `nonce` 与响应头 `Content-Security-Policy` 中的 `'nonce-OmS+M3fZ+wjJPglhNpaHKg=='` 逐字符一致。
- **审计备注**：[injector.go](../plugin-host/internal/proxy/injector.go#L165-L168) 仅对携带 `Accept: text/html` 的浏览器导航请求执行 HTML 注入，不带该请求头的非浏览器探测（如默认 `curl` 的 `Accept: */*`）透传原始响应，属刻意设计以最小化边缘改写面。

### 1.4 PostgreSQL 只读与零 Schema 侵入审计

- 核查 [repo.go](../plugin-host/internal/telemetry/repo.go#L123-L127)：连接池对每条会话强制注入 `default_transaction_read_only=on`、`statement_timeout=3000`、`application_name=sub2api-plugin-host`；`pg_stat_activity` 实测确认 4 条连接均以 `sub2api-plugin-host` 运行。
- `SELECT table_name FROM information_schema.tables WHERE table_schema='public' AND (table_name LIKE '%quality%' OR table_name LIKE '%s2p%');` → **`(0 rows)`**。
- 备注：库内存在的 `sub2api_plugin_bindings` 与 `sub2api_plugin_installations` 经查 `schema_migrations`（`229_plugins.sql`、`230_plugin_artifacts.sql`）确认为官方 Sub2API v0.2.25 自带原生表，与 `plugin-host` 无关。

---

## 2. Suite 2: 真实端到端流量模拟与指标精确性校验

### 2.1 测试环境与真实流量拓扑

1. 启动临时本地 Mock OpenAI 兼容上游服务（`0.0.0.0:19080`，`sub2api` 容器内通过 `http://host.docker.internal:19080` 直连可达；测试结束后已彻底停止并清理脚本）。
2. 全部通过 Sub2API 官方管理 API 创建 6 个隔离 OpenAI 分组、8 个 OpenAI `apikey` 账号及 6 个分组专属 API Key，并为管理员账户充值 `$1000`。
3. 全部真实 `stream: true` 请求均发往 `POST http://127.0.0.1:8088/v1/chat/completions`（同步验证 `plugin-host` 的 `FlushInterval: -1` 零缓冲 SSE 透传：Account A 客户端实测首字 `198~218ms`，总耗时 `227~243ms`，与 Mock 的 `180ms TTFT + 20ms chunk 间隔` 一致）。

| 账号 ID | 账号名称 | 模拟行为与真实请求数 | 客户端观测结果 |
| :---: | :--- | :--- | :--- |
| `1` | `qa-fast-healthy` | 10× SSE 流式（6× `gpt-4o-mini` + 4× `gpt-4o`），Mock TTFT 180ms | 10× HTTP 200，客户端 TTFT `198~218ms` |
| `2` | `qa-slow-degraded` | 6× SSE 流式，Mock TTFT 2400ms（介于 `good=2000` 与 `warn=5000`） | 6× HTTP 200，客户端 TTFT `2410~2437ms` |
| `3` | `qa-error-429-502` | 4× HTTP 200（150ms TTFT）+ 3× HTTP 429 + 2× HTTP 502（第 10 次触发 Sub2API 内存熔断 `openai_apikey_health_breaker` 在路由层返回 503，未达上游） | 4× 200（`167~180ms`），3× 429，2× 502，1× 503（路由熔断） |
| `4` | `qa-auth-401` | 上游返回 HTTP 401 (`invalid_api_key`)，总样本仅 1 次（`< min_sample_count=5`） | 第 1 次 Sub2API 返回 502（`Upstream authentication failed`）并置账号 `schedulable=false`；第 2 次路由层返回 503 |
| `5` | `qa-failover-primary` | 与 `#6` 同属 `qa-grp-failover`，优先级 `1`，Mock 返回 HTTP 502 | 第 1 次触发 Sub2API **自动 Failover 切流**至 `#6`，客户端收到 **HTTP 200**；`ops_error_logs` 实录 `status_code=200, upstream_status_code=502, kind="failover"` |
| `6` | `qa-failover-backup` | 同属 `qa-grp-failover`，优先级 `10`，Mock TTFT 120ms 返回 200 | 承接 4× HTTP 200（含 1 次 Failover 接管），客户端 TTFT `131~142ms` |
| `7` | `qa-idle-zero` | 活跃账号，0 流量 | 无请求 |
| `8` | `qa-error-status-zero` | 通过官方 API 置 `status="error"`，0 流量（验证 AC-3） | 无请求 |

### 2.2 PostgreSQL 真相源 vs 插件 Batch API 逐项比对

等待异步日志落库后，直接查询 PostgreSQL `usage_logs` / `ops_error_logs` 与 `POST /api/plugins/account-quality/metrics/batch`（`window="1h"`, `include_recovered_failovers=true`）对比结果如下：

| ID | 名称 | `health_grade` | `score` | `health_reasons` | `ok / err / tot` (`vis+rec`) | `err% / ok%` | MECE 6 桶 (`to/429/auth/5xx/4xx/oth`) | PG `ttft_avg / p50 / p95 / p99` | API `ttft_avg / p50 / p95 / p99` | 校验结论 |
| :-: | :--- | :---: | :---: | :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| `1` | `qa-fast-healthy` | `healthy` | `99` | `[]` | `10 / 0 / 10` (`0+0`) | `0% / 100%` | `0/0/0/0/0/0` (和=0) | `193 / 194 / 197 / 197` | `193 / 194 / 197 / 197` | **EXACT MATCH** |
| `2` | `qa-slow-degraded` | `degraded` | `79` | `["elevated_ttft_p95"]` | `6 / 0 / 6` (`0+0`) | `0% / 100%` | `0/0/0/0/0/0` (和=0) | `2412 / 2412 / 2417 / 2417` | `2412 / 2412 / 2417 / 2417` | **EXACT MATCH** |
| `3` | `qa-error-429-502` | `unhealthy` | `40` | `["high_error_rate"]` | `4 / 5 / 9` (`5+0`) | `55.56% / 44.44%` | `0/3/0/2/0/0` (和=5) | `161 / 162 / 163 / 163` | `161 / 162 / 163 / 163` | **EXACT MATCH** |
| `4` | `qa-auth-401` | `unhealthy` | `25` | `["auth_error_detected"]` | `0 / 1 / 1` (`1+0`) | `100% / 0%` | `0/0/1/0/0/0` (和=1) | `null` | `null` | **PASS (AC-2)** |
| `5` | `qa-failover-primary` | `insufficient` | `null` | `["low_sample_count"]` | `0 / 1 / 1` (`0+1`) | `100% / 0%` | `0/0/0/1/0/0` (和=1) | `null` | `null` | **PASS (Failover)** |
| `6` | `qa-failover-backup` | `insufficient` | `null` | `["low_sample_count"]` | `4 / 0 / 4` (`0+0`) | `0% / 100%` | `0/0/0/0/0/0` (和=0) | `130 / 131* / 133 / 133` | `130 / 131 / 133 / 133` | **EXACT MATCH*** |
| `7` | `qa-idle-zero` | `idle` | `null` | `["no_traffic"]` | `0 / 0 / 0` (`0+0`) | `null / null` | `0/0/0/0/0/0` (和=0) | `null` | `null` | **EXACT MATCH** |
| `8` | `qa-error-status-zero` | `unhealthy` | `0` | `["account_status_error"]` | `0 / 0 / 0` (`0+0`) | `null / null` | `0/0/0/0/0/0` (和=0) | `null` | `null` | **PASS (AC-3)** |

> **\* 精度透明度说明（Account #6 `ttft_p50_ms`）**：Account #6 的 4 条原始 `first_token_ms` 为 `[125, 130, 131, 133]`，数学中位数为精确 `130.5`。插件 SQL 采用 `ROUND((percentile_cont(0.50)...)::numeric)::INT`（四舍五入 half-away-from-zero → `131`），而非 PostgreSQL 对 `float8` 的银行家舍入（half-to-even → `130`）。所有 8 个账号指标与 `::numeric` 基准公式 **0 误差**，且手工验算全部 `health_score`（#1=`99`、#2=`79`、#3=`40`、#4=`25`、#8=`0`）均与产品规格第 3.3 节公式完全一致。

### 2.3 Failover 归因切换（`include_recovered_failovers`）实测验证

对 Account #5 (`qa-failover-primary`) 切换开关：
- `include_recovered_failovers: true` → `error_count=1`, `recovered_failover_count=1`, `client_visible_error_count=0`, `error_rate_pct=100`, `error_5xx_count=1`, `last_error_status=502`, `last_error_recovered=true`, `health_grade="insufficient"`。
- `include_recovered_failovers: false` → `error_count=0`, `recovered_failover_count=0`, `client_visible_error_count=0`, `error_rate_pct=null`, `error_5xx_count=0`, `last_error_status=null`, `last_error_recovered=false`, `health_grade="idle"`。

### 2.4 AC-4（`ops_monitoring_enabled=false` 防误导）实测验证

通过官方 `PUT /api/v1/admin/settings` 临时关闭 `ops_monitoring_enabled=false` 后调用 `metrics/batch`（测试完立即还原为 `true`）：
- `data_completeness.ops_monitoring_enabled = false`，并返回中文告警文案。
- Account #1（10 次成功、0 错误）：`error_rate_pct=null`, `success_rate_pct=null`, `health_grade="insufficient"`, `health_reasons=["ops_monitoring_disabled"]`（**严禁亮绿灯，验证通过**）。
- Account #2（TTFT P95 = 2417ms）：`error_rate_pct=null`，但仍因延迟触发 `health_grade="degraded"`（`["elevated_ttft_p95"]`）。
- Account #8（运行态 `error`）：仍保持 `health_grade="unhealthy"`（`["account_status_error"]`）。

### 2.5 详情抽屉接口（`GET /accounts/:id/detail?window=1h`）验证

- **时序补齐**：所有账号均返回精确 **12 个 5 分钟连续时间桶**（空桶零值补齐且分位为 `null`）。
- **模型拆分**：Account #1 返回 2 个模型（`gpt-4o-mini` 6 次、`gpt-4o` 4 次），TTFT 与计数精确匹配。
- **错误分布与明细**：Account #3 返回 2 类错误分布（`429 × 3`、`502 × 2`）及 5 条完整 `recent_errors`；Account #5 返回 `recovered_by_failover: true` 与原始错误摘要 `"Primary upstream 502 failure #1"`。

---

## 3. Suite 3: 插件独立热插拔全生命周期测试

测试全程监控 `sub2api` 容器启动时间戳：
- 测试前 `sub2api.State.StartedAt`: `2026-11-24T15:10:49.446585252Z`
- 测试后 `sub2api.State.StartedAt`: `2026-11-24T15:10:49.446585252Z`（**零重启**）

| 阶段 | 执行命令 / 请求 | 预期结果 | 实测结果 | 状态 |
| :---: | :--- | :--- | :--- | :---: |
| 1 | `s2pctl disable account-quality` | 状态变为 `disabled` | `Plugin account-quality is now disabled` | **PASS** |
| 1a | `GET 8088/admin/accounts` (`Accept: text/html`) | 0 个插件注入标签 | `Injected tag count when disabled: 0` | **PASS** |
| 1b | `GET 8088/plugins/bootstrap.js` | 返回 `/* no active plugins */` | HTTP 200, `/* no active plugins */` | **PASS** |
| 1c | `GET 8088/plugins/account-quality/assets/loader.js` | 返回 `404` | HTTP `404` (`404 page not found`) | **PASS** |
| 1d | `POST 8088/api/plugins/account-quality/metrics/batch` | 返回 `404 PLUGIN_DISABLED` | HTTP `404`, `{"code":404,"message":"plugin account-quality is not enabled","reason":"PLUGIN_DISABLED"}` | **PASS** |
| 1e | `GET 8088/api/v1/admin/accounts` | Sub2API 原生接口不受影响 | HTTP `200`, `code: 0`, `total_accounts: 8` | **PASS** |
| 2 | `s2pctl uninstall account-quality --purge` | 插件清空 | `Uninstalled plugin account-quality (purged=true)`；`s2pctl list` → `No plugins installed.` | **PASS** |
| 3 | `POST 8088/api/plugins/install -F file=@dist/account-quality.tar.gz` | HTTP `201`，初始状态 `disabled` | HTTP `201`, SHA256 `24257957...`, `status: "disabled"` | **PASS** |
| 4 | `s2pctl enable account-quality` | 立即恢复注入、静态资源与指标接口 | HTML 注入恢复（含动态 CSP nonce），`loader.js` HTTP `200`（123,875 bytes），`metrics/batch` HTTP `200` | **PASS** |

---

## 4. Suite 4: 安全鉴权与阈值配置校验测试

### 4.1 鉴权边界测试（全部必须返回 `401`）

- 无认证头访问 `POST /metrics/batch`、`GET /accounts/1/detail`、`GET /config`、`GET /api/plugins` → 全部返回 **HTTP `401`**（`{"code":401,"message":"admin authentication required","reason":"UNAUTHORIZED"}`）。
- 伪造无效 Bearer Token 访问 `POST /metrics/batch`、`GET /config` → 全部返回 **HTTP `401`**（`UNAUTHORIZED`）。

### 4.2 阈值配置校验与缓存即时失效测试

- **6 组非法配置全量拦截（全部返回 HTTP `400 INVALID_CONFIG`）**：
  1. `ttft_p95_good_ms (5000) == ttft_p95_warn_ms (5000)` → `400`
  2. `ttft_p95_good_ms (6000) > ttft_p95_warn_ms (4000)` → `400`
  3. `error_rate_good_pct (15.0) > error_rate_warn_pct (10.0)` → `400`
  4. `auto_refresh_seconds = 5`（非 `0` 且不在 `10~300`）→ `400`
  5. `default_window = "30d"`（不在枚举集合）→ `400`
  6. `min_sample_count = 0`（不在 `1~1000`）→ `400`
- **合法更新与即时生效**：
  - `PUT /config` 将阈值更新为 `ttft_p95_good_ms=1500, ttft_p95_warn_ms=2300` → 返回 `200`；随后立即请求 `metrics/batch` 返回 `cache_hit: false`，Account #2（`ttft_p95_ms=2417`）即时由 `degraded` 切换为 **`unhealthy`（`["high_ttft_p95"]`）**。
  - 恢复默认阈值（`2000 / 5000`）后，Account #2 即时恢复为 `degraded`。

---

## 5. Suite 5: 性能开销与单元测试基准

### 5.1 反向代理延迟开销基准（`GET /health`，各 50 次请求）

| 模式 | 目标 | Min | Avg | P50 | P95 | Max | 代理附加开销（Avg / P50 / P95） |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| Keep-Alive | Direct Sub2API (`:8080`) | `0.341ms` | `0.443ms` | `0.404ms` | `0.746ms` | `0.857ms` | — |
| Keep-Alive | Via `plugin-host` (`:8088`) | `0.533ms` | `0.655ms` | `0.618ms` | `0.976ms` | `1.430ms` | **+0.212ms / +0.214ms / +0.230ms** |
| New TCP Conn | Direct Sub2API (`:8080`) | `0.623ms` | `0.793ms` | `0.763ms` | `1.062ms` | `1.229ms` | — |
| New TCP Conn | Via `plugin-host` (`:8088`) | `0.681ms` | `0.913ms` | `0.859ms` | `1.326ms` | `1.534ms` | **+0.120ms / +0.096ms / +0.264ms** |

### 5.2 遥测聚合接口冷/热缓存延迟基准（`POST /api/plugins/account-quality/metrics/batch`，8 账号）

| 场景 | 样本数 | Min | Avg | P50 | P95 | Max |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: |
| **Cold Cache**（跨 `15m / 1h / 6h / 24h / 7d` 全 5 窗口实时 PG 聚合） | 5 | `2.128ms` | `5.228ms` | `3.967ms` | `9.036ms` | `9.345ms` |
| **Warm Cache**（`1h` 窗口连续 20 次请求，全部 `cache_hit: true`） | 20 | `0.422ms` | `0.510ms` | `0.498ms` | `0.569ms` | `0.700ms` |

### 5.3 Go 单元测试与运行日志核查

- `(cd plugin-host && go test -count=1 ./...)`：`internal/auth`、`internal/plugin`、`internal/proxy`、`internal/telemetry` **4 个测试包全部 PASS**。
- `docker logs sub2api-plugin-host`：全测试周期内 **0 ERROR / 0 WARN**。

---

## 6. 测试后环境移交状态（Handover for Browser Visual QA）

- 临时 Mock 上游进程（端口 `19080`）与 `/tmp/qa_*` 脚本均已停止并清理。
- `account-quality` 插件已保持 **`enabled`** 状态，`s2pctl health` 返回 `status: ok, database: ok`。
- 数据库中保留 **8 个覆盖全 5 级健康度与全部关键场景的真实流量账号**（`#1 healthy`、`#2 degraded`、`#3 unhealthy (429+5xx)`、`#4 unhealthy (401 auth)`、`#5 failover primary`、`#6 failover backup (insufficient)`、`#7 idle`、`#8 error-status zero traffic`），可供浏览器可视化验收直接打开 `http://127.0.0.1:8088/admin/accounts` 进行 UI、Tooltip、抽屉 SVG 图表、明暗主题及热插拔视觉检验。


---

## 7. Suite 6：实机浏览器 UI 与交互视觉验收

- **验收地址**：`http://127.0.0.1:8088/admin/accounts`（官方 Sub2API `v0.2.25` Dark Mode）
- **控制台与网络检查**：全程 **0 Console Errors**、**0 Failed Network Requests (4xx/5xx)**。
- **桌面端渲染实测（已截图目视核验）**：
  - **顶部单行质量工具栏**：完整挂载于表格滚动容器顶部，清晰渲染时间窗切换（`15m`/`1h`/`6h`/`24h`/`7d`）、`含切流失败` 开关、本页健康汇总聚焦 Pills（`异常 3`、`降级 1`、`健康 1`、`空闲/样本不足 3`）、`本页排行`、`⚙` 阈值设置与自动刷新倒计时。
  - **3 个注入列位置与样式**：`TTFT 延迟 (P50 / P95)`、`错误率 / 成功率 (错误分布)`、`质量状态 (健康度与最近异常)` 严格位于右侧粘性 `操作` 列之前，列宽与字体、深色模式主题、红色左边框异常高亮均与原生页面无缝融合，无任何遮挡或错位。
  - **全 8 个测试账号数据核对**：`qa-fast-healthy`（`194ms / 197ms`，`0% (100%)`，`健康 · 评分 99`）、`qa-slow-degraded`（`2.41s / 2.42s`，`降级`）、`qa-error-429-502`（`55.6% (44.4%) 5/9 5xx:2 429:3`，`异常`）、`qa-auth-401`（`100% Auth:1`，`异常 · 401 鉴权`）、`qa-failover-primary`（`5xx:1`，`样本不足 · 502 (切流)`）、`qa-failover-backup`（`131ms / 133ms`，`样本不足`）、`qa-idle-zero`（`无流量`）、`qa-error-status-zero`（`异常 · 已停摆 · 账号已暂停调度`）全部渲染准确。
  - **右侧诊断抽屉与动态交互**：点击 `qa-error-429-502` 单元格正常弹出 560px 右侧「账号质量诊断」抽屉，4 格 KPI、原生 SVG 双轨时序图（支持双轨/请求量/TTFT 切换）、MECE 错误分布、按模型下钻（Top 10）与 5 条可展开错误明细全部正常呈现；切换 `24h` 窗口及开关 `含切流失败` 实时触发 `metrics/batch` 并即时更新 `qa-failover-primary` 状态，无报错。
- **实机视觉验收结论**：**PASS**。
