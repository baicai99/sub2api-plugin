# Sub2API 动态评分、优先级非线性映射与全天充值评估 — 场景回测、热更新与 E2E 验收报告（v1.2.0）

> **验收日期**：2026-11-25（UTC 2026-11-24）  
> **验收角色**：QA 测试与代码审计专家（QA Testing & Code Audit Expert）  
> **目标版本**：`plugin-host`（含 `internal/scoring` 动态评分与日评引擎）+ `account-quality` 前端插件 **`v1.2.0`**  
> **零修改基线**：官方 `weishaw/sub2api:0.2.25`（全程零重启、零文件改写）

---

## 0. 执行摘要（Executive Summary）

| 验收维度 | 状态 | 核心指标与结论 |
| :--- | :---: | :--- |
| **1. 自动化场景回测套件（4 大核心场景）** | **PASS** | 新增 [backtest_test.go](../plugin-host/internal/scoring/backtest_test.go)；全量 `go test -count=1 -race ./...`（5 个业务测试包）及 `go vet ./...` 100% 通过。 |
| **2. QA 现场发现并修复的真实缺陷（2 项）** | **FIXED & VERIFIED** | ① [hysteresis.go](../plugin-host/internal/scoring/hysteresis.go) 反饥饿多步恢复跨过 `50` 提前中止导致 `ProbePriority=25` 不可达 + 探针流量健康回升时误回落；② [service.go](../plugin-host/internal/scoring/service.go) 只读观测/Dry-Run 污染 `LastPriorityChangeAt` 触发 300s 假冷却。均已精准修复并通过回测与线上 E2E 回归验证。 |
| **3. 仅重建 `plugin-host` & 热更新至 `v1.2.0`** | **PASS** | `docker compose up -d --build --no-deps plugin-host` + `make plugin-pack/disable/uninstall/install/enable` 升级至 `account-quality 1.2.0 enabled`；`sub2api` 容器 `StartedAt` 保持 `2026-11-24T15:10:49.446585252Z` 不变，`docker diff sub2api` 为空。 |
| **4. 线上 `http://127.0.0.1:8088` 全量 E2E API 验收** | **PASS** | 覆盖 `metrics/batch`、`latency-samples`（稀疏 2/8 账号）、`scoring/overview`、`scoring/preview-curve`（51 采样点 + 5 分桶）、`scheduling/apply`（空体 `{}` 默认 `dry_run: true` 且 0 写入 Sub2API）、`scheduling/audit`、`daily` 与 `daily/dates`；`plugin-host` 日志 **0 ERROR / 0 WARN**。 |

---

## 1. 场景回测套件定量结果（`internal/scoring/backtest_test.go`）

执行命令：
```bash
cd plugin-host
go test -v -count=1 -race -run TestBacktest ./internal/scoring
go test -count=1 -race ./... && go vet ./...
```

### 1.1 Scenario 1 — 头部聚集 & 尾部陡峭拉开（12 账号池）

测试函数：`TestBacktestScenario1_HeadClusteringAndSteepTailSeparation`

| 账号 | 动态得分 `S` | 投影优先级 `P` | 分区 |
| :--- | :---: | :---: | :---: |
| `ch-01-elite-a` | `97.99` | **P1** | HEAD（Tier-1 平顶共享） |
| `ch-02-elite-b` | `97.32` | **P1** | HEAD（Tier-1 平顶共享） |
| `ch-03-elite-c` | `94.27` | **P1** | HEAD（Tier-1 平顶共享） |
| `ch-04-strong-a` | `91.75` | **P4** | HEAD（Tier-2 共享） |
| `ch-05-strong-b` | `87.72` | **P4** | HEAD（Tier-2 共享） |
| `ch-06-good-border` | `80.49` | **P8** | HEAD（Tier-3 共享） |
| `ch-07-mild-warn` | `72.31` | **P28** | mid（过渡区） |
| `ch-08-degraded-slow` | `56.75` | **P58** | DEGRADED |
| `ch-09-degraded-429` | `38.01` | **P82** | DEGRADED |
| `ch-10-severe-5xx` | `28.48` | **P91** | DEGRADED |
| `ch-12-auth-broken` | `15.00` | **P98** | DEGRADED（401 硬封顶） |
| `ch-11-rate-limited` | `6.89` | **P100** | DEGRADED |

- **量化验证结论**：
  - 全部 6 个 `S >= 80` 头部渠道紧密聚集在 **`[P1..P8]`**（头部内部极差 `intraSpread = 7 <= 9`），且前 3 名共享平顶 `P1`，保障 Sub2API 负载均衡不饿死次优优质渠道。
  - 全部 5 个 `S < 70` 劣化渠道被陡峭拉开至 **`[P58..P100]`**，头部最差与劣化最优之间的隔离间隙 **`headToDegradedGap = 50`**（为头部内部极差的 **7.1×**）。
  - 全池 12 账号两两满足严格单调非增性（`S_i > S_j => P_i <= P_j`）。

### 1.2 Scenario 2 — 稀疏 / 缺失 / 过期 `LatencyMS` 鲁棒性

测试函数：`TestBacktestScenario2_SparseMissingAndStaleLatencyRobustness`

| 子场景 | 输入特征 | 动态得分 `S` | 优先级 `P` | 关键可解释字段与断言 |
| :--- | :--- | :---: | :---: | :--- |
| **2A 零测速样本** | 健康线上流量 + **0 条 `LatencyMS`** | `96.43` | **P1** | `source=duration_proxy`, `probeW=0.0000`；权重平滑回流，**零误杀** |
| **2B 72h 过期慢测速** | 健康线上流量 + 72h 前 `9000ms` 慢测速 | `96.43` | **P1** | `freshness=0.0000`, `probeW=0.0000`；与 2A 得分完全一致（误差 `0.00`） |
| **2C 线上劣化 + 10h 前好测速** | 20% 错率 + TTFT P95 `6200ms` + 10h 前 `450ms` 测速 | `35.16` | **P85** | `freshness=0.3150`, `probeW=0.0472`, `relS=5.51`；旧好测速绝不掩盖线上故障 |
| **2D-1 近期 401 测速失败** | 10m 前 `401 invalid_api_key` 测速失败（0 线上恢复） | `15.00` | **P98** | `fatal=true`, `HardCap=15.0`, `reasons=[probe_auth_failed]` |
| **2D-2 近期 502 测速失败** | 10m 前 `502 bad gateway` 测速失败（0 线上恢复） | `55.00` | **P61** | `fatal=false`, `HardCap=55.0`, `reasons=[probe_failed_recent]` |
| **2D-3 线上 2 次成功自动解封** | 同 2D-2，但测速后出现 `OnlineSuccessPostTest=2` | `82.73` | **P8** | `HardCap=nil`, `reasons=[probe_failure_overridden_by_online_recovery]` |

### 1.3 Scenario 3 — 多周期防抖滞回 & 反饥饿受控恢复

测试函数：`TestBacktestScenario3_MultiTickAntiFlapAndAntiStarvationRecovery`

| Tick | 模拟时刻 | `rawS` | `emaS` | `tgtP → projP` | `action` | `hysteresis_status` | `probe` | 行为验证 |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :--- |
| Tick0: Healthy Baseline | `t+0m` | `97.65` | `97.65` | `1 → 1` | `keep` | `stable` | `false` | 稳态驻留 `P1` |
| Tick1: Transient Blip | `t+2m` | `93.54` | `95.39` | `1 → 1` | `keep` | `stable` | `false` | 单次轻微抖动不震荡 |
| Tick2: Severe Peak Outage | `t+4m` | `3.61` | `44.91` | `75 → 75` | `demote` | `emergency_bypass` | `false` | 暴跌绕过冷却立即隔离至尾部 `P75` |
| Tick3: Idle Tail 16m (`<30m`) | `t+20m` | `25.84` | `34.42` | `86 → 86` | `demote` | `pending_change` | `false` | 未满 30m 冷却不提前探针 |
| Tick4: Starvation Trigger | `t+36m` | `26.63` | `30.13` | `89 → 71` | `probe_recover` | `starvation_probe` | `true` | 满 30m 触发反饥饿，受 `MaxStepUp=15` 限幅 |
| Tick4+1..+4: Probe Steps | `t+42m..60m` | `26.63` | `26.77` | `92 → 56 → 41 → 26 → 25` | `probe_recover` | `starvation_probe` | `true` | 平滑递进精准落地 `ProbePriority=25` |
| TickRec-1..3: Healthy Resume | `t+66m..78m` | `97.65` | `44.49 → 67.75` | `75/56/38 → 25` | `keep` | `starvation_probe` | `false` | 健康探针流量推升 EMA，稳守 `P25` 不误回落 |
| TickRec-4..6: Smooth Return | `t+84m..96m` | `97.65` | `75.23 → 85.04` | `21 → 10 → 4` | `promote` | `pending_change` | `false` | 受 `MaxStepUp=15` 约束平滑回归头部 `P4` |

### 1.4 Scenario 4 — 全天多时段评估 & 老板充值决策准确性（7 典型渠道）

测试函数：`TestBacktestScenario4_FullDayMultiPeriodAndRechargeDecisions`（模拟 `2026-11-23` 全天 24 小时完整闭环）：

| 渠道 | 排名 | 日评得分 | 充值建议层级 | 中文标签 | 高峰崩盘 | Failover 掩盖 | 决策依据摘要 |
| :--- | :---: | :---: | :---: | :---: | :---: | :---: | :--- |
| `1-all-day-champion` | **#1** | `98.35` | `strong_topup` | 强烈推荐加仓 | `false` | `false` | 全天 600 次请求 0% 错率，TTFT P95 `620ms`，稳定分 100.0 |
| `2-solid-maintainer` | **#2** | `89.18` | `maintain` | 正常维持 | `false` | `false` | 稳定运行（错率 1.67%），TTFT P95 `2800ms` 略高于加仓线 |
| `3-night-good-evening-collapse` | **#3** | `51.21` | `stop_topup` | 建议停充 | **`true`** | `false` | 晚间高峰（18-24）严重崩盘（得分 29.1，硬错率 22.2%）一票否决 |
| `4-silent-failover-bleeder` | **#4** | `47.77` | `stop_topup` | 建议停充 | `true` | **`true`** | 0 客户端可见错，但真实上游错率 20.0% 全部被切流掩盖，精准揭露 |
| `5-auth-broken-dying` | **#5** | `25.00` | `stop_topup` | 建议停充 | `true` | `false` | `status=error` + 24 次 401/403 鉴权失败 |
| `6-healthy-unused-backup` | `-` | `-` | `insufficient_data` | 样本不足暂不评估 | `false` | `false` | 仅 5 次请求（`< 20` 门槛），中性保护绝不误判停充 |
| `7-manually-disabled` | `-` | `-` | `excluded_disabled` | 已停用不参评 | `false` | `false` | 手动停用渠道自动排除 |

---

## 2. QA 现场发现并修复的真实缺陷记录

1. **缺陷 #1（Medium/High — `internal/scoring/hysteresis.go`）**：
   - **现象**：默认参数下（`DemotedPriorityThreshold=50`, `MaxStepUp=15`, `ProbePriority=25`），尾部账号执行反饥饿恢复时，只要单步跨过 `50`（如 `86→71→56→41` 或 `60→45`），`hystUpdateDemotedTracking` 会清空 `DemotedSince`，外层 `currP >= tailThresh` 随之失效，导致 **所有账号数学上永远无法抵达 `ProbePriority=25`**；且到达探针档后若首批健康流量让 EMA 从 `26.77` 跃升至 `44.49`，因 `targetRaw=75 > 25` 会立刻被反手降回 `P75` 再次饿死。
   - **修复**：在 [hysteresis.go](../plugin-host/internal/scoring/hysteresis.go#L131-L216) 中解耦新触发与持续恢复（`continuingRecovery`），并在 `ProbeTriggeredAt != nil` 且健康探针流量推动 EMA 上行（`DynamicScore > PrevEMAScore`）时维持探针档位直至 EMA 追平；同步更新 [hysteresis_test.go](../plugin-host/internal/scoring/hysteresis_test.go#L252-L291)。
2. **缺陷 #2（High — `internal/scoring/service.go`）**：
   - **现象**：线上 E2E 测试发现，调用只读 `POST /metrics/batch` 后 1 秒再调用 `GET /scoring/overview?refresh=true`，全部 7 个活跃账号被错误标为 `hyst=cooldown (300s)`，`pending_changes_count` 从 `8` 跌至 `1`。根因在于 `evaluatePool` 在只读观测与 Dry-Run 期间直接将模拟的 `finalState.LastPriorityChangeAt = &now` 持久化写入了 `state.json`。
   - **修复**：在 [service.go](../plugin-host/internal/scoring/service.go#L323-L345) 与 [service.go](../plugin-host/internal/scoring/service.go#L852-L872) 中将观测态（仅更新 EMA 与基于真实 `acc.Priority` 的 `DemotedSince`）与滞回变更态分离，仅在真实执行写回（`!dryRun && ch.Status == "applied"`）时落盘 `LastPriorityChangeAt` / `ProbeTriggeredAt`。

---

## 3. 零修改重建与 `v1.2.0` 热更新审计证据

```text
sub2api StartedAt BEFORE : 2026-11-24T15:10:49.446585252Z
Rebuild Command          : docker compose up -d --build --no-deps plugin-host
Hot-Update Commands      : make plugin-pack && make plugin-disable && make plugin-uninstall && make plugin-install && make plugin-enable && make plugin-list
Installed Plugin         : account-quality  1.2.0  enabled  账号质量监控 (Account Quality)
sub2api StartedAt AFTER  : 2026-11-24T15:10:49.446585252Z  (ZERO RESTART!)
docker diff sub2api      : (empty, 0 bytes — ZERO SOURCE/FILESYSTEM MODIFICATION!)
plugin-host logs         : 0 ERROR / 0 WARN (strict read-only PostgreSQL mode verified)
```

---

## 4. 线上 `http://127.0.0.1:8088` 全量 E2E API 实测证据

基于本地保留的 8 个真实流量 QA 账号（流量发生于 `2026-11-24 23:18 CST`，落于 6h Long 窗口及 `2026-11-24` 完整日评区间）执行全量接口验证：

1. **`POST /api/plugins/account-quality/metrics/batch`（`window="6h"`）**：全部 8 账号均返回原指标及新增 `current_priority`、`dynamic_score`、`projected_priority`、`score_breakdown`、`latency_source`。
2. **`POST / GET /api/plugins/account-quality/latency-samples`**：仅对 2 个账号（`#1=420ms`, `#2=4100ms`）写入稀疏人工样本，保留其余 6 个账号为 0 人工样本；返回 `accepted=2`，`GET` 返回 `account_count=2`。
3. **`GET /api/plugins/account-quality/scoring/overview?refresh=true&include_disabled=true`**：
   - `mode: "dry_run"`, `auto_apply_ready: false`, `pending_changes_count: 8`, **0 误冷却**：
   - `#1 qa-fast-healthy`: `dynS=82.44`, `projP=8`（头部 `[1..10]`, `src=manual_sample`）
   - `#2 qa-slow-degraded`: `dynS=77.42`, `projP=16`（`src=manual_sample`）
   - `#6 qa-failover-backup`: `dynS=75.60`, `projP=21`（`src=duration_proxy`）
   - `#7 qa-idle-zero`: `dynS=72.00`, `projP=29`（`src=none`）
   - `#4 qa-auth-401` / `#5 qa-failover-primary`: `dynS=69.40`, `projP=34`（3.5h 前单条错误经长窗贝叶斯平滑）
   - `#3 qa-error-429-502`: `dynS=66.66`, `projP=40`（`src=duration_proxy`）
   - `#8 qa-error-status-zero`: `dynS=0.00`, `projP=100`（`emergency_bypass`）
4. **`POST /api/plugins/account-quality/scoring/preview-curve`**：返回 **51 个曲线坐标点**（`(0→100)` 至 `(100→1)`）、**5 个优先级分布桶**（`1-10`, `11-25`, `26-50`, `51-75`, `76-100`）及完整 `impact_summary`（`would_change_count=8, avg_abs_delta=27, max_abs_delta=50`）。
5. **`POST /api/plugins/account-quality/scheduling/apply`（空请求体 `{}`）**：
   - 返回 `dry_run: true`, `summary: {total_evaluated: 8, eligible: 6, applied: 0, dry_run_planned: 6, skipped: 2, failed: 0}`。
   - 前后比对 Sub2API `GET /api/v1/admin/accounts` 全部 8 账号 `priority` 字段 **100% 未变更**。
   - `GET /api/plugins/account-quality/scheduling/audit?limit=10` 准确记录该次 `run_id` 与 `dry_run: true` 审计条目。
6. **`GET /api/plugins/account-quality/daily?date=2026-11-24&refresh=true`、`GET /daily?refresh=true` & `GET /daily/dates`**：
   - `2026-11-24` 完整归档日评：`is_finalized=true`, 4 个运行阶段完整汇总（`evening_18_24`: 31 reqs, 22.58% err），`#4/#5/#8` 判为 `stop_topup`（`建议停充`），低样本 `#1/#2/#3/#6/#7` 严格判为 `insufficient_data`（`样本不足暂不评估`）。
   - `2026-11-25` 当日实时日评：`is_partial_day=true`，4 阶段 + 8 账号结构完整；`/daily/dates` 返回 2 条已落盘日期索引。
