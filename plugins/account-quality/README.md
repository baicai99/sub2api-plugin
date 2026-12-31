# Account Quality Plugin (`account-quality`)

Zero-source-modification frontend plugin package (`v1.10.0`) for Sub2API's 「账号管理」 (`/admin/accounts`) and 「系统设置」 (`/admin/settings`) pages.

## Scheduling changes in v1.10.0

- **Change audit** defaults to `changes_only=true`. The heartbeat shows the last check, folded idle ticks, retention span and file usage. The seven filter pills send a single `guard_tag` value or a comma-separated OR list. Showing all batches also exposes older idle and dry-run records still in the main audit file. New previews live in `priority-dryrun.jsonl` separately.
- **Account diagnosis** reads `GET /accounts/{id}/causal-timeline?limit=10&window=7d`. A missing endpoint falls back to five legacy audit batches. Each version 2 snapshot shows five weighted contributions, imbalance and prior adjustments, runtime and speed penalties, clamps, EMA smoothing and the final score. The check mark requires the reconciled score to be within 0.1 points. A timeline entry can open its batch or preview a single-account rollback when eligible.
- **Live overview** shows model tearing, exploration, cache and zero-traffic probe guards. Select a badge to inspect evidence. An amber notice marks a stale or unavailable model-health bridge. Regular scoring and rollback remain available.
- **Card 4** edits `scoring.anti_noise_v2`. The What-If switch simulates v1.9 by disabling the six switches and setting online, relative TTFT and EMA thresholds to 2 samples, 2 samples and 30 minutes. The preview never writes configuration. Saving evaluates the actual draft again, checks the configuration version and requests confirmation for high-risk changes.
- **Card 5** previews the reminder delay after each notification. The defaults are 30, 60, 120, 240 and 480 minutes. Each interval is capped at 24 hours. Setting the limit to zero disables reminders. Alerts remain disabled by default.

## Package Structure

```text
plugins/account-quality/
├── plugin.json          # Plugin manifest (schema v1, v1.10.0, routes, capabilities, default_config)
├── assets/
│   ├── loader.js        # Self-contained IIFE frontend plugin (zero CDN, strict CSP safe)
│   └── loader.css       # Isolated stylesheet (prefix: s2p-aq-, Light + html.dark themes)
└── README.md
```

## Frontend Architecture

- **Global Runtime Contract (`window.__SUB2API_PLUGINS__` v1.0)**:
  - Registers via `register({ id, routes, mount, unmount })` with multi-route tracking (`['/admin/accounts', '/admin/settings']`) across SPA route transitions (`history.pushState`, `history.replaceState`, `popstate`, `hashchange`, plus lightweight pathname guard).
  - Cleanly switches between `/admin/accounts` and `/admin/settings` views and immediately executes full zero-residue `unmount()` when navigating away, disabling the plugin, or receiving a plugin-disabled response.
- **5-Column Table Layout, Dynamic Scoring (Engine v2) & Daily/Period Analytics**:
  - Extends `/admin/accounts` with **5 high-density monitoring columns** (`TTFT 延迟`, `输出速度` [TPS `Tok/s`], `错误率 / 成功率`, `缓存命中率`, `质量状态`), surfacing inline Engine v2 tier / dynamic score + priority projection (`动态 94 · P50→P1 ↑` / `↓`) and `待复检` pills inside Column 5, detailed TTFT / TPS / cache / `LatencyMS` freshness metrics in the Hover Tooltip, and an up-to-5-dimension **动态评分与优先级拆解** card (including >10s TTFT & low-TPS penalty badges and Engine v2 health/tier status) inside the **560px** single-account Diagnostic Drawer.
  - Adds the **智能调度 / 周期评估** toolbar button opening an **860px** slide-over panel (**智能调度与周期质量评估**) with evaluation and scheduling views.
    - **周期评估（日 / 周 / 月）** (`GET /daily`, `GET /daily/dates`, `GET /period`): supports single-day and multi-day presets (`single` / `7d` / `this_week` / `30d` / `this_month` / `custom`) with expandable per-day rows, `重新计算`, pool KPIs (including weighted cache hit rate), 5 clickable recharge tier filter pills (`强烈推荐加仓` / `正常维持` / `降额观察` / `建议停充` / `样本不足`), 4-period stability strip, and per-account evaluation table with anomaly attribution.
    - **实时动态评分与优先级调度** (`GET /scoring/overview`, `POST /scheduling/apply`, `GET /scheduling/audit`): Engine v2 tier badges (`T1–T6`), mode & credential readiness badges, 4 summary counters, sub-score / TPS / TTFT / cache / `LatencyMS` freshness table, **预演同步 (Dry-Run)**, and two-step confirmed live sync to Sub2API (priority sync via `PUT /api/v1/admin/accounts/{id}` and guarded TTFT circuit-breaker toggling via `POST /api/v1/admin/accounts/{id}/schedulable`).
- **Dedicated System Settings Tab (`/admin/settings`)**:
  - Waits via `MutationObserver` for `SettingsView.vue`'s `.settings-tabs` to finish loading and appends a native-styled **账号质量监控** tab button (matching Sub2API Light & `html.dark` tab aesthetics).
  - Mounts the independent panel `#settings-panel-account-quality` strictly **after `</form>`** so plugin inputs/actions never trigger Sub2API's native `@submit.prevent="saveSettings"`.
  - Switches seamlessly via CSS classes (`s2p-aq-tab-override`, `s2p-aq-native-hidden`) without mutating Vue's reactive state, supports direct deep-linking via `/admin/settings#plugin-account-quality`, and provides configuration cards (Plugin Status & Environment with safe two-step Disable, Collection & Default View settings, Health Thresholds with live 3-zone visual range bars, and **Card 4: 智能动态评分与非线性优先级映射** featuring Engine v2 `T1–T6` tier / canary / cold-start exploration / severe TTFT circuit-breaker settings, 5-dimension toggles incl. opt-in `cache_rate`, >10s TTFT & low-TPS penalty controls, non-upstream error exemption, v1 nonlinear curve presets + debounced `POST /scoring/preview-curve` SVG preview, `pinned_account_ids` guardrails, and Sub2API Admin API Key management via `/scheduling/admin-key`) plus an independent save/reset action bar.
- **Zero-Invasion DOM Anchoring & Virtual Scroll Safety**:
  - Prepends the single-row **Quality Monitor Toolbar** into `.table-scroll-container` (gracefully falling back to before `.table-wrapper`).
  - Injects **5 columns** (`TTFT 延迟`, `输出速度`, `错误率 / 成功率`, `缓存命中率`, `质量状态`) strictly before `lastElementChild` (`actions` sticky right column) in both `<thead>` and `<tr data-row-id="...">`, maintaining alignment even when users toggle `hiddenColumns`.
  - Protects `@tanstack/vue-virtual` spacer rows (`tr[aria-hidden="true"]`) and empty-state rows (`td[colspan]`) by saving `data-s2p-orig-colspan`, incrementing `colspan` by `+5` (`COL_DEFS.length`) while mounted, and restoring original values on `unmount()`.
  - Never reorders Vue-managed `<tr>` elements: page health focus pills dim non-matching rows via CSS (`s2p-aq-row-dimmed`), while cross-account sorting is provided via the **本页排行** popover.
  - Supports `<768px` mobile card views by reading `[data-field="id"]` and injecting a compact quality summary bar above card actions.
  - Coalesces `MutationObserver` callbacks with `requestAnimationFrame` and renders cached rows in O(1), debouncing `POST /api/plugins/account-quality/metrics/batch` (`80ms`) strictly for unseen visible `account_ids`.
- **Interactive Diagnostics**:
  - Toolbar controls: Time window selector (`15m`/`1h`/`6h`/`24h`/`7d`), Failover inclusion toggle (`含切流失败`), clickable health focus pills, **本页排行** popover, **阈值设置** modal (`GET`/`PUT /api/plugins/account-quality/config`), manual refresh + countdown timer (pauses when `document.hidden`), and automatic amber warning banner when `ops_monitoring_enabled === false`.
  - Rich smart-flip Hover Tooltip (`200ms` delay) displaying TTFT Avg/P50/P95/P99, duration, success/error counts, MECE 6-bucket breakdown, `health_reasons`, and latest error summary.
  - **560px Account Quality Diagnostic Drawer** (`GET /api/plugins/account-quality/accounts/:id/detail`): live runtime restriction banner, KPI cards (incl. TTFT, TPS, error rate, and cache hit rate), **动态评分与优先级拆解** card, pure inline SVG dual-track & cache hit rate timeseries chart (requests/errors stacked bars + TTFT P50/P95 and cache rate lines with threshold guides and hover readout), MECE proportion bar + error breakdown table, Top 10 model breakdown table, and recent 20 error logs with `Failover 已恢复` badge and one-click `request_id` copy.
- **Security, CSP & Clean Unmount**:
  - Zero external CDN dependencies, zero `eval` / `new Function`, zero inline event handlers (`onclick`, etc.), and strict HTML escaping on all upstream text.
  - Reads JWT from `localStorage.getItem('auth_token')`; pauses polling silently on `401`/`403`, auto-unmounts when the plugin is disabled, and degrades gracefully with non-blocking retry chip + backoff on `5xx`/network failures.
  - `unmount()` removes all `[data-s2p-plugin="account-quality"]` nodes, strips all `s2p-aq-*` classes, restores all `colspan` attributes, disconnects observers, aborts in-flight requests, and clears all timers.

## Calibrated Default Configuration

Runtime defaults (aligned with `plugin-host/internal/telemetry/types.go` `DefaultConfig()` and `assets/loader.js` `DEFAULT_CONFIG`):

| Key | Calibrated Default | Notes |
| :--- | :--- | :--- |
| `default_window` | `"1h"` | Default metrics aggregation window (`15m`/`1h`/`6h`/`24h`/`7d`) |
| `auto_refresh_seconds` | `30` | Background polling interval (pauses when tab is hidden) |
| `include_recovered_failovers` | `true` | Counts Failover-recovered upstream errors by default |
| `auth_error_immediate_unhealthy` | `true` | Immediate red alert on 401/403 authentication errors |
| `min_sample_count` | `8` | Minimum requests before grading healthy/degraded/unhealthy |
| `thresholds.ttft_p95_good_ms` / `warn_ms` | `8000` / `20000` | TTFT P95 good / warning boundaries (`8s` / `20s`) |
| `thresholds.error_rate_good_pct` / `warn_pct` | `5.0` / `15.0` | Error rate good / warning boundaries (`5%` / `15%`) |
| `scoring.algorithm_version` / `scheduling.mode` | `"v2"` / `"dry_run"` | Engine v2 active by default; live sync gated behind safe `dry_run` |

## Verification

```bash
node --check plugins/account-quality/assets/loader.js
node --test plugins/tests/account-quality-loader.test.mjs
```
