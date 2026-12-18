# Sub2API Account-Quality 动态评分、优先级映射与每日评估 — 增量架构契约

> [!NOTE]
> **历史基线冻结声明（v1.4 Contract Baseline）**
> 本文档正文冻结于 **v1.4** 契约基线（Engine v1 非线性曲线 + `1~1000` 重校准 + Opt-In 第 5 维 `cache_rate` + `daily.go` 日评），保留供历史架构追溯。当前代码库已在此基线上演进以下核心增量，现行规范与总览请以 [AGENTS.md](../AGENTS.md) 与 [README.md](../README.md) 为准：
> - **Engine v2 默认调度引擎**（`algorithm_version: "v2"`，可回滚 `"v1"`）：新增 `v2_health.go` / `v2_score.go` / `v2_tiers.go` / `v2_controller.go` / `v2_pipeline.go`，支持 `T1–T6` 分组池经验分位分档、T1 短板闸门、强制 `>10s` TTFT 与低 TPS 扣分护栏、有界金丝雀恢复及冷启动探索；
> - **官方 Admin API 双写通道**：在 `PUT /api/v1/admin/accounts/{id}`（`{"priority": N}`）之外，新增 `POST /api/v1/admin/accounts/{id}/schedulable`（`{"schedulable": bool}`）用于持续严重 TTFT 熔断与渐进恢复（受 `dry_run`、双闸门、`pinned_account_ids`、同组最后可调度账号保护与分组熔断比例上限约束）；
> - **多日周期评估与扩展端点**：`handler.go` 扩展至 12 条端点，新增 `period.go` 周期聚合报告（`GET /api/plugins/account-quality/period`）及 Admin API Key 管理端点（`GET`/`PUT`/`DELETE /api/plugins/account-quality/scheduling/admin-key`）；
> - **前端视图演进**：`/admin/accounts` 扩展为 5 列（新增输出速度 TPS 与缓存命中率），智能调度与周期评估面板升级为 860px。

> **文档角色**：数据与存储架构工程师（Data & Systems Engineer）  
> **适用仓库**：`sub2api-plugin`（`sub2api-plugin-host` Go 1.23 + `plugins/account-quality`）  
> **架构基线**：零 Sub2API 源码修改、零 Sub2API PostgreSQL 写入（强制 `default_transaction_read_only=on` 与 `statement_timeout=3000ms`）、100% 向后兼容现有 `/api/plugins/account-quality/*` API 与 `AccountQualityConfig`；优先级全区间对齐 Sub2API **`1 ~ 1000`**（严禁硬编码 `100` 上限）并支持实时评分维度自由组合。  
> **状态**：Implementation-Ready Architecture Contract（v1.3 同步 `1~1000` 曲线重校准与 `scoring.dimensions` 自由组合契约；v1.4 同步第 5 维「缓存命中率（Cache Hit Rate，Opt-In）」只读特征、配置结构与 REST API 契约）

---

## 目录

1. [增量集成方案（零破坏性变更）](#1-增量集成方案零破坏性变更)
2. [只读 PostgreSQL 特征查询契约（`repo_ext.go`）](#2-只读-postgresql-特征查询契约repo_extgo)
3. [隔离本地存储布局（`PLUGIN_DATA_DIR`）](#3-隔离本地存储布局plugin_data_dir)
4. [安全优先级同步至 Sub2API（零写库、零改源码）](#4-安全优先级同步至-sub2api零写库零改源码)
5. [完整 REST API 契约](#5-完整-rest-api-契约)
6. [并行子代理文件所有权矩阵（零合并冲突）](#6-并行子代理文件所有权矩阵零合并冲突)

---

## 1. 增量集成方案（零破坏性变更）

### 1.1 包拓扑与单向依赖设计（无循环依赖）

新增独立包 `sub2api-plugin-host/internal/scoring`，严格维持单向依赖 DAG，不引入任何新的外部 Go 依赖（复用现有 `github.com/jackc/pgx/v5` 与 `golang.org/x/sync`）：

```mermaid
flowchart TD
    Main["cmd/plugin-host/main.go"]
    Cfg["internal/config"]
    Auth["internal/auth"]
    Plugin["internal/plugin"]
    HTTPX["internal/httpx"]
    Telemetry["internal/telemetry<br/>(Repository, ConfigStore, Service, Handler)"]
    Scoring["internal/scoring<br/>(repo_ext, store, engine, curve, hysteresis, daily, sync_client, scheduler, service, handler)"]

    Main --> Cfg
    Main --> Auth
    Main --> Plugin
    Main --> Telemetry
    Main --> Scoring

    Scoring --> Telemetry
    Scoring --> HTTPX
    Telemetry --> HTTPX
    Telemetry -. "ScoreEnricher 接口注入<br/>(依赖倒置，无反向 import)" .-> Scoring
```

**关键解耦点**：
1. `internal/telemetry` **绝不** import `internal/scoring`。
2. `internal/telemetry/types.go` 定义轻量接口 `ScoreEnricher`（及 `AccountScoreSnapshot` / `ScoreBreakdown` 值对象）。
3. `cmd/plugin-host/main.go` 装配完成后调用：
   - `telemetrySvc.SetScoreEnricher(scoringSvc)`：使 `/metrics/batch` 和 `/accounts/{id}/detail` 自动附带实时动态评分字段。
   - `telemetrySvc.SetOnConfigChanged(func(cfg telemetry.AccountQualityConfig) { scoringSvc.InvalidateCache() })`：`PUT /config` 变更后立即失效评分与曲线预览缓存。
   - `pluginMgr.SetOnPurgeConfig(...)`：卸载且 `purge=true` 时同步重置 `telemetrySvc.ReloadConfig()` 与 `scoringSvc.ResetOnPurge()`。
4. `telemetry.Service` 对 `scoreEnricher` 采用 **Fail-Open** 策略：
   - 当 `scoreEnricher == nil`（如既有单元测试 `telemetry/service_test.go`）或 `cfg.EffectiveScoring().Enabled == false` 时，不执行额外查询，响应保持与 v1.1.0 字节级语义一致。
   - 当 `scoreEnricher.EnrichBatch` 返回错误时，仅打印 `slog.Warn`，不阻断 `/metrics/batch` 返回基础质量监控数据。
5. `telemetry.Repository` 接口 **保持 100% 不变**，确保 `telemetry/service_test.go` 中的 `mockRepo` 无需改动即可直接通过编译与测试。

---

### 1.2 `cmd/plugin-host/main.go` 增量装配流程

在现有 `main.go` 第 64–93 行基础上增量接入（原有路由与反向代理逻辑完全保留）：

```go
// 3. Existing telemetry store & service
cfgStore, err := telemetry.NewConfigStore(pluginMgr.ConfigPath(telemetry.PluginIDAccountQuality))
telemetrySvc := telemetry.NewService(repo, cfgStore)

// 3.5 NEW: Dynamic scoring, daily report & optional safe priority sync
scoringRepo := scoring.NewPostgresFeatureRepo(repo) // reuses the SAME read-only pgxpool
scoringStore, err := scoring.NewStore(pluginMgr.DataDir())
syncClient := scoring.NewSub2APIAdminClient(cfg.Sub2APIUpstreamURL, cfg.Sub2APIAdminAPIKey)
scoringSvc := scoring.NewService(scoringRepo, scoringStore, cfgStore, syncClient, logger)

telemetrySvc.SetScoreEnricher(scoringSvc)
telemetrySvc.SetOnConfigChanged(func(_ telemetry.AccountQualityConfig) {
    scoringSvc.InvalidateCache()
})
pluginMgr.SetOnPurgeConfig(func(pluginID string) {
    if pluginID == telemetry.PluginIDAccountQuality {
        telemetrySvc.ReloadConfig()
        scoringSvc.ResetOnPurge()
    }
})

// 3.6 NEW: Background scheduler (safe no-op for priority sync unless mode=="auto" && SUB2API_ADMIN_API_KEY!="")
scoringScheduler := scoring.NewScheduler(scoringSvc, cfgStore, logger)
scoringScheduler.Start(ctx) // stops cleanly on SIGINT/SIGTERM via ctx.Done()

// 5. Register routes (all guarded by verifier.RequireAdmin + pluginMgr.IsEnabled)
telemetryHandler := telemetry.NewHandler(telemetrySvc, pluginMgr)
telemetryHandler.RegisterRoutes(mux, verifier.RequireAdmin)

scoringHandler := scoring.NewHandler(scoringSvc, pluginMgr)
scoringHandler.RegisterRoutes(mux, verifier.RequireAdmin)
```

> **优雅停机**：`scoringScheduler` 监听 `ctx.Done()`，在收到 `SIGINT`/`SIGTERM` 时停止调度新任务并等待当前进行中的单次周期结束（带超时上限），与 `server.Shutdown` 并行协调退出。

---

### 1.3 `AccountQualityConfig` 向后兼容扩展

在 `internal/telemetry/types.go` 中为 `AccountQualityConfig` 增加可选嵌套块 `Scoring *ScoringConfig`：

```go
type AccountQualityConfig struct {
    DefaultWindow               string         `json:"default_window"`
    AutoRefreshSeconds          int            `json:"auto_refresh_seconds"`
    IncludeRecoveredFailovers   bool           `json:"include_recovered_failovers"`
    AuthErrorImmediateUnhealthy bool           `json:"auth_error_immediate_unhealthy"`
    MinSampleCount              int            `json:"min_sample_count"`
    Thresholds                  Thresholds     `json:"thresholds"`
    Scoring                     *ScoringConfig `json:"scoring,omitempty"`
}
```

#### 完整 `ScoringConfig` 结构与安全默认值（v1.4：`1 ~ 1000` 优先级区间 + 5 维 `dimensions` 自由组合，含 Opt-In `cache_rate`）

```go
type ScoringConfig struct {
    Enabled        bool                  `json:"enabled"`
    Preset         string                `json:"preset"` // "balanced" (default) | "aggressive" | "conservative" | "custom"
    Dimensions     ScoringDimensionsCfg  `json:"dimensions"`
    Weights        ScoringWeightsCfg     `json:"weights"`
    CacheRate      ScoringCacheRateCfg   `json:"cache_rate"`
    Windows        ScoringWindowsCfg     `json:"windows"`
    Latency        ScoringLatencyCfg     `json:"latency"`
    Reliability    ScoringReliabilityCfg `json:"reliability"`
    EMA            ScoringEMACfg         `json:"ema"`
    Curve          PriorityCurveCfg      `json:"curve"`
    Hysteresis     HysteresisCfg         `json:"hysteresis"`
    AntiStarvation AntiStarvationCfg     `json:"anti_starvation"`
    Scheduling     SchedulingSyncCfg     `json:"scheduling"`
    Daily          DailyReportCfg        `json:"daily"`
}

// 三态 *bool 维度开关：前 4 维 nil 等价于默认 true；第 5 维 cache_rate nil 等价于默认 false（Opt-In），
// 确保旧版 4 维配置升级后分值、优先级与 ScoringProfileHash 100% 一致（零误重置 EMA）。
// 校验硬约束：5 个核心维度至少启用 1 个且启用权重之和 >= 0.01；且仅作用于实时动态评分，绝不影响 daily.go 每日总结。
type ScoringDimensionsCfg struct {
    Reliability             *bool  `json:"reliability,omitempty"`                // default: true
    TTFT                    *bool  `json:"ttft,omitempty"`                       // default: true
    Latency                 *bool  `json:"latency,omitempty"`                    // default: true
    Stability               *bool  `json:"stability,omitempty"`                  // default: true
    CacheRate               *bool  `json:"cache_rate,omitempty"`                 // default: false (Opt-In)
    AllowDurationFallback   *bool  `json:"allow_duration_fallback,omitempty"`    // default: true (仅 Latency 启用时生效)
    MissingActiveDataPolicy string `json:"missing_active_data_policy,omitempty"` // "hold_priority" (default) | "fallback_prior"
}

type ScoringWeightsCfg struct {
    Reliability float64 `json:"reliability"` // default: 0.45
    TTFT        float64 `json:"ttft"`        // default: 0.25
    Latency     float64 `json:"latency"`     // default: 0.15
    Stability   float64 `json:"stability"`   // default: 0.15
    CacheRate   float64 `json:"cache_rate"`  // default: 0.15 (一键启用 cache_rate 后自动在启用集内重归一化)
}

// ScoringCacheRateCfg 配置第 5 维「缓存命中率」锚定对数成本核 engCacheRateScore(r; g, w) 与低量保护门槛。
type ScoringCacheRateCfg struct {
    GoodPct        float64 `json:"good_pct"`         // default: 90.0 (对齐 S_good=88.0 锚点；需 0 < warn_pct < good_pct <= 100)
    WarnPct        float64 `json:"warn_pct"`         // default: 80.0 (对齐 S_warn=60.0 锚点)
    MinInputTokens int64   `json:"min_input_tokens"` // default: 16384 (Turn-1 / 低量中性保护下限)
    MinRequests    int64   `json:"min_requests"`     // default: 8     (最小可缓存资格请求数)
}

type ScoringWindowsCfg struct {
    ShortMinutes  int     `json:"short_minutes"`  // default: 15
    MediumMinutes int     `json:"medium_minutes"` // default: 60
    LongMinutes   int     `json:"long_minutes"`   // default: 360 (6h)
    ShortWeight   float64 `json:"short_weight"`   // default: 0.50
    MediumWeight  float64 `json:"medium_weight"`  // default: 0.30
    LongWeight    float64 `json:"long_weight"`    // default: 0.20
    WindowDampK   float64 `json:"window_damp_k"`  // default: 2.0
}

type ScoringLatencyCfg struct {
    GoodMs                  int     `json:"good_ms"`                   // default: 2500
    WarnMs                  int     `json:"warn_ms"`                   // default: 8000
    HalfLifeHours           float64 `json:"half_life_hours"`           // default: 6.0
    MaxAgeHours             float64 `json:"max_age_hours"`             // default: 48.0
    FailCapNonAuth          float64 `json:"fail_cap_non_auth"`         // default: 55.0
    FailCapAuth             float64 `json:"fail_cap_auth"`             // default: 15.0
    FailRecentHours         float64 `json:"fail_recent_hours"`         // default: 2.0
    OnlineRecoverySuccesses int     `json:"online_recovery_successes"` // default: 2
    DurationGoodMs          int     `json:"duration_good_ms"`          // default: 8000
    DurationWarnMs          int     `json:"duration_warn_ms"`          // default: 25000
}

type ScoringReliabilityCfg struct {
    PriorScore              float64 `json:"prior_score"`               // default: 72.0
    BayesK                  float64 `json:"bayes_k"`                   // default: 8.0 (在线维度贝叶斯收缩常数)
    ProbeBayesK             float64 `json:"probe_bayes_k"`             // default: 0.25 (纯探针单维新鲜度耦合置信度常数)
    WeightAuth              float64 `json:"weight_auth"`               // default: 3.0
    WeightTimeout           float64 `json:"weight_timeout"`            // default: 2.0
    Weight5xx               float64 `json:"weight_5xx"`                // default: 1.5
    Weight429               float64 `json:"weight_429"`                // default: 0.75
    Weight4xx               float64 `json:"weight_4xx"`                // default: 0.50
    WeightOther             float64 `json:"weight_other"`              // default: 1.0
    RecoveredFailoverFactor float64 `json:"recovered_failover_factor"` // default: 0.70
}

type ScoringEMACfg struct {
    AlphaUp         float64 `json:"alpha_up"`          // default: 0.25 (稳健回升)
    AlphaDown       float64 `json:"alpha_down"`        // default: 0.55 (快速下降)
    ResetGapMinutes int     `json:"reset_gap_minutes"` // default: 30
}

type PriorityTier struct {
    MinScore float64 `json:"min_score"` // inclusive lower bound [0..100]
    Priority int     `json:"priority"`  // target priority [1..1000]
}

// 1 ~ 1000 重校准默认均衡曲线（严禁硬编码 100 上限）
type PriorityCurveCfg struct {
    Type               string         `json:"type"`                 // "head_cluster_tail_spread" (default) | "power" | "sigmoid"
    PriorityMin        int            `json:"priority_min"`         // default: 1    (Sub2API 最高优先级)
    PriorityMax        int            `json:"priority_max"`         // default: 1000 (Sub2API 最低优先级)
    HeadScoreThreshold float64        `json:"head_score_threshold"` // default: 80.0
    HeadPriorityCeil   int            `json:"head_priority_ceil"`   // default: 20
    HeadExponent       float64        `json:"head_exponent"`        // default: 1.6
    TailSteepness      float64        `json:"tail_steepness"`       // default: 2.4
    HeadBucketMode     string         `json:"head_bucket_mode"`     // "tiered" (default) | "continuous"
    HeadTierHysteresis float64        `json:"head_tier_hysteresis"` // default: 1.5
    HeadTiers          []PriorityTier `json:"head_tiers,omitempty"` // default: [>=92->1, >=85->6, >=80->15]
}

type HysteresisCfg struct {
    MinScoreDelta      float64 `json:"min_score_delta"`      // default: 3.0
    MinPriorityDelta   int     `json:"min_priority_delta"`   // default: 5
    CooldownSeconds    int     `json:"cooldown_seconds"`     // default: 300 (5 min)
    MaxStepUp          int     `json:"max_step_up"`          // default: 150 (升权单步限幅，降权不限幅)
    EmergencyDropDelta float64 `json:"emergency_drop_delta"` // default: 20.0 (仅同 scoring_profile_hash 下生效)
    EmergencyBypass    bool    `json:"emergency_bypass"`     // default: true
}

type AntiStarvationCfg struct {
    Enabled                  bool `json:"enabled"`                    // default: true
    DemotedPriorityThreshold int  `json:"demoted_priority_threshold"` // default: 500
    CooldownMinutes          int  `json:"cooldown_minutes"`           // default: 30
    ProbePriority            int  `json:"probe_priority"`             // default: 180
    ProbeBudgetPerHour       int  `json:"probe_budget_per_hour"`      // default: 4
    AuthLockMinutes          int  `json:"auth_lock_minutes"`          // default: 120
    ProbeCooldownHours       int  `json:"probe_cooldown_hours"`       // default: 6
}

type SchedulingSyncCfg struct {
    Mode             string  `json:"mode"`                // "dry_run" (default) | "auto"
    IntervalSeconds  int     `json:"interval_seconds"`    // default: 60 (min 30, max 3600)
    MaxChangesPerRun int     `json:"max_changes_per_run"` // default: 50
    OnlySchedulable  bool    `json:"only_schedulable"`    // default: true
    PinnedAccountIDs []int64 `json:"pinned_account_ids"`  // default: []
}

type DailyReportCfg struct {
    DefaultTimezone        string `json:"default_timezone"`          // default: "Asia/Shanghai"
    RetentionDays          int    `json:"retention_days"`            // default: 90
    TodayCacheTTLSeconds   int    `json:"today_cache_ttl_seconds"`   // default: 300 (5m)
    MinRequestsForDecision int    `json:"min_requests_for_decision"` // default: 20
    StrongTopupMinRequests int    `json:"strong_topup_min_requests"` // default: 80
    PeakMinRequests        int    `json:"peak_min_requests"`         // default: 15
}
```

#### 向后兼容加载、维度三态归一化与保存语义（零迁移失败）

| 场景 | 行为保证 |
| :--- | :--- |
| 旧版 `configs/account-quality.json`（无 `"scoring"` 或无 `"scoring.dimensions"` / `"cache_rate"` 字段） | `ConfigStore.Reload()` 以 `DefaultConfig()` 为底板执行 `json.Unmarshal`；缺失的 `scoring` 自动填充安全默认值（`mode="dry_run"`、`priority_max=1000`）；`dimensions` 中前 4 维为 `nil` 的 `*bool` 解释为 `true`，第 5 维 `cache_rate` 为 `nil` 时默认 **`false`（Opt-In）**，`weights.cache_rate` 补齐 `0.15`，`cache_rate` 阈值块补齐 `{90.0, 80.0, 16384, 8}`；旧 4 维配置的分值、优先级与 `ScoringProfileHash` 保持 100% 不变。 |
| JSON 中显式写入 `"scoring": null` | `Reload()` 在反序列化后若检测到 `cfg.Scoring == nil`，自动补回 `DefaultScoringConfig()`。 |
| 旧版前端/脚本 `PUT /config`（只传 v1.1.0 顶层字段，未传 `scoring`） | `handlePutConfig` 先通过 `h.service.GetConfig()` 深度拷贝当前配置（含已保存的 `Scoring` 与 `Dimensions`），再 `Decode(&cfg)`，未传的 `scoring` 完整保留不被清空。 |
| 新版 UI 局部 `PUT /config`（如仅开启 `{"scoring":{"dimensions":{"cache_rate":true}}}` 或关闭 `stability`） | 三态 `*bool` 精确区分「显式传 `true/false`」与「未传 `nil`」，未提交的其他维度保持原值；校验确保 5 维中至少 1 个核心维度为 `true` 且启用权重之和 `>= 0.01`。 |
| 旧版 Go 单元测试直接构造 `AccountQualityConfig{...}`（`Scoring == nil`） | `ValidateConfig(cfg)` 仅当 `cfg.Scoring != nil` 时校验 `Scoring`；所有读取方调用 `cfg.EffectiveScoring()` 保证永不出现空指针。 |

#### 实时评分 5 维自由组合核心算法契约（`engine.go` × `hysteresis.go` × `daily.go`）

1. **启用集内动态权重重归一化与 `unusedLatW` 受限分流**：
   - 先对已启用核心维度（`reliability` / `ttft` / `latency` / `stability` / Opt-In `cache_rate`）按名义权重求和重归一化得到 $\tilde{w}_m$（关闭维度 $\tilde{w}_m = 0$；要求 `enabledCount >= 1` 且 `enabledSum >= 0.01`）。
   - 若 `latency` 启用，$w_{\text{probe}} = \tilde{w}_{\text{lat}} \cdot f_{\text{fresh}}(\Delta t)$，$\text{unusedLatW} = \max(0,\, \tilde{w}_{\text{lat}} - w_{\text{probe}})$；仅在**已启用且当前有可用数据**的接收者（`dur` 占 0.40 需 `allow_duration_fallback=true`、`ttft` 占 0.35、`rel` 占 0.25）之间按相对比例受限分流，**严禁泄露到 `cache_rate` 或任何已关闭维度**。若 `latency` 关闭，则 `w_probe = 0` 且 `unusedLatW = 0`（亦不触发 `duration_ms` 兜底）。
2. **第 5 维缓存命中率锚定对数成本核（v2）与首轮冷启阻尼**：
   - 跨平台统一总输入 $T_i = \text{input}_i + \text{cache\_creation}_i + \text{cache\_read}_i$，协议资格谓词 $E_i: T_i \ge 1024 \lor \text{cache\_read}_i > 0 \lor \text{cache\_creation}_i > 0$；多窗融合采用 `cacheDampK = max(dampK, 6.0)` 保护 Turn-1 冷启动，使用锚定对数成本核 `engCacheRateScore(r; good_pct=90, warn_pct=80)`（$u(r)=-\ln(1-0.9r)/\ln 10$，锚点 `good=88, warn=60, 0=0, 100=100`）映射到 `[0, 100]`；未达 `min_requests=8` 或 `min_input_tokens=16384` 时该维退出而不扣分。
3. **维度对齐样本量与纯探针新鲜度耦合置信度（`probe_bayes_k = 0.25`）**：
   - 含在线维度参与评分时，有效样本量按实际启用维度对齐（如纯 `ttft` 仅计流式样本；**启用 `cache_rate` 时 `nOnline` 纳入嵌套衰减的有效缓存样本 `nEffCache`**），使用常规 $k = \text{bayes\_k} = 8.0$。
   - 仅由探针测速（`probe`）贡献观测分且无在线维度参与时（**`pureProbeMode` 强制要求 `!dims.CacheRate`**），启用纯探针新鲜度耦合置信度 $c_{\text{probe}} = f_{\text{fresh}}(\Delta t) / (f_{\text{fresh}}(\Delta t) + 0.25)$（刚测完 $c=0.80$、6h $c=0.667$、24h $c=0.20$）。
4. **`missing_active_data_policy = "hold_priority"` 缺信号保原优先级策略**：
   - 当账号在所有已启用维度上均无观测数据时：默认 `"hold_priority"` 保持 `projected_priority = current_priority`（`hysteresis_status = "hold_no_active_data"`, `missing_data_hold = true`）；设为 `"fallback_prior"` 时按 $S_{\text{prior}} = 72.0$ 映射至曲线位置（`P=239`）。
5. **物理安全硬护栏常驻 + `scoring_profile_hash` EMA 自动重置**：
   - 无论 5 维如何组合，`status ∈ {"error","disabled"}`（封顶 `0`）、401/403 鉴权失效（封顶 `15`）、实时限流/过载/暂不可调惩罚（封顶扣 `35`）均常驻生效且优先于 `hold_priority`。
   - `ScoringProfileHash()` 在 `cache_rate=false` 时保持既有 4 维指纹字节级一致（零误重置 EMA）；当 `cache_rate=true` 时额外编入 `w_cache`、`scoring.cache_rate` 阈值与核版本标记 `|cache_v=2`，确保开关切换、核升级或调参平滑重置 EMA 基线（`ema_reset_reason = "profile_changed"`, `score_drop_from_prev = 0`, `LastHeadTierIndex = -1`），彻底杜绝误触发 `emergency_bypass`。
6. **与每日质量总结（`daily.go`）严格解耦**：
   - `BuildDailyReport` 无条件使用全维度基线与强制含 Failover 切流口径，C0–C5 充值决策树完全不变，并在 `DailyReport` 顶层输出 **`scoring_scope: "full_daily_baseline"`**；缓存命中率与 Token 聚合量仅作为只读信息透传至 `pool_summary`、`period_summary`、`periods`、`hourly` 与 `totals`（对 `eligible >= 10 && input >= 50k && rate < 20%` 附加提示性归因文案）。

#### `1 ~ 1000` 关键分值对照表与 5 档分布区间（均衡默认曲线）

默认参数：`priority_min=1`, `priority_max=1000`, `head_score_threshold=80`, `head_priority_ceil=20`, `head_exponent=1.6`, `tail_steepness=2.4`, `head_tiers=[>=92→1, >=85→6, >=80→15]`, `min_priority_delta=5`, `max_step_up=150`, `demoted_priority_threshold=500`, `probe_priority=180`。

| 动态分 $S$ | 100 | 90 | 80 | 70 | 50 | 30 | 0 |
| :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **平顶分档 $P_{\text{tiered}}$** | **`1`** | **`6`** | **`15`** | **`289`** | **`683`** | **`907`** | **`1000`** |
| **连续曲线 $P_{\text{cont}}$** | `1` | `7` | `20` | `289` | `683` | `907` | `1000` |

- **标准 5 档分布区间**（`/scoring/preview-curve` `distribution`）：**`1-20`**、**`21-200`**、**`201-500`**、**`501-800`**、**`801-1000`**。

---

### 1.4 `AccountQualityMetric`、`BatchThresholds` 与 `ScoreBreakdown` 向后兼容扩展

在 `internal/telemetry/types.go` 中以向后兼容方式追加缓存命中率与动态评分字段（全部既有字段的名称、类型、计算口径保持 100% 不变）：

```go
type BatchThresholds struct {
    MinSampleCount              int     `json:"min_sample_count"`
    AuthErrorImmediateUnhealthy bool    `json:"auth_error_immediate_unhealthy"`
    TTFTP95GoodMs               int     `json:"ttft_p95_good_ms"`
    TTFTP95WarnMs               int     `json:"ttft_p95_warn_ms"`
    ErrorRateGoodPct            float64 `json:"error_rate_good_pct"`
    ErrorRateWarnPct            float64 `json:"error_rate_warn_pct"`
    // NEW (v1.4): 缓存命中率展示/评分阈值透传
    CacheRateGoodPct            float64 `json:"cache_rate_good_pct"`
    CacheRateWarnPct            float64 `json:"cache_rate_warn_pct"`
    CacheRateMinInputTokens     int64   `json:"cache_rate_min_input_tokens"`
    CacheRateMinRequests        int64   `json:"cache_rate_min_requests"`
}

type ScoreBreakdownLite struct {
    Reliability        float64  `json:"reliability"`                  // 0..100
    TTFT               float64  `json:"ttft"`                         // 0..100
    Latency            float64  `json:"latency"`                      // 0..100
    Stability          float64  `json:"stability"`                    // 0..100
    CacheRate          float64  `json:"cache_rate"`                   // 0..100 (第 5 维缓存命中率子分)
    RawScore           float64  `json:"raw_score"`                    // 0..100 pre-EMA
    EMAScore           float64  `json:"ema_score"`                    // 0..100 post-EMA
    Confidence         float64  `json:"confidence"`                   // 0..1
    Penalty            float64  `json:"penalty"`                      // >= 0 (hard runtime penalties)
    ActiveDimensions   []string `json:"active_dimensions,omitempty"`
    DisabledDimensions []string `json:"disabled_dimensions,omitempty"`
}

// Appended to existing AccountQualityMetric struct:
type AccountQualityMetric struct {
    // ... all 35 existing fields unchanged ...

    // NEW (v1.4): 只读跨平台缓存命中率与 Token 聚合字段 (usage_logs 单次扫描透传)
    CacheInputTokens         int64    `json:"cache_input_tokens"`                     // sum(input_tokens) 未缓存输入
    CacheCreationTokens      int64    `json:"cache_creation_tokens"`                  // sum(cache_creation_tokens)
    CacheReadTokens          int64    `json:"cache_read_tokens"`                      // sum(cache_read_tokens)
    CacheTotalInputTokens    int64    `json:"cache_total_input_tokens"`               // sum(input + creation + read)
    CacheHitRatePct          *float64 `json:"cache_hit_rate_pct"`                     // 100 * read / total (total==0 时为 null)
    CacheEligibleRequests    int64    `json:"cache_eligible_requests"`                // count(E_i)
    CacheEligibleInputTokens int64    `json:"cache_eligible_input_tokens"`            // sum(T_i where E_i)
    CacheEligibleHitRatePct  *float64 `json:"cache_eligible_hit_rate_pct"`            // 100 * sum(read where E_i) / sum(T_i where E_i)

    // Dynamic scoring fields (omitempty when scoring disabled):
    CurrentPriority   *int                `json:"current_priority,omitempty"`
    DynamicScore      *float64            `json:"dynamic_score,omitempty"`
    ProjectedPriority *int                `json:"projected_priority,omitempty"`
    PriorityDelta     *int                `json:"priority_delta,omitempty"`     // projected - current (<0=promote, >0=demote)
    LatencyMsLatest   *int64              `json:"latency_ms_latest,omitempty"`
    LatencyMsAgeSec   *int64              `json:"latency_ms_age_sec,omitempty"`
    LatencySource     string              `json:"latency_source,omitempty"`     // "scheduled_test" | "manual_sample" | "ttft_proxy" | "none"
    ProbeRecommended  bool                `json:"probe_recommended,omitempty"`
    ScoreBreakdown    *ScoreBreakdownLite `json:"score_breakdown,omitempty"`
}
```

**优先级方向约定（全链路统一）**：
- Sub2API 中 `accounts.priority` 为 **数值越小优先级越高**，标准有效区间为 **`1 ~ 1000`**（`1` 最高、`1000` 最低，严禁硬编码 `100` 上限）。
- 统一约定 `priority_delta = projected_priority - current_priority`：
  - `priority_delta < 0`：提权（优先级升高，如 `200 -> 50`，`delta = -150`）
  - `priority_delta > 0`：降权（优先级降低，如 `20 -> 683`，`delta = +663`）
  - `priority_delta == 0`：保持不变（含 `hold_no_active_data` / `deadband` / `pinned`）

**性能隔离**：
- `telemetry.Service.computeBatchMetrics` 在同一 `errgroup` 中并发调用 `s.scoreEnricher.EnrichBatch(gctx, accountIDs, now)`。
- `scoring.Service` 内部维护 10s TTL 内存快照 + `singleflight.Group`，确保 `/admin/accounts` 轮询 `/metrics/batch` 时几乎零额外数据库压力。

---

## 2. 只读 PostgreSQL 特征查询契约（`repo_ext.go`）

> **硬性红线**：所有查询均复用 `telemetry.NewReadOnlyPool` 创建的 `*pgxpool.Pool`，连接级 RuntimeParams 强制 `default_transaction_read_only=on` 且 `statement_timeout=3000`（3000ms）。严禁任何 `INSERT`/`UPDATE`/`DELETE`/`DDL`。

### 2.1 `internal/telemetry/repo.go` 最小扩展

仅做 3 处非破坏性改动：
1. `AccountRuntimeRow` 增加 `Priority int` 字段，`QueryAccountsRuntime` 的 `SELECT` 列表追加 `COALESCE(priority, 50) AS priority`。
2. `AccountMeta` 增加 `Priority int` (`json:"priority,omitempty"`) 字段，`toAccountMeta` 透传 `acc.Priority`。
3. 导出 `func (r *PostgresRepo) Pool() *pgxpool.Pool` 与 `const ClassifiedEventsCTE = classifiedEventsCTE`，供 `internal/scoring/repo_ext.go` 零重复复用连接池与 MECE 6 桶 + 多跳 Failover SQL CTE。

### 2.2 `internal/scoring/repo_ext.go` 接口与数据结构

```go
type FeatureRepository interface {
    telemetry.Repository

    QueryAllActiveAccounts(ctx context.Context) ([]telemetry.AccountRuntimeRow, error)
    QueryScheduledTestLatencyBatch(
        ctx context.Context,
        accountIDs []int64,
        windowSince time.Time,
        latestLookback time.Time,
    ) (map[int64]ScheduledTestAggRow, error)
    QueryUsageMultiWindowBatch(
        ctx context.Context,
        accountIDs []int64,
        longStart, medStart, shortStart, end time.Time,
    ) (map[int64]MultiWindowUsageRow, error)
    QueryErrorsMultiWindowBatch(
        ctx context.Context,
        accountIDs []int64,
        longStart, medStart, shortStart, end time.Time,
        includeRecovered bool,
    ) (map[int64]MultiWindowErrorRow, error)
    QueryHourlyUsageBatch(
        ctx context.Context,
        accountIDs []int64,
        dayStart, dayEnd time.Time,
    ) (map[int64][]HourlyUsageRow, error)
    QueryHourlyErrorsBatch(
        ctx context.Context,
        accountIDs []int64,
        dayStart, dayEnd time.Time,
        includeRecovered bool,
    ) (map[int64][]HourlyErrorRow, error)
}
```

### 2.3 SQL 设计与索引利用分析

#### Query 1：`QueryAllActiveAccounts`
- **用途**：全账号池动态评分（`/scoring/overview`）、优先级模拟与每日报告。
- **索引利用**：`accounts` 表体量小（通常数十至数千行），加 `LIMIT 2000` 防护上限。

```sql
SELECT
  id,
  name,
  platform,
  type,
  status,
  COALESCE(priority, 50) AS priority,
  schedulable,
  error_message,
  rate_limit_reset_at,
  overload_until,
  temp_unschedulable_until,
  temp_unschedulable_reason,
  last_used_at
FROM accounts
WHERE deleted_at IS NULL
ORDER BY COALESCE(priority, 50) ASC, id ASC
LIMIT 2000;
```

#### Query 2：`QueryScheduledTestLatencyBatch`
- **用途**：批量读取各账号最新定时测试结果 `latency_ms`、测试时间、状态，以及统计窗口内的成功率与延迟 Avg/P50/P95。
- **索引利用**：
  - `scheduled_test_plans p` 命中 `idx_stp_account_id (account_id)`
  - `scheduled_test_results r` 命中 `idx_str_plan_created (plan_id, created_at DESC)`
- **参数**：`$1 = accountIDs (BIGINT[])`, `$2 = windowSince (TIMESTAMPTZ, 如 now-24h)`, `$3 = latestLookback (TIMESTAMPTZ, 如 now-7d)`
- **零计划 / 零结果优雅处理**：无测试计划或无结果的账号不在返回 map 中（或 `LatestLatencyMs == nil`），由调用方自然回落至 `latency-samples.json` 或 `TTFT proxy` / 中性分，绝不报错。

```sql
WITH account_plans AS (
  SELECT
    p.id AS plan_id,
    p.account_id,
    p.enabled
  FROM scheduled_test_plans p
  WHERE p.account_id = ANY($1)
),
plan_summary AS (
  SELECT
    account_id,
    COUNT(*) AS plan_count,
    BOOL_OR(enabled) AS has_enabled_plan
  FROM account_plans
  GROUP BY account_id
),
latest_res AS (
  SELECT DISTINCT ON (ap.account_id)
    ap.account_id,
    r.latency_ms AS latest_latency_ms,
    r.status AS latest_status,
    COALESCE(r.error_message, '') AS latest_error_message,
    r.created_at AS latest_created_at
  FROM account_plans ap
  JOIN scheduled_test_results r ON r.plan_id = ap.plan_id
  WHERE r.created_at >= $3
  ORDER BY ap.account_id, r.created_at DESC
),
window_stats AS (
  SELECT
    ap.account_id,
    COUNT(*) AS window_total_count,
    COUNT(*) FILTER (WHERE r.status = 'success') AS window_success_count,
    COUNT(*) FILTER (WHERE r.status <> 'success') AS window_fail_count,
    ROUND((AVG(r.latency_ms) FILTER (WHERE r.status = 'success' AND r.latency_ms IS NOT NULL AND r.latency_ms > 0))::numeric)::BIGINT AS avg_latency_ms,
    ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY r.latency_ms) FILTER (WHERE r.status = 'success' AND r.latency_ms IS NOT NULL AND r.latency_ms > 0))::numeric)::BIGINT AS p50_latency_ms,
    ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY r.latency_ms) FILTER (WHERE r.status = 'success' AND r.latency_ms IS NOT NULL AND r.latency_ms > 0))::numeric)::BIGINT AS p95_latency_ms
  FROM account_plans ap
  JOIN scheduled_test_results r ON r.plan_id = ap.plan_id
  WHERE r.created_at >= $2
  GROUP BY ap.account_id
)
SELECT
  ps.account_id,
  ps.plan_count,
  ps.has_enabled_plan,
  lr.latest_latency_ms,
  COALESCE(lr.latest_status, ''),
  COALESCE(lr.latest_error_message, ''),
  lr.latest_created_at,
  COALESCE(ws.window_total_count, 0),
  COALESCE(ws.window_success_count, 0),
  COALESCE(ws.window_fail_count, 0),
  ws.avg_latency_ms,
  ws.p50_latency_ms,
  ws.p95_latency_ms
FROM plan_summary ps
LEFT JOIN latest_res lr ON lr.account_id = ps.account_id
LEFT JOIN window_stats ws ON ws.account_id = ps.account_id;
```

#### Query 3：`QueryUsageMultiWindowBatch`（单次扫描三窗口聚合，含跨平台缓存 Token 与资格统计）
- **用途**：单次索引扫描计算短（15m）、中（1h）、长（6h/24h）三个窗口的成功请求数、TTFT 样本数/Avg/P50/P95、Duration P50/P95 以及**跨平台缓存 Token 与可缓存资格统计（零额外索引扫描）**。
- **跨平台可加口径与资格谓词**（`input_tokens`、`cache_creation_tokens`、`cache_read_tokens` 均为 `INTEGER NOT NULL DEFAULT 0`，全平台 `openai`/`anthropic`/`grok`/`gemini` 中 `input_tokens` 均为未缓存输入）：
  - 单请求总输入：$T_i = \texttt{input\_tokens} + \texttt{cache\_creation\_tokens} + \texttt{cache\_read\_tokens}$
  - 协议资格谓词 $E_i$：`(input_tokens + cache_creation_tokens + cache_read_tokens) >= 1024 OR cache_read_tokens > 0 OR cache_creation_tokens > 0`
  - 同一扫描内对 short / medium / long 三个窗口分别 `SUM(...) FILTER (WHERE ...)` 产出 `cache_input_tokens`、`cache_creation_tokens`、`cache_read_tokens`、`cache_eligible_requests`、`cache_eligible_input_tokens`、`cache_eligible_read_tokens`（`telemetry` 层的批量查询、详情时序与模型下钻 SQL 同样在既有 `usage_logs` 扫描内原位叠加上述聚合列，零额外扫描）。
- **索引利用**：严格命中 `usage_logs (account_id, created_at)` 复合索引。
- **参数**：`$1 = accountIDs`, `$2 = longStart`, `$3 = end`, `$4 = medStart`, `$5 = shortStart`。

```sql
SELECT
  account_id,
  -- Short window (e.g. 15m)
  COUNT(*) FILTER (WHERE created_at >= $5) AS short_success_count,
  COUNT(*) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms > 0) AS short_ttft_samples,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS short_ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $5 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS short_ttft_p95_ms,
  -- Medium window (e.g. 1h)
  COUNT(*) FILTER (WHERE created_at >= $4) AS med_success_count,
  COUNT(*) FILTER (WHERE created_at >= $4 AND first_token_ms IS NOT NULL AND first_token_ms > 0) AS med_ttft_samples,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $4 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS med_ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE created_at >= $4 AND first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS med_ttft_p95_ms,
  -- Long window (e.g. 24h)
  COUNT(*) AS long_success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS long_ttft_samples,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS long_ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS long_ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS long_ttft_p95_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS long_duration_p95_ms
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id;
```

#### Query 4：`QueryErrorsMultiWindowBatch`（复用 `telemetry.ClassifiedEventsCTE` 单次三窗口 MECE 聚合）
- **参数**：`$1 = accountIDs`, `$2 = longStart`, `$3 = end`, `$4 = includeRecovered`, `$5 = medStart`, `$6 = shortStart`。

```sql
-- Prefixed with telemetry.ClassifiedEventsCTE
SELECT
  account_id,
  COUNT(*) FILTER (WHERE created_at >= $6) AS short_error_count,
  COUNT(*) FILTER (WHERE created_at >= $6 AND err_category = 'auth') AS short_auth_count,
  COUNT(*) FILTER (WHERE created_at >= $6 AND err_category = '429') AS short_429_count,
  COUNT(*) FILTER (WHERE created_at >= $6 AND err_category IN ('5xx', 'timeout')) AS short_severe_count,
  COUNT(*) FILTER (WHERE created_at >= $5) AS med_error_count,
  COUNT(*) FILTER (WHERE created_at >= $5 AND err_category = 'auth') AS med_auth_count,
  COUNT(*) FILTER (WHERE created_at >= $5 AND err_category = '429') AS med_429_count,
  COUNT(*) FILTER (WHERE created_at >= $5 AND err_category IN ('5xx', 'timeout')) AS med_severe_count,
  COUNT(*) AS long_error_count,
  COUNT(*) FILTER (WHERE err_category = 'auth') AS long_auth_count,
  COUNT(*) FILTER (WHERE err_category = '429') AS long_429_count,
  COUNT(*) FILTER (WHERE err_category = '5xx') AS long_5xx_count,
  COUNT(*) FILTER (WHERE err_category = 'timeout') AS long_timeout_count,
  COUNT(*) FILTER (WHERE err_category = '4xx') AS long_4xx_count,
  COUNT(*) FILTER (WHERE err_category = 'other') AS long_other_count
FROM classified
GROUP BY account_id;
```

#### Query 5 & 6：`QueryHourlyUsageBatch` 与 `QueryHourlyErrorsBatch`（全天 24 小时单趟提取）
- **时区处理策略**：由 Go 侧通过 `time.LoadLocation(tz)`（默认 `Asia/Shanghai`）计算目标自然日的精确 UTC 起止时间 `dayStart`、`dayEnd`，SQL 条件保持纯 UTC 范围 `created_at >= $2 AND created_at < $3`（完全 sargable，直走索引），分桶采用 `FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT AS hour_idx`（Go 侧约束 `0 <= hour_idx < 24`）。
- **单趟使用量 24 小时 SQL (`QueryHourlyUsageBatch`)**：

```sql
SELECT
  account_id,
  FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT AS hour_idx,
  COUNT(*) AS success_count,
  COUNT(*) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0) AS ttft_sample_count,
  ROUND((AVG(first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_avg_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY first_token_ms) FILTER (WHERE first_token_ms IS NOT NULL AND first_token_ms > 0))::numeric)::INT AS ttft_p95_ms,
  ROUND((percentile_cont(0.50) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p50_ms,
  ROUND((percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_ms) FILTER (WHERE duration_ms IS NOT NULL AND duration_ms > 0))::numeric)::INT AS duration_p95_ms,
  -- Read-only cross-platform cache telemetry (zero extra index scans)
  COALESCE(SUM(input_tokens), 0)::BIGINT AS cache_input_tokens,
  COALESCE(SUM(cache_creation_tokens), 0)::BIGINT AS cache_creation_tokens,
  COALESCE(SUM(cache_read_tokens), 0)::BIGINT AS cache_read_tokens,
  COUNT(*) FILTER (WHERE (input_tokens + cache_creation_tokens + cache_read_tokens) >= 1024 OR cache_read_tokens > 0 OR cache_creation_tokens > 0) AS cache_eligible_requests,
  COALESCE(SUM(input_tokens + cache_creation_tokens + cache_read_tokens) FILTER (WHERE (input_tokens + cache_creation_tokens + cache_read_tokens) >= 1024 OR cache_read_tokens > 0 OR cache_creation_tokens > 0), 0)::BIGINT AS cache_eligible_input_tokens,
  COALESCE(SUM(cache_read_tokens) FILTER (WHERE (input_tokens + cache_creation_tokens + cache_read_tokens) >= 1024 OR cache_read_tokens > 0 OR cache_creation_tokens > 0), 0)::BIGINT AS cache_eligible_read_tokens
FROM usage_logs
WHERE account_id = ANY($1)
  AND created_at >= $2 AND created_at < $3
GROUP BY account_id, hour_idx
ORDER BY account_id ASC, hour_idx ASC;
```

- **单趟 MECE 错误 24 小时 SQL (`QueryHourlyErrorsBatch`)**：

```sql
-- Prefixed with telemetry.ClassifiedEventsCTE ($1=accountIDs, $2=dayStart, $3=dayEnd, $4=includeRecovered)
SELECT
  account_id,
  FLOOR(EXTRACT(EPOCH FROM (created_at - $2)) / 3600)::INT AS hour_idx,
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
GROUP BY account_id, hour_idx
ORDER BY account_id ASC, hour_idx ASC;
```

### 2.4 手动/外部延迟样本融合机制（`latency-samples.json`）

为解决部分账号尚未配置 Sub2API 定时测试计划、测试稀疏或运维需注入自定义探针结果的场景，提供本地只读融合通道：
- 写入入口：`POST /api/plugins/account-quality/latency-samples`（仅写入本地 `PLUGIN_DATA_DIR/latency-samples.json`，绝不写 Sub2API PG）。
- 内存融合优先级：
  1. 将 `scheduled_test_results`（PG 只读）与 `latency-samples.json`（本地）按 `account_id` 合并。
  2. **最新延迟选取**：比较两者的最新样本时间戳（`latest_created_at` vs `tested_at`），取较新者作为 `latency_ms_latest`，`latency_source` 对应标记为 `"scheduled_test"` 或 `"manual_sample"`。
  3. **窗口统计融合**：将统计窗口内（默认 24h）来自两边的成功样本合并计算加权/总体 `avg_latency_ms`、`p50_latency_ms`、`p95_latency_ms` 与测试通过率。
  4. **兜底退化**：当两者均无样本或超过 `max_age_sec`（默认 24h）时，若 `fallback_to_ttft_proxy=true` 且账号存在 `usage_logs` TTFT P50，则以 TTFT P50 折算（`latency_source="ttft_proxy"`）；否则使用 `neutral_score_when_none`（`latency_source="none"`），并始终标记 `probe_recommended=true`。

---

## 3. 隔离本地存储布局（`PLUGIN_DATA_DIR`）

所有新增插件状态严格限制在 `PLUGIN_DATA_DIR`（容器内默认 `/data`，属主 `pluginhost:10001`），与 Sub2API 数据卷零交集：

```text
${PLUGIN_DATA_DIR}/
├── plugin-state.json                       # [既有] 插件安装/启停注册表 (plugin.Manager)
├── plugins/                                # [既有] 已解包插件目录
│   └── account-quality/
├── configs/
│   └── account-quality.json                # [增量] AccountQualityConfig + 嵌套 scoring 配置块
├── latency-samples.json                    # [新增] 手动/外部探针延迟样本缓存（环状有界）
└── scoring/                                # [新增] 评分与调度隔离数据目录
    ├── state.json                          # [新增] 账号 EMA、滞回冷却、反饥饿与最后应用状态
    ├── priority-audit.jsonl                # [新增] 有界追加式优先级变更/预演审计日志
    └── daily/                              # [新增] 每日评估快照目录
        ├── 2026-11-23.json                 # 已固化历史快照（可 ?refresh=true 强制重算）
        └── 2026-11-24.json                 # 当日快照（受 today_cache_ttl_sec 控制）
```

### 3.1 原子写入与并发安全规范

- 所有 JSON 覆写文件（`state.json`、`daily/YYYY-MM-DD.json`、`latency-samples.json`）均采用 **Mutex + Tempfile + Rename** 协议：
  1. `os.MkdirAll(filepath.Dir(target), 0o755)`
  2. 写入同目录临时文件 `fmt.Sprintf("%s.tmp.%d", target, time.Now().UnixNano())`（权限 `0o644`）
  3. `os.Rename(tmp, target)` 原子提交，失败则 `os.Remove(tmp)`
- 日期文件名强校验：`^\d{4}-\d{2}-\d{2}$`，杜绝路径穿越风险。

### 3.2 各数据文件 Schema 与容量上限

#### (1) `scoring/state.json`
```json
{
  "schema_version": 1,
  "updated_at": "2026-11-24T18:30:00Z",
  "accounts": {
    "101": {
      "account_id": 101,
      "ema_score": 88.60,
      "has_ema": true,
      "last_raw_score": 90.20,
      "last_evaluated_at": "2026-11-24T18:30:00Z",
      "last_projected_priority": 6,
      "last_applied_priority": 50,
      "last_priority_change_at": "2026-11-24T18:10:00Z",
      "last_head_tier_index": 1,
      "scoring_profile_hash": "d4e8a19f02b7",
      "demoted_since": null,
      "probe_triggered_at": null,
      "last_probe_recommended": null,
      "last_seen_active_at": "2026-11-24T18:30:00Z"
    }
  }
}
```
- **口径指纹防误熔断**：新增 `scoring_profile_hash` 字段持久化上次评估的维度开关与权重组合指纹；当配置变更导致指纹不一致时，自动重置该账号的 EMA 历史基线（`ema_reset_reason = "profile_changed"`）并置 `last_head_tier_index = -1`，避免跨维度分值跳变误触发 `emergency_bypass`。
- **清理策略**：当全池评估发现某 `account_id` 连续 30 天不在 `QueryAllActiveAccounts` 返回集中时，自动惰性裁剪，单账号约 300B（1,000 账号约 300KB）。

#### (2) `scoring/daily/YYYY-MM-DD.json`
- 存储完整 `DailyReport` JSON（见第 5 节 `GET /daily` 返回结构），顶层恒定标注 `"scoring_scope": "full_daily_baseline"`（与实时 `scoring.dimensions` 严格解耦）。
- **时区缓存策略**：
  - 默认时区（`Asia/Shanghai`）直接落盘 `scoring/daily/YYYY-MM-DD.json`；若请求非默认时区且与缓存内 `timezone` 字段不一致，则实时重算（不污染默认时区快照文件，或按 `YYYY-MM-DD.<sanitized-tz>.json` 隔离存储）。
  - 历史日期在次日 `00:05`（目标时区）之后生成时标记 `is_finalized: true`，后续默认直读缓存；当日日期在 `today_cache_ttl_sec`（默认 300s）内命中缓存；传入 `refresh=true` 强制重新聚合覆写。
- **保留策略**：每次写入后按 `daily.retention_days`（默认 90 天）清理过期 JSON 文件。

#### (3) `scoring/priority-audit.jsonl`
- 每行一条紧凑 JSON `PriorityAuditRecord`（含 `run_id`, `executed_at`, `trigger`, `dry_run`, `actor_auth_type`, `reason`, `scoring_profile_hash`, `enabled_dimensions`, `summary`, `changes`），确保每笔优先级变更均可精确追溯当时的维度组合与权重口径。
- **容量上限**：`store.AppendAudit` 在写入前检查行数/大小；当文件超过 **5,000 行或 5 MB** 时，持锁原子截断保留最新 **2,500 行**，保证磁盘占用有严格上界。

#### (4) `latency-samples.json`
```json
{
  "schema_version": 1,
  "updated_at": "2026-11-24T18:25:00Z",
  "samples_by_account": {
    "101": [
      {
        "latency_ms": 620,
        "status": "success",
        "model": "claude-sonnet-4-5",
        "source": "manual_probe",
        "error_message": "",
        "tested_at": "2026-11-24T18:24:50Z"
      }
    ]
  }
}
```
- **容量上限**：单账号最多保留最新 **100 条** 样本，且写入时自动淘汰超过 **7 天** 的样本。

---

## 4. 安全优先级同步至 Sub2API（零写库、零改源码）

### 4.1 默认安全模式（Dry-Run First）

1. **配置默认**：`scoring.scheduling.mode` 默认为 `"dry_run"`。
   - 系统持续计算并展示每个账号的 `current_priority -> projected_priority`、`priority_delta`、滞回状态与曲线模拟，但 **绝不自动修改 Sub2API**。
2. **手动接口默认**：`POST /api/plugins/account-quality/scheduling/apply` 请求体中 `dry_run` 类型为 `*bool`；若调用方未显式传入 `dry_run: false`，后端默认按 `dry_run = true` 执行预演并返回完整变更明细。
3. **自动同步双闸门（Opt-In）**：仅当以下 **两个条件同时满足** 时，后台 `Scheduler` 才会执行真实 `PUT` 同步：
   - 配置中 `scoring.enabled == true` 且 `scoring.scheduling.mode == "auto"`；
   - 宿主环境变量 `SUB2API_ADMIN_API_KEY` 非空。
   - 若仅开启 `mode == "auto"` 而未配置 `SUB2API_ADMIN_API_KEY`，`Scheduler` 自动降级为仅记录 dry-run 警告，并在 `/scoring/overview` 中返回 `auto_apply_ready: false`。

### 4.2 Sub2API 官方 Admin API 调用规范

- **目标端点**：`PUT {SUB2API_UPSTREAM_URL}/api/v1/admin/accounts/{id}`
- **请求体（最小局部更新，严禁覆盖其他字段）**：
  ```json
  {"priority": 25}
  ```
- **鉴权凭据来源（优先级从高到低）**：
  - **手动 Apply（`dry_run: false`）**：
    1. 优先透传当前已通过 `auth.Verifier` 校验的管理员请求头（`Authorization: Bearer <jwt>` 或 `x-api-key: <key>`），交互式 Web UI 点击「应用优先级」无需额外配置环境变量。
    2. 若请求来自 `X-Plugin-Ctl-Token`（CLI 运维），则回退使用 `SUB2API_ADMIN_API_KEY`（以 `x-api-key` 头发送）。
    3. 两者均缺失时直接返回 HTTP `412 Precondition Failed`（`reason: "ADMIN_CREDENTIAL_REQUIRED"`），不发起任何上游调用。
  - **后台 Auto-Apply**：仅使用 `SUB2API_ADMIN_API_KEY`（`x-api-key` 头）。
- **新增宿主机可选环境变量**（`internal/config/config.go` & `docker-compose.yml`）：
  - `SUB2API_ADMIN_API_KEY`（默认空字符串；严禁打印到日志，严禁回显到任何 API 响应）。
- **稳健性与限流控制**：
  - 单请求超时 `5s`，最大并发度 `4`（Semaphore 控制），防止大池子瞬时打满 Sub2API。
  - 若上游返回 `401`/`403`/`423`，立即中止本批次后续账号并标记失败原因；单个账号 `404`/`5xx` 记录该账号 `failed` 并继续处理其余账号。
  - 成功应用后立刻更新 `scoring/state.json` 的 `last_applied_priority`、`last_priority_change_at`，写入 `scoring/priority-audit.jsonl`，并失效 `telemetrySvc` 与 `scoringSvc` 缓存使页面立即可见新优先级。

### 4.3 调度安全护栏

| 护栏 | 机制与效果 |
| :--- | :--- |
| **账号固定保护（Pinned）** | `scoring.scheduling.pinned_account_ids` 中的账号在预演、手动应用与自动应用中一律跳过（`status: "skipped"`, `reason: "pinned"`）。 |
| **非活跃/不可调度保护** | `status == "disabled"` 或（`only_schedulable=true` 且 `schedulable == false`）的账号跳过修改。 |
| **物理安全硬护栏常驻** | 无论 `scoring.dimensions` 关闭哪些维度，`status=error/disabled`（封顶 `0`）、401/403 鉴权失效（封顶 `15`）、限流/过载/暂不可调锁扣分始终生效，优先级高于一切维度配置与 `hold_priority`。 |
| **缺启用维信号保持（Hold Priority）** | 当账号在所有已启用维度上均缺观测数据且未命中物理安全硬护栏时，默认 `missing_active_data_policy="hold_priority"` 保持 `current_priority` 不变（`hysteresis_status: "hold_no_active_data"`, `missing_data_hold: true`）。 |
| **切维度 EMA 重置防误熔断** | `scoring_profile_hash` 变更时重置 EMA 基线与 `score_drop_from_prev=0`（`ema_reset_reason: "profile_changed"`），防止维度切换触发 `emergency_bypass`。 |
| **滞回死区（Deadband）** | 仅当 `|target_priority - current_priority| >= min_priority_delta`（默认 `5`）且满足分值门槛时才产生有效变化。 |
| **冷却期（Cooldown）** | 同一账号两次优先级变更间隔不足 `cooldown_seconds`（默认 300s）时保持原优先级（`hysteresis_status: "cooldown"`）。 |
| **非对称步长限幅（Max Step Up）** | 降权不限幅（一步隔离）；升权恢复单周期最多提升 `max_step_up`（默认 `150`），防止恢复号瞬间承受洪峰。 |
| **紧急熔断旁路（Emergency Bypass）** | 当账号出现 `is_fatal == true`（`status == "error"` 或 401/403 鉴权失效）或同 `scoring_profile_hash` 下单周期跌分 $\ge 20$ 且 `emergency_bypass == true` 时，绕过冷却期直接降权至尾部/最高值 `priority_max`（`1000`）。 |
| **反饥饿探索（Anti-Starvation）** | 账号处于尾部低优区间（`current_priority >= demoted_priority_threshold`，默认 `500`）超过 `cooldown_minutes`（默认 `30m`）且无硬阻塞/近 `2h` 无 `auth` 错时，逐步回调至探针带 `probe_priority = 180` 承接溢出流量或标记 `probe_recommended = true`。 |
| **单次变更配额** | 单次自动应用最多变更 `max_changes_per_run`（默认 50）个账号，按 `|priority_delta|` 从大到小优先执行。 |

---

## 5. 完整 REST API 契约

所有端点均挂载于 `/api/plugins/account-quality/*`，统一经过 `verifier.RequireAdmin` 与 `pluginMgr.IsEnabled("account-quality")` 双重守卫，并遵循 `httpx.Envelope` 响应格式：

- 成功：`{"code": 0, "message": "success", "data": { ... }}`
- 失败：`{"code": <http_status>, "message": "<msg>", "reason": "<REASON_CODE>"}`

### 5.1 既有端点（100% 向后兼容）

| 方法与路径 | 增量变化 |
| :--- | :--- |
| `POST /api/plugins/account-quality/metrics/batch` | 原有响应结构不变；`thresholds` 新增 `cache_rate_good_pct`、`cache_rate_warn_pct`、`cache_rate_min_input_tokens`、`cache_rate_min_requests`；`items[id]` 新增 8 个只读 `cache_*` 字段（`cache_input_tokens` / `cache_creation_tokens` / `cache_read_tokens` / `cache_total_input_tokens` / `cache_hit_rate_pct` / `cache_eligible_requests` / `cache_eligible_input_tokens` / `cache_eligible_hit_rate_pct`）与动态评分可选字段（`score_breakdown.cache_rate` 同步透传第 5 维子分）。 |
| `GET /api/plugins/account-quality/accounts/{id}/detail` | `account_meta` 增加可选 `priority`；`summary` 同步附带 `cache_*` 与动态评分字段（含 `score_breakdown.cache_rate`）；`timeseries[*]` 与 `model_breakdown[*]` 均新增只读缓存指标（`cache_hit_rate_pct`、`cache_eligible_hit_rate_pct`、`cache_input_tokens`、`cache_creation_tokens`、`cache_read_tokens`、`cache_total_input_tokens`、`cache_eligible_requests`）。 |
| `GET /api/plugins/account-quality/config` | 响应追加 `"scoring": { ... }` 嵌套配置对象（含 `dimensions.cache_rate`、`weights.cache_rate`、`cache_rate: { good_pct, warn_pct, min_input_tokens, min_requests }`）。 |
| `PUT /api/plugins/account-quality/config` | 支持全量或局部更新 `scoring` 配置（含 `dimensions.cache_rate` 与 `cache_rate` 阈值），校验所有阈值/权重/曲线边界，保存后立即清除评分缓存。 |

### 5.2 新增端点一览

---

#### 1. `GET /api/plugins/account-quality/scoring/overview`
获取全池账号实时动态评分、子分拆解、延迟新鲜度、目标优先级映射、滞回状态、探测建议与当前曲线预览。

- **Query 参数**：
  - `platform`（可选，按平台过滤，如 `anthropic` / `openai` / `gemini`）
  - `status`（可选，按账号状态过滤，如 `active`）
  - `include_disabled`（可选 bool，默认 `false`）
  - `refresh`（可选 bool，默认 `false`，为 `true` 时绕过 10s 内存缓存强制重算）
- **响应 `data` 示例**（含 `1 ~ 1000` 曲线与维度组合可观测字段）：
```json
{
  "generated_at": "2026-11-24T18:30:00Z",
  "mode": "dry_run",
  "auto_apply_ready": false,
  "scoring_profile_hash": "d4e8a19f02b7",
  "enabled_dimensions": ["reliability", "ttft", "latency", "stability"],
  "missing_active_data_policy": "hold_priority",
  "data_completeness": {
    "ops_monitoring_enabled": true,
    "warning": ""
  },
  "summary": {
    "total_accounts": 24,
    "scored_accounts": 22,
    "avg_dynamic_score": 81.45,
    "pending_changes_count": 5,
    "promote_count": 2,
    "demote_count": 3,
    "stale_latency_count": 4,
    "probe_recommended_count": 4,
    "pinned_count": 1,
    "starvation_probe_count": 0
  },
  "curve_preview": [
    {"score": 0, "priority": 1000, "continuous_priority": 1000},
    {"score": 30, "priority": 907, "continuous_priority": 907},
    {"score": 50, "priority": 683, "continuous_priority": 683},
    {"score": 70, "priority": 289, "continuous_priority": 289},
    {"score": 80, "priority": 15, "continuous_priority": 20},
    {"score": 90, "priority": 6, "continuous_priority": 7},
    {"score": 100, "priority": 1, "continuous_priority": 1}
  ],
  "config_snapshot": { "...": "ScoringConfig" },
  "accounts": [
    {
      "account_id": 101,
      "name": "claude-prod-01",
      "platform": "anthropic",
      "type": "oauth",
      "status": "active",
      "schedulable": true,
      "current_priority": 200,
      "dynamic_score": 88.6,
      "raw_score": 90.2,
      "ema_score": 88.6,
      "confidence": "high",
      "scoring_profile_hash": "d4e8a19f02b7",
      "enabled_dimensions": ["reliability", "ttft", "latency", "stability"],
      "active_dimensions_used": ["reliability", "ttft", "latency", "stability"],
      "missing_active_dimensions": [],
      "missing_data_hold": false,
      "ema_reset_reason": "",
      "score_breakdown": {
        "reliability_score": 98.5,
        "reliability_available": true,
        "reliability_weight_eff": 0.45,
        "ttft_score": 84.0,
        "ttft_available": true,
        "ttft_weight_eff": 0.25,
        "probe_latency_score": 86.0,
        "probe_available": true,
        "probe_weight_eff": 0.145,
        "duration_score": 88.0,
        "duration_available": true,
        "duration_weight_eff": 0.005,
        "latency_combined_score": 86.1,
        "stability_score": 92.0,
        "stability_available": true,
        "stability_weight_eff": 0.15,
        "cache_rate_score": 89.2,
        "cache_rate_available": true,
        "cache_rate_enabled": false,
        "cache_rate_weight_eff": 0.0,
        "cache_eligible_hit_rate_pct": 71.2,
        "runtime_penalty": 0.0,
        "raw_score": 90.2,
        "ema_score": 88.6
      },
      "cache_hit_rate_pct": 68.4,
      "cache_eligible_hit_rate_pct": 71.2,
      "cache_read_tokens": 1240000,
      "cache_total_input_tokens": 1812000,
      "window_samples": {
        "short_requests": 42,
        "medium_requests": 180,
        "long_requests": 2150
      },
      "latency_ms_latest": 680,
      "latency_ms_avg": 740,
      "latency_ms_p50": 710,
      "latency_ms_p95": 1220,
      "latency_ms_age_sec": 420,
      "latency_source": "scheduled_test",
      "scheduled_test_pass_rate_pct": 100.0,
      "probe_recommended": false,
      "probe_reason": "",
      "target_priority_raw": 6,
      "projected_priority": 50,
      "priority_delta": -150,
      "priority_direction": "promote",
      "priority_action": "promote",
      "hysteresis_status": "pending_change",
      "cooldown_remaining_sec": 0,
      "pinned": false,
      "demoted_since": null,
      "last_applied_at": null,
      "last_applied_priority": null,
      "reasons": ["step_clamped_max_150"]
    }
  ]
}
```

---

#### 2. `POST /api/plugins/account-quality/scoring/preview-curve`
用于设置页实时调参可视化：输入候选曲线及可选草稿维度/权重/缓存命中率阈值参数（`dimensions`、`weights`、`cache_rate`、`allow_duration_fallback`、`missing_active_data_policy`），返回 0..100 映射曲线点及当前全池账号在 `1 ~ 1000` 标准 5 档区间的模拟优先级分布（纯只读，不落盘、不修改 `state.json`）。

- **请求 Body**：
```json
{
  "curve": {
    "type": "head_cluster_tail_spread",
    "priority_min": 1,
    "priority_max": 1000,
    "head_score_threshold": 80,
    "head_priority_ceil": 20,
    "head_exponent": 1.6,
    "tail_steepness": 2.4,
    "head_bucket_mode": "tiered",
    "head_tier_hysteresis": 1.5,
    "head_tiers": [
      {"min_score": 92, "priority": 1},
      {"min_score": 85, "priority": 6},
      {"min_score": 80, "priority": 15}
    ]
  },
  "dimensions": { "reliability": true, "ttft": true, "latency": true, "stability": true, "cache_rate": true },
  "weights": { "reliability": 0.45, "ttft": 0.25, "latency": 0.15, "stability": 0.15, "cache_rate": 0.15 },
  "cache_rate": { "good_pct": 90.0, "warn_pct": 80.0, "min_input_tokens": 16384, "min_requests": 8 },
  "step": 2,
  "include_accounts": true
}
```
  - 校验：`step` 允许 `1..10`（默认 `2`，返回 51 个点）；`curve`、`dimensions`、`weights` 与草稿 `cache_rate` 走与 `PUT /config` 相同的合法性校验（$1 \le P_{\min} < P_{\text{head}} < P_{\max} \le 1000$、$0 < \text{warn\_pct} < \text{good\_pct} < 100$、`enabledCount >= 1`、`enabledSum >= 0.01`），非法参数返回 `400 INVALID_ARGUMENT`。
- **响应 `data`**：
```json
{
  "curve": { "...": "validated PriorityCurveCfg" },
  "curve_points": [
    {"score": 0, "priority": 1000, "continuous_priority": 1000},
    {"score": 30, "priority": 907, "continuous_priority": 907},
    {"score": 50, "priority": 683, "continuous_priority": 683},
    {"score": 70, "priority": 289, "continuous_priority": 289},
    {"score": 80, "priority": 15, "continuous_priority": 20},
    {"score": 90, "priority": 6, "continuous_priority": 7},
    {"score": 100, "priority": 1, "continuous_priority": 1}
  ],
  "distribution": [
    {"range": "1-20", "min_priority": 1, "max_priority": 20, "current_count": 2, "simulated_count": 6},
    {"range": "21-200", "min_priority": 21, "max_priority": 200, "current_count": 5, "simulated_count": 7},
    {"range": "201-500", "min_priority": 201, "max_priority": 500, "current_count": 12, "simulated_count": 5},
    {"range": "501-800", "min_priority": 501, "max_priority": 800, "current_count": 3, "simulated_count": 4},
    {"range": "801-1000", "min_priority": 801, "max_priority": 1000, "current_count": 2, "simulated_count": 2}
  ],
  "impact_summary": {
    "total_accounts": 24,
    "would_change_count": 11,
    "promoted_count": 6,
    "demoted_count": 5,
    "pinned_skipped_count": 1,
    "avg_abs_delta": 142.5,
    "max_abs_delta": 380
  },
  "simulated_accounts": [
    {
      "account_id": 101,
      "name": "claude-prod-01",
      "platform": "anthropic",
      "dynamic_score": 88.6,
      "current_priority": 200,
      "simulated_priority": 6,
      "priority_delta": -194,
      "pinned": false
    }
  ]
}
```

---

#### 3. `POST /api/plugins/account-quality/scheduling/apply`
手动一键预演或应用投影优先级到 Sub2API（通过官方 `PUT /api/v1/admin/accounts/{id}`）。

- **请求 Body**：
```json
{
  "dry_run": true,
  "account_ids": [],
  "force_ignore_cooldown": false,
  "reason": "manual sync from admin UI"
}
```
  - `dry_run`：`*bool`，**省略时默认 `true`**（安全兜底）。
  - `account_ids`：可选子集（为空时作用于当前全池；最多 200 个）。
  - `force_ignore_cooldown`：可选 bool（默认 `false`），仅手动模式允许绕过冷却期，**永不绕过 `pinned_account_ids`**。
- **响应 `data`**（同时写入 `scoring/priority-audit.jsonl`）：
```json
{
  "run_id": "apply-20261124T183500Z-a1b2c3",
  "executed_at": "2026-11-24T18:35:00Z",
  "trigger": "manual",
  "dry_run": false,
  "reason": "manual sync from admin UI",
  "scoring_profile_hash": "d4e8a19f02b7",
  "enabled_dimensions": ["reliability", "ttft", "latency", "stability"],
  "summary": {
    "total_evaluated": 24,
    "eligible": 5,
    "applied": 4,
    "dry_run_planned": 0,
    "skipped": 19,
    "failed": 1
  },
  "changes": [
    {
      "account_id": 101,
      "account_name": "claude-prod-01",
      "old_priority": 200,
      "new_priority": 50,
      "priority_delta": -150,
      "dynamic_score": 88.6,
      "status": "applied",
      "reason": "score_promoted",
      "http_status": 200
    },
    {
      "account_id": 105,
      "account_name": "pinned-vip",
      "old_priority": 10,
      "new_priority": 10,
      "priority_delta": 0,
      "dynamic_score": 71.2,
      "status": "skipped",
      "reason": "pinned",
      "http_status": 0
    }
  ]
}
```
- **错误码**：
  - `400 INVALID_JSON` / `400 INVALID_ARGUMENT`
  - `412 ADMIN_CREDENTIAL_REQUIRED`（`dry_run: false` 但无可用 Bearer/API-Key 凭据）
  - `502 UPSTREAM_AUTH_FAILED`（Sub2API 返回 `401`/`403`）

---

#### 4. `GET /api/plugins/account-quality/daily?date=YYYY-MM-DD&tz=Asia/Shanghai&refresh=false`
结构化每日账号质量评估报告、充值分级建议、分时段稳定性与异常归因。**本接口与实时 `scoring.dimensions` 严格解耦**，始终以全维度基线运行并在顶层返回 `"scoring_scope": "full_daily_baseline"`。

- **Query 参数**：
  - `date`：可选 `YYYY-MM-DD`，默认目标时区的今天；禁止未来日期超过今天 +1 天，格式不合法返回 `400 INVALID_ARGUMENT`。
  - `tz`：可选 IANA 时区字符串，默认配置 `scoring.daily.default_timezone`（`Asia/Shanghai`）；非法时区返回 `400 INVALID_ARGUMENT`。
  - `refresh`：可选 bool，默认 `false`。
- **响应 `data`**：
```json
{
  "schema_version": 1,
  "scoring_scope": "full_daily_baseline",
  "date": "2026-11-24",
  "timezone": "Asia/Shanghai",
  "day_start_utc": "2026-11-23T16:00:00Z",
  "day_end_utc": "2026-11-24T16:00:00Z",
  "generated_at": "2026-11-24T18:40:00Z",
  "is_partial_day": false,
  "is_finalized": false,
  "cache_hit": false,
  "data_completeness": {
    "ops_monitoring_enabled": true,
    "warning": ""
  },
  "pool_summary": {
    "total_accounts": 24,
    "active_accounts_with_traffic": 19,
    "total_requests": 48210,
    "total_success": 47120,
    "total_errors": 1090,
    "overall_success_rate_pct": 97.74,
    "avg_daily_score": 82.6,
    "cache_hit_rate_pct": 66.8,
    "cache_read_tokens": 98200000,
    "cache_total_input_tokens": 147000000,
    "tier_counts": {"T1": 6, "T2": 8, "T3": 3, "T4": 2, "NA": 5}
  },
  "period_summary": [
    {"period": "night_00_06", "label": "凌晨 (00-06)", "total_requests": 6200, "error_rate_pct": 1.12, "ttft_p95_ms": 1150, "cache_hit_rate_pct": 61.5},
    {"period": "morning_06_12", "label": "上午 (06-12)", "total_requests": 14100, "error_rate_pct": 1.85, "ttft_p95_ms": 1620, "cache_hit_rate_pct": 67.2},
    {"period": "afternoon_12_18", "label": "下午 (12-18)", "total_requests": 16800, "error_rate_pct": 2.41, "ttft_p95_ms": 1980, "cache_hit_rate_pct": 69.1},
    {"period": "evening_18_24", "label": "晚高峰 (18-24)", "total_requests": 11110, "error_rate_pct": 3.15, "ttft_p95_ms": 2340, "cache_hit_rate_pct": 65.4}
  ],
  "accounts": [
    {
      "account_id": 101,
      "name": "claude-prod-01",
      "platform": "anthropic",
      "type": "oauth",
      "status": "active",
      "current_priority": 35,
      "daily_score": 91.4,
      "daily_grade": "S",
      "recharge_recommendation": {
        "tier": "T1",
        "action": "prioritize_recharge",
        "confidence": "high",
        "reasons": ["high_daily_score_91.4", "low_error_rate_0.82pct", "stable_across_18_active_hours"]
      },
      "totals": {
        "total_requests": 3420,
        "success_count": 3392,
        "error_count": 28,
        "error_rate_pct": 0.82,
        "success_rate_pct": 99.18,
        "ttft_p50_ms": 620,
        "ttft_p95_ms": 1450,
        "duration_p95_ms": 18200,
        "latency_ms_avg": 710,
        "latency_ms_p95": 1180,
        "scheduled_test_pass_rate_pct": 100.0,
        "cache_input_tokens": 1850000,
        "cache_creation_tokens": 720000,
        "cache_read_tokens": 6430000,
        "cache_total_input_tokens": 9000000,
        "cache_hit_rate_pct": 71.44,
        "cache_eligible_requests": 3180,
        "cache_eligible_input_tokens": 8850000,
        "cache_eligible_hit_rate_pct": 72.66
      },
      "stability": {
        "active_hours": 18,
        "healthy_hours": 17,
        "degraded_hours": 1,
        "unhealthy_hours": 0,
        "hourly_success_stddev": 0.94,
        "worst_hour": 21,
        "worst_hour_error_rate_pct": 3.10,
        "stability_score": 93.2
      },
      "periods": [
        {"period": "night_00_06", "requests": 420, "error_rate_pct": 0.48, "ttft_p95_ms": 980, "cache_hit_rate_pct": 68.0},
        {"period": "morning_06_12", "requests": 980, "error_rate_pct": 0.61, "ttft_p95_ms": 1240, "cache_hit_rate_pct": 71.2},
        {"period": "afternoon_12_18", "requests": 1120, "error_rate_pct": 0.89, "ttft_p95_ms": 1510, "cache_hit_rate_pct": 73.1},
        {"period": "evening_18_24", "requests": 900, "error_rate_pct": 1.11, "ttft_p95_ms": 1680, "cache_hit_rate_pct": 70.9}
      ],
      "hourly": [
        {"hour": 0, "requests": 72, "success": 72, "errors": 0, "error_rate_pct": 0.0, "ttft_p95_ms": 920, "cache_hit_rate_pct": 67.5, "cache_read_tokens": 142000, "cache_total_input_tokens": 210370, "top_error_category": ""}
      ],
      "anomaly_attribution": {
        "primary_category": "429",
        "error_429_count": 18,
        "error_auth_count": 0,
        "error_5xx_count": 6,
        "error_timeout_count": 4,
        "error_other_4xx_count": 0,
        "error_other_count": 0,
        "burst_hours": [21],
        "summary": "21:00-22:00 出现轻微 429 限流（18 次），整体表现优秀"
      }
    }
  ]
}
```
> **说明**：`daily.go` 的 C0–C5 充值决策树完全不变；`DailyAccountTotals` 透传 `cache_eligible_hit_rate_pct`；当某账号满足 `cache_eligible_requests >= 10 && cache_eligible_input_tokens >= 50000` 时，按 `cache_eligible_hit_rate_pct`（缺失回退 `cache_hit_rate_pct`）在归因信息中附加固定两档只读提示（`< 50%` 严重偏低 / `[50%, 75%)` 偏低观察），绝不改写其日级得分或充值档位。

---

#### 5. `GET /api/plugins/account-quality/daily/dates`
列出本地 `PLUGIN_DATA_DIR/scoring/daily/` 已缓存的每日评估快照日期索引（按日期倒序）。

- **响应 `data`**：
```json
{
  "dates": [
    {
      "date": "2026-11-24",
      "timezone": "Asia/Shanghai",
      "generated_at": "2026-11-24T18:40:00Z",
      "is_finalized": false,
      "account_count": 24,
      "avg_daily_score": 82.6
    },
    {
      "date": "2026-11-23",
      "timezone": "Asia/Shanghai",
      "generated_at": "2026-11-24T00:10:00Z",
      "is_finalized": true,
      "account_count": 24,
      "avg_daily_score": 84.1
    }
  ]
}
```

---

#### 6. `GET /api/plugins/account-quality/scheduling/audit?limit=50`
读取最近的优先级预演与实际应用审计记录（按时间倒序）。

- **Query 参数**：
  - `limit`：可选整数，默认 `50`，范围钳制 `1..200`。
- **响应 `data`**：
```json
{
  "limit": 50,
  "total_returned": 2,
  "entries": [
    {
      "run_id": "apply-20261124T183500Z-a1b2c3",
      "executed_at": "2026-11-24T18:35:00Z",
      "trigger": "manual",
      "dry_run": false,
      "actor_auth_type": "bearer",
      "reason": "manual sync from admin UI",
      "scoring_profile_hash": "d4e8a19f02b7",
      "enabled_dimensions": ["reliability", "ttft", "latency", "stability"],
      "summary": {
        "total_evaluated": 24,
        "eligible": 5,
        "applied": 4,
        "dry_run_planned": 0,
        "skipped": 19,
        "failed": 1
      },
      "changes": [ "..." ]
    }
  ]
}
```

---

### 5.3 新增可观测与审计字段契约一览（v1.3 / v1.4）

| 字段名 | 类型 | 出现位置 | 语义说明 |
| :--- | :--- | :--- | :--- |
| `scoring_profile_hash` | `string` | `ScoringOverviewResponse`、`AccountScoringOverviewItem`、`AccountScoringState`、`PriorityAuditRecord` | 当前生效维度开关（`dimensions`、`allow_duration_fallback`、`missing_active_data_policy`）与权重组合的确定性指纹；`cache_rate=false` 时保持既有 4 维指纹零漂移，启用 `cache_rate=true` 时额外编入 `w_cache`、`scoring.cache_rate` 阈值与 `|cache_v=2`；变更时自动重置 EMA 基线并阻止误触 `emergency_bypass`。 |
| `enabled_dimensions` / `active_dimensions` | `[]string` | `ScoringOverviewResponse`、`AccountScoringOverviewItem`、`ScoreBreakdown`、`PriorityAuditRecord` | 当前配置启用的实时评分维度列表（`reliability` / `ttft` / `latency` / `stability` / Opt-In `cache_rate` 的非空子集）。 |
| `cache_hit_rate_pct` / `cache_eligible_hit_rate_pct` | `*float64` | `AccountQualityMetric`、`TimeseriesPoint`、`ModelBreakdownItem`、`AccountScoringOverviewItem`、`DailyReport` | 分别为展示/账单口径总缓存命中率（$100 \times \sum \text{cache\_read}/\sum T_i$）与协议资格评分命中率（仅统计满足 $E_i: T_i \ge 1024 \lor \text{cache\_read}_i > 0 \lor \text{cache\_creation}_i > 0$ 的请求）；分母为 0 时返回 `null`。 |
| `cache_rate` / `cache_rate_score` | `float64` | `ScoreBreakdownLite`（`/metrics/batch`、`detail`）、`ScoreBreakdown`（`/scoring/overview`） | 第 5 维缓存命中率锚定对数成本核 `engCacheRateScore(r; g, w)`（v2）产出子分（`0..100`，锚点 `good=88, warn=60`）；未启用时权重 `cache_rate_weight_eff = 0`。 |
| `active_dimensions_used` | `[]string` | `AccountScoringOverviewItem`、`ScoreBreakdown` | 本账号本次评估实际产出有效信号的启用维度集合。 |
| `missing_active_dimensions` | `[]string` | `AccountScoringOverviewItem`、`ScoreBreakdown` | 已启用但本账号当前缺失数据的维度集合，辅助排查缺信号原因。 |
| `missing_active_data_policy` | `string` | `ScoringDimensionsCfg`、`ScoringOverviewResponse` | 缺启用维信号时的处理策略：`"hold_priority"`（默认保持原优先级）或 `"prior_score"`（回退先验分 72.0）。 |
| `missing_data_hold` | `bool` | `AccountScoringOverviewItem`、`HysteresisOutput` | 是否因所有启用维度缺数据而触发 `hold_priority` 保持原优先级（对应 `hysteresis_status: "hold_no_active_data"`）。 |
| `ema_reset_reason` | `string` | `AccountScoringOverviewItem`、`ScoreBreakdown` | 本周期 EMA 重置原因：`""`（连续平滑）、`"cold_start"`、`"stale_gap"`、`"profile_changed"`（切维度重置）。 |
| `scoring_scope` | `string` | `DailyReport`（`GET /daily` 与 `scoring/daily/*.json`） | 固定为 `"full_daily_baseline"`，明确声明每日质量总结与实时 `scoring.dimensions` 开关严格解耦。 |

---

#### 7. `POST /api/plugins/account-quality/latency-samples` & `GET /api/plugins/account-quality/latency-samples`
可选手动/外部探针延迟样本注入与查询（本地持久化于 `PLUGIN_DATA_DIR/latency-samples.json`，与 PG `scheduled_test_results` 只读融合）。

- **`POST` 请求 Body**（最多单次 200 条）：
```json
{
  "samples": [
    {
      "account_id": 101,
      "latency_ms": 620,
      "status": "success",
      "model": "claude-sonnet-4-5",
      "source": "manual_probe",
      "error_message": "",
      "tested_at": "2026-11-24T18:24:50Z"
    }
  ]
}
```
  - 校验：`account_id > 0`；`latency_ms >= 0 && latency_ms <= 300000`；`status` 为 `"success"` | `"failed"` | `"error"` | `"timeout"`（默认 `"success"`）；`tested_at` 省略时取服务端当前 UTC 时间。
  - 写入后自动触发 `scoringSvc.InvalidateCache()`。
- **`GET` Query 参数**：`?account_id=101`（可选，省略返回全部账号样本摘要）。

---

## 6. 并行子代理文件所有权矩阵（零合并冲突）

为保证 **4 个编码子代理并行开发时 0 文件冲突**，严格按以下边界划分文件所有权。每个子代理 **严禁修改** 归属他人的文件。

### 6.1 文件所有权矩阵

| 子代理角色 | 独占创建 / 修改文件列表 | 核心职责与验收测试 |
| :--- | :--- | :--- |
| **Subagent A**<br/>数据模型、配置与存储层 | • `plugin-host/internal/telemetry/types.go`<br/>• `plugin-host/internal/telemetry/config_store.go`<br/>• `plugin-host/internal/telemetry/repo.go`<br/>• `plugin-host/internal/scoring/types.go`<br/>• `plugin-host/internal/scoring/repo_ext.go`<br/>• `plugin-host/internal/scoring/store.go`<br/>• `plugin-host/internal/scoring/repo_ext_test.go`<br/>• `plugin-host/internal/scoring/store_test.go` | 1. 扩展 `AccountQualityConfig`（`Scoring *ScoringConfig`）、`AccountQualityMetric`（9 个可选字段）、`ScoreEnricher` 接口、`AccountRuntimeRow.Priority`、`Pool()` 与 `ClassifiedEventsCTE`。<br/>2. 实现 6 个只读 SQL 特征查询（strict `read_only` & `<3s`）。<br/>3. 实现原子 JSON 持久化（`state.json`、`daily/YYYY-MM-DD.json`、`priority-audit.jsonl`、`latency-samples.json`）及容量有界裁剪。<br/>4. 单元测试覆盖旧配置兼容加载、原子写入、审计截断、路径校验。 |
| **Subagent B**<br/>动态评分、曲线映射与滞回引擎 | • `plugin-host/internal/scoring/engine.go`<br/>• `plugin-host/internal/scoring/curve.go`<br/>• `plugin-host/internal/scoring/hysteresis.go`<br/>• `plugin-host/internal/scoring/engine_test.go`<br/>• `plugin-host/internal/scoring/curve_test.go`<br/>• `plugin-host/internal/scoring/hysteresis_test.go` | 1. 纯 Go 算法引擎（零 DB/HTTP/FS I/O）：多窗口加权融合、延迟新鲜度衰减与多源融合（`scheduled_test > manual_sample > ttft_proxy > none`）、非对称 EMA（`alpha_up` / `alpha_down`）、子分拆解。<br/>2. 曲线映射：`power` / `sigmoid` / `piecewise`，0..100 采样点生成与池分布模拟。<br/>3. 滞回死区、冷却、单步限幅、紧急熔断旁路、固定账号跳过与反饥饿探索提权。<br/>4. 单元测试覆盖单调性、边界值、稀疏样本、震荡抑制与反饥饿恢复。 |
| **Subagent C**<br/>每日评估与安全优先级同步 | • `plugin-host/internal/scoring/daily.go`<br/>• `plugin-host/internal/scoring/sync_client.go`<br/>• `plugin-host/internal/scoring/scheduler.go`<br/>• `plugin-host/internal/scoring/daily_test.go`<br/>• `plugin-host/internal/scoring/sync_client_test.go` | 1. 24 小时稳定性分析、4 时段聚合、MECE 异常归因、突发时段识别与充值分级建议（`T1..T4` / `S..D`）。<br/>2. `Sub2APIAdminClient`：封装 `PUT /api/v1/admin/accounts/{id}`，支持 Bearer/API-Key 鉴权、4 并发限流、Dry-Run 强拦截与逐账号结果汇总。<br/>3. `Scheduler`：后台可选定时执行器，严格双闸门（`mode=="auto" && SUB2API_ADMIN_API_KEY!=""`），支持 `ctx.Done()` 优雅退出。<br/>4. `httptest` Mock 单元测试覆盖 Dry-Run 零调用、401/423 中止、Pinned 跳过、时区日界计算。 |
| **Subagent D**<br/>服务编排、HTTP 路由与宿主接入 | • `plugin-host/internal/scoring/service.go`<br/>• `plugin-host/internal/scoring/handler.go`<br/>• `plugin-host/internal/scoring/service_test.go`<br/>• `plugin-host/internal/scoring/handler_test.go`<br/>• `plugin-host/internal/telemetry/service.go`<br/>• `plugin-host/internal/config/config.go`<br/>• `plugin-host/cmd/plugin-host/main.go`<br/>• `docker-compose.yml` | 1. `scoring.Service` 实现 `telemetry.ScoreEnricher` + 全套业务编排（TTL Cache + `singleflight`）。<br/>2. `scoring.Handler` 注册 7 个新路由（统一复用 `verifier.RequireAdmin` + `pluginMgr.IsEnabled`）。<br/>3. `telemetry.Service` 接入 `scoreEnricher`（fail-open）与 `onConfigChanged` 回调。<br/>4. `config.Config` 新增可选 `SUB2API_ADMIN_API_KEY`；`main.go` 完成全部组件装配与优雅停机。<br/>5. 集成 Handler 测试验证鉴权、插件禁启守卫与端到端 JSON 契约。 |

### 6.2 跨子代理冻结函数签名（防止编译对接失配）

为使 Subagent B / C / D 可与 Subagent A 并行编码并在合入后一次通过 `go test ./...`，冻结以下核心包内导出函数签名：

```go
// --- Subagent A (internal/scoring/repo_ext.go & store.go) ---
func NewPostgresFeatureRepo(base *telemetry.PostgresRepo) *PostgresFeatureRepo
func NewStore(pluginDataDir string) (*Store, error)
func (s *Store) LoadState() (ScoringStateFile, error)
func (s *Store) SaveState(st ScoringStateFile) error
func (s *Store) LoadDailyReport(date, tz string) (*DailyReport, bool, error)
func (s *Store) SaveDailyReport(rep *DailyReport, retentionDays int) error
func (s *Store) ListDailyDates() ([]DailyDateIndexItem, error)
func (s *Store) AppendAudit(rec PriorityAuditRecord) error
func (s *Store) ListAudit(limit int) ([]PriorityAuditRecord, error)
func (s *Store) LoadLatencySamples() (LatencySamplesFile, error)
func (s *Store) AddLatencySamples(samples []ManualLatencySample, now time.Time) (int, error)
func (s *Store) PurgeAll() error

// --- Subagent B (internal/scoring/engine.go, curve.go, hysteresis.go) ---
func EvaluateAccount(in AccountEvalInput, prev AccountScoringState, cfg telemetry.ScoringConfig, now time.Time) (AccountEvalOutput, AccountScoringState)
func MapScoreToPriority(score float64, curve telemetry.PriorityCurveCfg) int
func GenerateCurvePoints(curve telemetry.PriorityCurveCfg, step int) []CurvePoint
func SimulateCurveImpact(accounts []AccountScoringOverviewItem, curve telemetry.PriorityCurveCfg, pinnedSet map[int64]bool, step int, includeAccounts bool) CurvePreviewResponse
func ApplyHysteresis(in HysteresisInput, prev AccountScoringState, cfg telemetry.ScoringConfig, now time.Time) (HysteresisOutput, AccountScoringState)

// --- Subagent C (internal/scoring/daily.go, sync_client.go, scheduler.go) ---
func BuildDailyReport(in DailyBuildInput) *DailyReport
func NewSub2APIAdminClient(upstreamURL, defaultAPIKey string) *Sub2APIAdminClient
func (c *Sub2APIAdminClient) HasDefaultAPIKey() bool
func (c *Sub2APIAdminClient) ExecutePriorityPlan(ctx context.Context, plan []PriorityChangePlan, auth ForwardedAuth, dryRun bool) ([]PriorityApplyChange, error)
func NewScheduler(svc SchedulerRunner, cfgStore *telemetry.ConfigStore, logger *slog.Logger) *Scheduler
func (s *Scheduler) Start(ctx context.Context)

// --- Subagent D (internal/scoring/service.go & handler.go) ---
func NewService(repo FeatureRepository, store *Store, cfgStore *telemetry.ConfigStore, syncClient PrioritySyncClient, logger *slog.Logger) *Service
func NewHandler(svc *Service, plugins telemetry.EnabledChecker) *Handler
func (h *Handler) RegisterRoutes(mux *http.ServeMux, adminWrap func(http.Handler) http.Handler)
```

### 6.3 合并验证清单

所有 4 个子代理完成后，执行一次性构建与回归检查：
1. `cd plugin-host && go test -race ./...`（含全部既有 `auth`、`plugin`、`proxy`、`telemetry` 测试 + 新增 `scoring` 测试）
2. `cd plugin-host && go vet ./...`
3. 确认 `git diff` 零触碰任何 Sub2API 源码，且所有新增 SQL 仅包含 `SELECT`/`WITH`（零写库语句）
4. 验证旧版 `account-quality.json`（不含 `scoring` 字段）正常启动且 `GET /config` 自动补齐安全默认值（`scoring.scheduling.mode == "dry_run"`）
5. 验证 `/api/plugins/account-quality/scheduling/apply` 默认 `dry_run=true` 不发上游写请求，`dry_run=false` 仅调用 `PUT /api/v1/admin/accounts/{id}` 且跳过 `pinned_account_ids`。
