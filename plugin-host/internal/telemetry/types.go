package telemetry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	PluginIDAccountQuality = "account-quality"
	MaxBatchAccountIDs     = 200
	OpsDisabledWarning     = "Sub2API 当前已关闭 Ops 监控，错误率数据暂缺（TTFT 延迟仍正常统计）。请前往「系统设置 → 运维监控」开启。"

	DimReliability = "reliability"
	DimTTFT        = "ttft"
	DimLatency     = "latency"
	DimStability   = "stability"
	DimCacheRate   = "cache_rate"

	CacheEligibleMinTokens int64 = 1024

	// Output throughput (TPS, Tokens/s) single-request eligibility & sanity bounds.
	// Streaming requests whose post-TTFT decode_ms collapses (reasoning / buffered pseudo-streaming)
	// fall back to end-to-end duration_ms rather than being silently dropped or clamped at 500 TPS.
	TPSMinOutputTokens    int64   = 32
	TPSMinDecodeMs        int64   = 200
	TPSDecodeMinMs        int64   = 500
	TPSDecodeMinRatioPct  int64   = 15
	TPSDecodeAnomalyCap   float64 = 200.0
	TPSE2EMinOutputTokens int64   = 64
	TPSE2EMinDurationMs   int64   = 500
	TPSMaxSanityCap       float64 = 2000.0
	TPSSourceDecode               = "decode"
	TPSSourceE2EFallback          = "e2e_fallback"
	TPSSourceNone                 = ""

	MissingPolicyHoldPriority  = "hold_priority"
	MissingPolicyFallbackPrior = "fallback_prior"

	AlgorithmVersionV1 = "v1"
	AlgorithmVersionV2 = "v2"
)

// BoolPtr returns a pointer to a boolean value (helper for tri-state config fields).
func BoolPtr(v bool) *bool { return &v }

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// WindowSpec defines duration, timeseries bucketing, and cache TTL for a supported time window.
type WindowSpec struct {
	Name           string
	Duration       time.Duration
	BucketDuration time.Duration
	BucketCount    int
	CacheTTL       time.Duration
}

var supportedWindows = map[string]WindowSpec{
	"15m": {
		Name:           "15m",
		Duration:       15 * time.Minute,
		BucketDuration: 1 * time.Minute,
		BucketCount:    15,
		CacheTTL:       5 * time.Second,
	},
	"1h": {
		Name:           "1h",
		Duration:       1 * time.Hour,
		BucketDuration: 5 * time.Minute,
		BucketCount:    12,
		CacheTTL:       5 * time.Second,
	},
	"6h": {
		Name:           "6h",
		Duration:       6 * time.Hour,
		BucketDuration: 30 * time.Minute,
		BucketCount:    12,
		CacheTTL:       15 * time.Second,
	},
	"24h": {
		Name:           "24h",
		Duration:       24 * time.Hour,
		BucketDuration: 1 * time.Hour,
		BucketCount:    24,
		CacheTTL:       15 * time.Second,
	},
	"7d": {
		Name:           "7d",
		Duration:       7 * 24 * time.Hour,
		BucketDuration: 6 * time.Hour,
		BucketCount:    28,
		CacheTTL:       30 * time.Second,
	},
}

// ParseWindow validates and returns the WindowSpec.
func ParseWindow(name string) (WindowSpec, error) {
	spec, ok := supportedWindows[name]
	if !ok {
		return WindowSpec{}, fmt.Errorf("invalid window %q: must be one of 15m, 1h, 6h, 24h, 7d", name)
	}
	return spec, nil
}

// Thresholds defines health grading boundaries persisted in plugin config.
type Thresholds struct {
	TTFTP95GoodMs    int     `json:"ttft_p95_good_ms"`
	TTFTP95WarnMs    int     `json:"ttft_p95_warn_ms"`
	ErrorRateGoodPct float64 `json:"error_rate_good_pct"`
	ErrorRateWarnPct float64 `json:"error_rate_warn_pct"`
}

// ScoringDimensionsCfg controls which scoring dimensions participate in dynamic score calculation.
// Nil classic fields (reliability, ttft, latency, stability) default to true for backwards compatibility;
// nil cache_rate defaults to false (opt-in).
type ScoringDimensionsCfg struct {
	Reliability *bool `json:"reliability,omitempty"`
	TTFT        *bool `json:"ttft,omitempty"`
	Latency     *bool `json:"latency,omitempty"`
	Stability   *bool `json:"stability,omitempty"`
	CacheRate   *bool `json:"cache_rate,omitempty"`
}

// ResolvedDimensions is the concrete boolean view of ScoringDimensionsCfg.
type ResolvedDimensions struct {
	Reliability bool `json:"reliability"`
	TTFT        bool `json:"ttft"`
	Latency     bool `json:"latency"`
	Stability   bool `json:"stability"`
	CacheRate   bool `json:"cache_rate"`
}

// ScoringWeightsCfg controls relative weights of the 5 dynamic scoring dimensions.
type ScoringWeightsCfg struct {
	Reliability float64 `json:"reliability"`
	TTFT        float64 `json:"ttft"`
	Latency     float64 `json:"latency"`
	Stability   float64 `json:"stability"`
	CacheRate   float64 `json:"cache_rate"`
}

// ScoringCacheRateCfg configures prompt cache hit rate scoring thresholds and sample guards.
type ScoringCacheRateCfg struct {
	GoodPct        float64 `json:"good_pct"`
	WarnPct        float64 `json:"warn_pct"`
	MinInputTokens int64   `json:"min_input_tokens"`
	MinRequests    int     `json:"min_requests"`
}

// ScoringTPSCfg configures output throughput (Tokens/s) detection and low-TPS penalty.
// Accounts meeting or exceeding WarnTPS incur zero penalty (healthy baseline >= GoodTPS);
// accounts below WarnTPS receive a continuous, confidence-damped penalty up to MaxPenalty.
type ScoringTPSCfg struct {
	Enabled    *bool   `json:"enabled,omitempty"` // nil => true
	GoodTPS    float64 `json:"good_tps"`          // default: 30.0 (healthy reference baseline)
	WarnTPS    float64 `json:"warn_tps"`          // default: 25.0 (penalty threshold)
	MaxPenalty float64 `json:"max_penalty"`       // default: 25.0 (max score deduction, 0..50)
	MinSamples int     `json:"min_samples"`       // default: 3 (min valid TPS samples before penalizing)
}

// EffectiveEnabled resolves tri-state ScoringTPSCfg.Enabled (nil => true).
func (t ScoringTPSCfg) EffectiveEnabled() bool {
	if t.Enabled == nil {
		return true
	}
	return *t.Enabled
}

// ScoringTTFTPenaltyCfg configures absolute penalize-only deduction when TTFT Avg exceeds WarnMs.
// Unlike model-normalized TTFT sub-scoring, this guardrail cannot be diluted by slow peers or
// propped up by 100% reliability / cache / TPS scores.
type ScoringTTFTPenaltyCfg struct {
	Enabled    *bool   `json:"enabled,omitempty"`     // nil => true
	WarnMs     int     `json:"warn_ms,omitempty"`     // default: 10000 (10s)
	MaxPenalty float64 `json:"max_penalty,omitempty"` // default: 35.0 (max score deduction, 0..60)
	MinSamples int     `json:"min_samples,omitempty"` // default: 3 (min valid TTFT samples before penalizing)
}

// EffectiveEnabled resolves tri-state ScoringTTFTPenaltyCfg.Enabled (nil => true).
func (p ScoringTTFTPenaltyCfg) EffectiveEnabled() bool {
	if p.Enabled == nil {
		return true
	}
	return *p.Enabled
}

// EffectiveWarnMs returns the sanitized TTFT Avg penalty threshold in ms (default 10000).
func (p ScoringTTFTPenaltyCfg) EffectiveWarnMs() int {
	if p.WarnMs <= 0 {
		return 10000
	}
	return p.WarnMs
}

// EffectiveMaxPenalty returns the sanitized max TTFT penalty deduction (default 35.0).
func (p ScoringTTFTPenaltyCfg) EffectiveMaxPenalty() float64 {
	if math.IsNaN(p.MaxPenalty) || math.IsInf(p.MaxPenalty, 0) || p.MaxPenalty < 0 {
		return 35.0
	}
	if p.MaxPenalty == 0 && p.WarnMs == 0 && p.MinSamples == 0 {
		return 35.0
	}
	if p.MaxPenalty > 60.0 {
		return 60.0
	}
	return p.MaxPenalty
}

// EffectiveMinSamples returns the minimum TTFT sample count required before applying penalty (default 3).
func (p ScoringTTFTPenaltyCfg) EffectiveMinSamples() int {
	if p.MinSamples <= 0 {
		return 3
	}
	return p.MinSamples
}

// ScoringWindowsCfg controls the 3 nested rolling windows for multi-timescale fusion.
type ScoringWindowsCfg struct {
	ShortMinutes  int     `json:"short_minutes"`
	MediumMinutes int     `json:"medium_minutes"`
	LongMinutes   int     `json:"long_minutes"`
	ShortWeight   float64 `json:"short_weight"`
	MediumWeight  float64 `json:"medium_weight"`
	LongWeight    float64 `json:"long_weight"`
	WindowDampK   float64 `json:"window_damp_k"`
}

// ScoringLatencyCfg configures sparse scheduled-test LatencyMS freshness decay and safety caps.
type ScoringLatencyCfg struct {
	GoodMs                  int     `json:"good_ms"`
	WarnMs                  int     `json:"warn_ms"`
	HalfLifeHours           float64 `json:"half_life_hours"`
	MaxAgeHours             float64 `json:"max_age_hours"`
	FailCapNonAuth          float64 `json:"fail_cap_non_auth"`
	FailCapAuth             float64 `json:"fail_cap_auth"`
	FailRecentHours         float64 `json:"fail_recent_hours"`
	OnlineRecoverySuccesses int     `json:"online_recovery_successes"`
	DurationGoodMs          int     `json:"duration_good_ms"`
	DurationWarnMs          int     `json:"duration_warn_ms"`
	AllowDurationFallback   *bool   `json:"allow_duration_fallback,omitempty"`
	ProbeBayesK             float64 `json:"probe_bayes_k,omitempty"`
}

// ScoringReliabilityCfg configures Empirical-Bayes shrinkage, MECE severity weights,
// and non-upstream error exemption policy.
type ScoringReliabilityCfg struct {
	PriorScore              float64 `json:"prior_score"`
	BayesK                  float64 `json:"bayes_k"`
	WeightAuth              float64 `json:"weight_auth"`
	WeightTimeout           float64 `json:"weight_timeout"`
	Weight5xx               float64 `json:"weight_5xx"`
	Weight429               float64 `json:"weight_429"`
	Weight4xx               float64 `json:"weight_4xx"`
	WeightOther             float64 `json:"weight_other"`
	RecoveredFailoverFactor float64 `json:"recovered_failover_factor"`
	ExemptNonUpstream       *bool   `json:"exempt_non_upstream,omitempty"`
	UseExplicitZeroWeights  bool    `json:"use_explicit_zero_weights,omitempty"`
}

// EffectiveExemptNonUpstream returns whether non-upstream errors (balance insufficient,
// unsupported model, content policy refusal, client request/4xx errors) are exempted
// from error counts and scoring penalties (nil => true).
func (r ScoringReliabilityCfg) EffectiveExemptNonUpstream() bool {
	if r.ExemptNonUpstream == nil {
		return true
	}
	return *r.ExemptNonUpstream
}

// EffectiveWeights returns the effective MECE severity weights and recovered failover factor.
// When UseExplicitZeroWeights is true or any weight is > 0, explicit 0.0 weights are honored
// verbatim (only negative/NaN/Inf values fall back to defaults). If all 6 weights are 0 and
// UseExplicitZeroWeights is false, calibrated defaults (3.0, 2.0, 1.5, 0.75, 0.0, 0.5, 0.70)
// are returned.
func (r ScoringReliabilityCfg) EffectiveWeights() (wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor float64) {
	const (
		defAuth    = 3.0
		defTimeout = 2.0
		def5xx     = 1.5
		def429     = 0.75
		def4xx     = 0.0
		defOther   = 0.5
		defRec     = 0.70
	)
	isPos := func(v float64) bool {
		return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
	}
	anyPositive := isPos(r.WeightAuth) || isPos(r.WeightTimeout) || isPos(r.Weight5xx) ||
		isPos(r.Weight429) || isPos(r.Weight4xx) || isPos(r.WeightOther)

	if !r.UseExplicitZeroWeights && !anyPositive {
		return defAuth, defTimeout, def5xx, def429, def4xx, defOther, defRec
	}

	resolve := func(v, def float64) float64 {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return def
		}
		return v
	}
	wAuth = resolve(r.WeightAuth, defAuth)
	wTimeout = resolve(r.WeightTimeout, defTimeout)
	w5xx = resolve(r.Weight5xx, def5xx)
	w429 = resolve(r.Weight429, def429)
	w4xx = resolve(r.Weight4xx, def4xx)
	wOther = resolve(r.WeightOther, defOther)

	if math.IsNaN(r.RecoveredFailoverFactor) || math.IsInf(r.RecoveredFailoverFactor, 0) || r.RecoveredFailoverFactor < 0 {
		recFactor = defRec
	} else if r.RecoveredFailoverFactor > 1 {
		recFactor = 1.0
	} else {
		recFactor = r.RecoveredFailoverFactor
	}
	return wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor
}

// ScoringEMACfg configures asymmetric EMA smoothing (fast attack, cautious recovery).
type ScoringEMACfg struct {
	AlphaUp         float64 `json:"alpha_up"`
	AlphaDown       float64 `json:"alpha_down"`
	ResetGapMinutes int     `json:"reset_gap_minutes"`
}

// PriorityTier defines one flat-top head tier bucket mapping scores >= MinScore to Priority.
type PriorityTier struct {
	MinScore float64 `json:"min_score"`
	Priority int     `json:"priority"`
}

// PriorityCurveCfg defines the nonlinear dynamic-score to Sub2API-priority projection curve.
type PriorityCurveCfg struct {
	Type               string         `json:"type"`                 // "head_cluster_tail_spread" | "power" | "sigmoid"
	PriorityMin        int            `json:"priority_min"`         // default: 1 (highest priority)
	PriorityMax        int            `json:"priority_max"`         // default: 1000 (lowest priority)
	HeadScoreThreshold float64        `json:"head_score_threshold"` // default: 80.0
	HeadPriorityCeil   int            `json:"head_priority_ceil"`   // default: 20
	HeadExponent       float64        `json:"head_exponent"`        // default: 1.6
	TailSteepness      float64        `json:"tail_steepness"`       // default: 2.4
	HeadBucketMode     string         `json:"head_bucket_mode"`     // "tiered" | "continuous"
	HeadTierHysteresis float64        `json:"head_tier_hysteresis"` // default: 1.5
	HeadTiers          []PriorityTier `json:"head_tiers,omitempty"` // default: [92->1, 85->6, 80->15]
}

// HysteresisCfg defines anti-flap deadband, cooldown, step clamping, and emergency bypass.
type HysteresisCfg struct {
	MinScoreDelta      float64 `json:"min_score_delta"`
	MinPriorityDelta   int     `json:"min_priority_delta"`
	CooldownSeconds    int     `json:"cooldown_seconds"`
	MaxStepUp          int     `json:"max_step_up"`
	EmergencyDropDelta float64 `json:"emergency_drop_delta"`
	EmergencyBypass    bool    `json:"emergency_bypass"`
}

// AntiStarvationCfg defines bounded recovery for demoted tail accounts.
type AntiStarvationCfg struct {
	Enabled                  bool `json:"enabled"`
	DemotedPriorityThreshold int  `json:"demoted_priority_threshold"`
	CooldownMinutes          int  `json:"cooldown_minutes"`
	ProbePriority            int  `json:"probe_priority"`
	ProbeBudgetPerHour       int  `json:"probe_budget_per_hour"`
	AuthLockMinutes          int  `json:"auth_lock_minutes"`
	ProbeCooldownHours       int  `json:"probe_cooldown_hours"`
}

// SchedulingSyncCfg controls safe priority projection & optional Sub2API Admin API sync.
type SchedulingSyncCfg struct {
	Mode                    string  `json:"mode"` // "dry_run" (default) | "auto"
	IntervalSeconds         int     `json:"interval_seconds"`
	MaxChangesPerRun        int     `json:"max_changes_per_run"`
	OnlySchedulable         bool    `json:"only_schedulable"`
	PinnedAccountIDs        []int64 `json:"pinned_account_ids"`
	MissingActiveDataPolicy string  `json:"missing_active_data_policy,omitempty"` // "hold_priority" (default) | "fallback_prior"
}

// DailyReportCfg controls daily evaluation report timezone, caching, and decision thresholds.
type DailyReportCfg struct {
	DefaultTimezone        string `json:"default_timezone"`
	RetentionDays          int    `json:"retention_days"`
	TodayCacheTTLSeconds   int    `json:"today_cache_ttl_seconds"`
	MinRequestsForDecision int    `json:"min_requests_for_decision"`
	StrongTopupMinRequests int    `json:"strong_topup_min_requests"`
	PeakMinRequests        int    `json:"peak_min_requests"`
}

// V2TierPrioritiesCfg defines the 6 discrete operational priority slots within [1, 1000]
// aligned with Sub2API's minimum-priority group scheduling semantics (lower integer = higher priority).
type V2TierPrioritiesCfg struct {
	Primary    int `json:"primary"`    // T1: Group leaders sharing P1 load
	Secondary  int `json:"secondary"`  // T2: Strong healthy backup
	Standby    int `json:"standby"`    // T3: Normal healthy standby / unproven neutral
	Degraded   int `json:"degraded"`   // T4: Rate-limited / slow TPS / degraded quality
	Quarantine int `json:"quarantine"` // T5: Confirmed outage / severe error isolation
	Dead       int `json:"dead"`       // T6: error/disabled / confirmed auth fatal / balance exhausted
}

// ScoringV2Cfg holds streamlined Engine v2 scheduling control parameters.
type ScoringV2Cfg struct {
	DefaultMinAvailableAccountsFloor       *int                `json:"default_min_available_accounts_floor,omitempty"`
	DefaultMinAvailableConcurrencyFloor    *int                `json:"default_min_available_concurrency_floor,omitempty"`
	DefaultMinAvailableConcurrencyRatioPct *float64            `json:"default_min_available_concurrency_ratio_pct,omitempty"`
	Tiers                                  V2TierPrioritiesCfg `json:"tiers"`
	HeadGapPoints                          float64             `json:"head_gap_points"`
	HeadMinScore                           float64             `json:"head_min_score"`
	MinProvenSamples                       float64             `json:"min_proven_samples"`
	TierHysteresisMargin                   float64             `json:"tier_hysteresis_margin"`
	DemoteConfirmTicks                     int                 `json:"demote_confirm_ticks"`
	PromoteConfirmTicks                    int                 `json:"promote_confirm_ticks"`
	MinHoldSeconds                         int                 `json:"min_hold_seconds"`
	CanaryEnabled                          *bool               `json:"canary_enabled,omitempty"`
	QuarantineWaitMinutes                  int                 `json:"quarantine_wait_minutes"`
	CanaryDurationMinutes                  int                 `json:"canary_duration_minutes"`
	CanaryBackoffBaseMinutes               int                 `json:"canary_backoff_base_minutes"`
	MaxCanariesPerGroup                    int                 `json:"max_canaries_per_group"`
	AuthLockMinutes                        int                 `json:"auth_lock_minutes"`
	// Severe TTFT Avg hard circuit breaker (Engine v2):
	// Sustained 15m multi-wave protection against single-request outliers & transient jitter:
	// requires >= TTFTCircuitBreakMinSamples (default 5), 15m Avg >= TTFTCircuitBreakAvgMs (15s),
	// >= TTFTCircuitBreakMinSlowCount (default 3) individual slow requests spanning >= TTFTCircuitBreakMinSpanSeconds (default 180s),
	// majority/median slowness, fresh 5m corroboration, AND TTFTCircuitBreakConfirmTicks (default 3) consecutive ticks
	// before escalating from T4 Degraded to T5 Quarantine (+ optional schedulable=false capped at TTFTCircuitBreakMaxGroupDisablePct%).
	TTFTCircuitBreakEnabled            *bool `json:"ttft_circuit_break_enabled,omitempty"`
	TTFTCircuitBreakAvgMs              int   `json:"ttft_circuit_break_avg_ms,omitempty"`
	TTFTCircuitBreakMinSamples         int   `json:"ttft_circuit_break_min_samples,omitempty"`
	TTFTCircuitBreakMinSlowCount       int   `json:"ttft_circuit_break_min_slow_count,omitempty"`
	TTFTCircuitBreakMinSpanSeconds     int   `json:"ttft_circuit_break_min_span_seconds,omitempty"`
	TTFTCircuitBreakConfirmTicks       int   `json:"ttft_circuit_break_confirm_ticks,omitempty"`
	TTFTCircuitBreakMaxGroupDisablePct int   `json:"ttft_circuit_break_max_group_disable_pct,omitempty"`
	TTFTCircuitBreakMinutes            int   `json:"ttft_circuit_break_minutes,omitempty"`
	TTFTCircuitBreakDisableSchedulable *bool `json:"ttft_circuit_break_disable_schedulable,omitempty"`
	// Cold-start dynamic scheduling for accounts without scheduled latency_ms tests:
	// equalizes fully cold unprobed groups and runs bounded single-slot exploration
	// against active groups so unprobed channels never starve indefinitely behind T1 primaries.
	ColdStartExploreEnabled *bool `json:"cold_start_explore_enabled,omitempty"`
	ExploreDurationMinutes  int   `json:"explore_duration_minutes,omitempty"`
	ExploreCooldownMinutes  int   `json:"explore_cooldown_minutes,omitempty"`
	ExploreMinSamples       int   `json:"explore_min_samples,omitempty"`
}

// DefaultScoringV2Cfg returns the production-calibrated Engine v2 defaults.
func DefaultScoringV2Cfg() ScoringV2Cfg {
	return ScoringV2Cfg{
		DefaultMinAvailableAccountsFloor: ptrSLA(1), DefaultMinAvailableConcurrencyFloor: ptrSLA(0), DefaultMinAvailableConcurrencyRatioPct: ptrSLA(25.0),
		Tiers: V2TierPrioritiesCfg{
			Primary:    1,
			Secondary:  10,
			Standby:    50,
			Degraded:   200,
			Quarantine: 600,
			Dead:       950,
		},
		HeadGapPoints:                      3.5,
		HeadMinScore:                       75.0,
		MinProvenSamples:                   2.0,
		TierHysteresisMargin:               2.5,
		DemoteConfirmTicks:                 2,
		PromoteConfirmTicks:                5,
		MinHoldSeconds:                     600,
		CanaryEnabled:                      BoolPtr(true),
		QuarantineWaitMinutes:              30,
		CanaryDurationMinutes:              15,
		CanaryBackoffBaseMinutes:           30,
		MaxCanariesPerGroup:                1,
		AuthLockMinutes:                    120,
		TTFTCircuitBreakEnabled:            BoolPtr(true),
		TTFTCircuitBreakAvgMs:              15000,
		TTFTCircuitBreakMinSamples:         5,
		TTFTCircuitBreakMinSlowCount:       3,
		TTFTCircuitBreakMinSpanSeconds:     180,
		TTFTCircuitBreakConfirmTicks:       3,
		TTFTCircuitBreakMaxGroupDisablePct: 50,
		TTFTCircuitBreakMinutes:            60,
		TTFTCircuitBreakDisableSchedulable: BoolPtr(true),
		ColdStartExploreEnabled:            BoolPtr(true),
		ExploreDurationMinutes:             10,
		ExploreCooldownMinutes:             120,
		ExploreMinSamples:                  2,
	}
}

// EffectiveCanaryEnabled resolves tri-state CanaryEnabled (nil => true).
func (v ScoringV2Cfg) EffectiveCanaryEnabled() bool {
	if v.CanaryEnabled == nil {
		return true
	}
	return *v.CanaryEnabled
}

// EffectiveTTFTCircuitBreakEnabled resolves tri-state TTFTCircuitBreakEnabled (nil => true).
func (v ScoringV2Cfg) EffectiveTTFTCircuitBreakEnabled() bool {
	if v.TTFTCircuitBreakEnabled == nil {
		return true
	}
	return *v.TTFTCircuitBreakEnabled
}

// EffectiveTTFTCircuitBreakDisableSchedulable resolves tri-state TTFTCircuitBreakDisableSchedulable (nil => true).
func (v ScoringV2Cfg) EffectiveTTFTCircuitBreakDisableSchedulable() bool {
	if v.TTFTCircuitBreakDisableSchedulable == nil {
		return true
	}
	return *v.TTFTCircuitBreakDisableSchedulable
}

// EffectiveColdStartExploreEnabled resolves tri-state ColdStartExploreEnabled (nil => true).
func (v ScoringV2Cfg) EffectiveColdStartExploreEnabled() bool {
	if v.ColdStartExploreEnabled == nil {
		return true
	}
	return *v.ColdStartExploreEnabled
}

// ScoringConfig holds all incremental dynamic scoring, priority curve, and daily report settings.
type ScoringConfig struct {
	AntiNoiseV2      *AntiNoiseV2Config                `json:"anti_noise_v2,omitempty"`
	GroupPolicies    map[string]GroupSLAPolicyOverride `json:"group_policies"`
	Enabled          bool                              `json:"enabled"`
	AlgorithmVersion string                            `json:"algorithm_version,omitempty"` // "v2" (default) | "v1" (rollback)
	Preset           string                            `json:"preset"`                      // "balanced" | "aggressive" | "conservative" | "custom"
	Dimensions       *ScoringDimensionsCfg             `json:"dimensions,omitempty"`
	Weights          ScoringWeightsCfg                 `json:"weights"`
	Windows          ScoringWindowsCfg                 `json:"windows"`
	Latency          ScoringLatencyCfg                 `json:"latency"`
	Reliability      ScoringReliabilityCfg             `json:"reliability"`
	CacheRate        ScoringCacheRateCfg               `json:"cache_rate"`
	TPS              ScoringTPSCfg                     `json:"tps"`
	TTFTPenalty      ScoringTTFTPenaltyCfg             `json:"ttft_penalty"`
	EMA              ScoringEMACfg                     `json:"ema"`
	Curve            PriorityCurveCfg                  `json:"curve"`
	Hysteresis       HysteresisCfg                     `json:"hysteresis"`
	AntiStarvation   AntiStarvationCfg                 `json:"anti_starvation"`
	V2               *ScoringV2Cfg                     `json:"v2,omitempty"`
	Scheduling       SchedulingSyncCfg                 `json:"scheduling"`
	Daily            DailyReportCfg                    `json:"daily"`
}

// DefaultScoringConfig returns the signed-off balanced scoring configuration.
func DefaultScoringConfig() ScoringConfig {
	anti := ScoringConfig{}.EffectiveAntiNoiseV2()
	v2 := DefaultScoringV2Cfg()
	return ScoringConfig{
		GroupPolicies:    map[string]GroupSLAPolicyOverride{},
		Enabled:          true,
		AlgorithmVersion: AlgorithmVersionV2,
		Preset:           "balanced",
		Dimensions: &ScoringDimensionsCfg{
			Reliability: BoolPtr(true),
			TTFT:        BoolPtr(true),
			Latency:     BoolPtr(true),
			Stability:   BoolPtr(true),
			CacheRate:   BoolPtr(true),
		},
		Weights: ScoringWeightsCfg{
			Latency:     0.25,
			TTFT:        0.25,
			Reliability: 0.30,
			Stability:   0.05,
			CacheRate:   0.20,
		},
		Windows: ScoringWindowsCfg{
			ShortMinutes:  15,
			MediumMinutes: 60,
			LongMinutes:   360,
			ShortWeight:   0.50,
			MediumWeight:  0.30,
			LongWeight:    0.20,
			WindowDampK:   2.0,
		},
		Latency: ScoringLatencyCfg{
			GoodMs:                  3000,
			WarnMs:                  15000,
			HalfLifeHours:           6.0,
			MaxAgeHours:             48.0,
			FailCapNonAuth:          55.0,
			FailCapAuth:             15.0,
			FailRecentHours:         2.0,
			OnlineRecoverySuccesses: 2,
			DurationGoodMs:          20000,
			DurationWarnMs:          60000,
			AllowDurationFallback:   BoolPtr(true),
			ProbeBayesK:             0.25,
		},
		Reliability: ScoringReliabilityCfg{
			PriorScore:              72.0,
			BayesK:                  8.0,
			WeightAuth:              3.0,
			WeightTimeout:           2.0,
			Weight5xx:               1.5,
			Weight429:               0.75,
			Weight4xx:               0.0,
			WeightOther:             0.5,
			RecoveredFailoverFactor: 0.70,
			ExemptNonUpstream:       BoolPtr(true),
			UseExplicitZeroWeights:  true,
		},
		CacheRate: ScoringCacheRateCfg{
			GoodPct:        90.0,
			WarnPct:        80.0,
			MinInputTokens: 16384,
			MinRequests:    8,
		},
		TPS: ScoringTPSCfg{
			Enabled:    BoolPtr(true),
			GoodTPS:    30.0,
			WarnTPS:    25.0,
			MaxPenalty: 25.0,
			MinSamples: 3,
		},
		TTFTPenalty: ScoringTTFTPenaltyCfg{
			Enabled:    BoolPtr(true),
			WarnMs:     10000,
			MaxPenalty: 35.0,
			MinSamples: 3,
		},
		EMA: ScoringEMACfg{
			AlphaUp:         0.25,
			AlphaDown:       0.55,
			ResetGapMinutes: 30,
		},
		Curve: PriorityCurveCfg{
			Type:               "head_cluster_tail_spread",
			PriorityMin:        1,
			PriorityMax:        1000,
			HeadScoreThreshold: 80.0,
			HeadPriorityCeil:   20,
			HeadExponent:       1.6,
			TailSteepness:      2.4,
			HeadBucketMode:     "tiered",
			HeadTierHysteresis: 1.5,
			HeadTiers: []PriorityTier{
				{MinScore: 92.0, Priority: 1},
				{MinScore: 85.0, Priority: 6},
				{MinScore: 80.0, Priority: 15},
			},
		},
		Hysteresis: HysteresisCfg{
			MinScoreDelta:      3.0,
			MinPriorityDelta:   5,
			CooldownSeconds:    300,
			MaxStepUp:          150,
			EmergencyDropDelta: 20.0,
			EmergencyBypass:    true,
		},
		AntiStarvation: AntiStarvationCfg{
			Enabled:                  true,
			DemotedPriorityThreshold: 500,
			CooldownMinutes:          30,
			ProbePriority:            180,
			ProbeBudgetPerHour:       4,
			AuthLockMinutes:          120,
			ProbeCooldownHours:       6,
		},
		V2: &v2, AntiNoiseV2: &anti,
		Scheduling: SchedulingSyncCfg{
			Mode:                    "dry_run",
			IntervalSeconds:         30,
			MaxChangesPerRun:        50,
			OnlySchedulable:         true,
			PinnedAccountIDs:        []int64{},
			MissingActiveDataPolicy: MissingPolicyHoldPriority,
		},
		Daily: DailyReportCfg{
			DefaultTimezone:        "Asia/Shanghai",
			RetentionDays:          90,
			TodayCacheTTLSeconds:   300,
			MinRequestsForDecision: 20,
			StrongTopupMinRequests: 80,
			PeakMinRequests:        15,
		},
	}
}

// Clone returns a deep copy of ScoringConfig so slices and pointers cannot alias across callers.
func (sc ScoringConfig) Clone() ScoringConfig {
	cp := sc
	if sc.AntiNoiseV2 != nil {
		v := sc.EffectiveAntiNoiseV2()
		cp.AntiNoiseV2 = &v
	}
	cp.GroupPolicies = make(map[string]GroupSLAPolicyOverride, len(sc.GroupPolicies))
	for k, p := range sc.GroupPolicies {
		p.TTFTCircuitBreakEnabled = copySLA(p.TTFTCircuitBreakEnabled)
		p.TTFTCircuitBreakAvgMs = copySLA(p.TTFTCircuitBreakAvgMs)
		p.TTFTCircuitBreakDisableSchedulable = copySLA(p.TTFTCircuitBreakDisableSchedulable)
		p.TTFTCircuitBreakMaxGroupDisablePct = copySLA(p.TTFTCircuitBreakMaxGroupDisablePct)
		p.MinAvailableAccountsFloor = copySLA(p.MinAvailableAccountsFloor)
		p.MinAvailableConcurrencyFloor = copySLA(p.MinAvailableConcurrencyFloor)
		p.MinAvailableConcurrencyRatioPct = copySLA(p.MinAvailableConcurrencyRatioPct)
		p.AlertMinAvailableAccounts = copySLA(p.AlertMinAvailableAccounts)
		p.AlertMinAvailableRatioPct = copySLA(p.AlertMinAvailableRatioPct)
		p.AlertMinAvailableConcurrency = copySLA(p.AlertMinAvailableConcurrency)
		p.AlertMinAvailableConcurrencyRatioPct = copySLA(p.AlertMinAvailableConcurrencyRatioPct)
		p.HeadMinScore = copySLA(p.HeadMinScore)
		p.HeadGapPoints = copySLA(p.HeadGapPoints)
		p.MaxCanariesPerGroup = copySLA(p.MaxCanariesPerGroup)
		cp.GroupPolicies[k] = p
	}
	if sc.Dimensions != nil {
		cp.Dimensions = &ScoringDimensionsCfg{
			Reliability: cloneBoolPtr(sc.Dimensions.Reliability),
			TTFT:        cloneBoolPtr(sc.Dimensions.TTFT),
			Latency:     cloneBoolPtr(sc.Dimensions.Latency),
			Stability:   cloneBoolPtr(sc.Dimensions.Stability),
			CacheRate:   cloneBoolPtr(sc.Dimensions.CacheRate),
		}
	}
	cp.Latency.AllowDurationFallback = cloneBoolPtr(sc.Latency.AllowDurationFallback)
	cp.Reliability.ExemptNonUpstream = cloneBoolPtr(sc.Reliability.ExemptNonUpstream)
	cp.TPS.Enabled = cloneBoolPtr(sc.TPS.Enabled)
	cp.TTFTPenalty.Enabled = cloneBoolPtr(sc.TTFTPenalty.Enabled)
	if sc.Curve.HeadTiers != nil {
		cp.Curve.HeadTiers = append([]PriorityTier(nil), sc.Curve.HeadTiers...)
	}
	if sc.V2 != nil {
		v2Copy := *sc.V2
		v2Copy.DefaultMinAvailableAccountsFloor = copySLA(sc.V2.DefaultMinAvailableAccountsFloor)
		v2Copy.DefaultMinAvailableConcurrencyFloor = copySLA(sc.V2.DefaultMinAvailableConcurrencyFloor)
		v2Copy.DefaultMinAvailableConcurrencyRatioPct = copySLA(sc.V2.DefaultMinAvailableConcurrencyRatioPct)
		v2Copy.CanaryEnabled = cloneBoolPtr(sc.V2.CanaryEnabled)
		v2Copy.TTFTCircuitBreakEnabled = cloneBoolPtr(sc.V2.TTFTCircuitBreakEnabled)
		v2Copy.TTFTCircuitBreakDisableSchedulable = cloneBoolPtr(sc.V2.TTFTCircuitBreakDisableSchedulable)
		v2Copy.ColdStartExploreEnabled = cloneBoolPtr(sc.V2.ColdStartExploreEnabled)
		cp.V2 = &v2Copy
	}
	if sc.Scheduling.PinnedAccountIDs != nil {
		cp.Scheduling.PinnedAccountIDs = append([]int64(nil), sc.Scheduling.PinnedAccountIDs...)
	} else {
		cp.Scheduling.PinnedAccountIDs = []int64{}
	}
	return cp
}

// EffectiveAlgorithmVersion resolves the scheduling algorithm version ("v2" default, "v1" rollback).
func (sc ScoringConfig) EffectiveAlgorithmVersion() string {
	switch strings.ToLower(strings.TrimSpace(sc.AlgorithmVersion)) {
	case AlgorithmVersionV1:
		return AlgorithmVersionV1
	default:
		return AlgorithmVersionV2
	}
}

// EffectiveV2 returns a sanitized copy of V2 config, automatically migrating legacy settings
// when V2 is absent in an older persisted account-quality.json.
func (sc ScoringConfig) EffectiveV2() ScoringV2Cfg {
	def := DefaultScoringV2Cfg()
	if sc.V2 == nil {
		out := def
		out.CanaryEnabled = BoolPtr(sc.AntiStarvation.Enabled)
		if sc.AntiStarvation.CooldownMinutes >= 5 && sc.AntiStarvation.CooldownMinutes <= 1440 {
			out.QuarantineWaitMinutes = sc.AntiStarvation.CooldownMinutes
		}
		if sc.AntiStarvation.AuthLockMinutes > 0 && sc.AntiStarvation.AuthLockMinutes <= 1440 {
			out.AuthLockMinutes = sc.AntiStarvation.AuthLockMinutes
		}
		return out
	}
	out := *sc.V2
	out.DefaultMinAvailableAccountsFloor = copySLA(sc.V2.DefaultMinAvailableAccountsFloor)
	if out.DefaultMinAvailableAccountsFloor == nil {
		out.DefaultMinAvailableAccountsFloor = def.DefaultMinAvailableAccountsFloor
	}
	out.DefaultMinAvailableConcurrencyFloor = copySLA(sc.V2.DefaultMinAvailableConcurrencyFloor)
	if out.DefaultMinAvailableConcurrencyFloor == nil {
		out.DefaultMinAvailableConcurrencyFloor = def.DefaultMinAvailableConcurrencyFloor
	}
	out.DefaultMinAvailableConcurrencyRatioPct = copySLA(sc.V2.DefaultMinAvailableConcurrencyRatioPct)
	if out.DefaultMinAvailableConcurrencyRatioPct == nil {
		out.DefaultMinAvailableConcurrencyRatioPct = def.DefaultMinAvailableConcurrencyRatioPct
	}
	out.CanaryEnabled = cloneBoolPtr(sc.V2.CanaryEnabled)
	if out.CanaryEnabled == nil {
		out.CanaryEnabled = BoolPtr(true)
	}
	out.TTFTCircuitBreakEnabled = cloneBoolPtr(sc.V2.TTFTCircuitBreakEnabled)
	if out.TTFTCircuitBreakEnabled == nil {
		out.TTFTCircuitBreakEnabled = BoolPtr(true)
	}
	out.TTFTCircuitBreakDisableSchedulable = cloneBoolPtr(sc.V2.TTFTCircuitBreakDisableSchedulable)
	if out.TTFTCircuitBreakDisableSchedulable == nil {
		out.TTFTCircuitBreakDisableSchedulable = BoolPtr(true)
	}
	out.ColdStartExploreEnabled = cloneBoolPtr(sc.V2.ColdStartExploreEnabled)
	if out.ColdStartExploreEnabled == nil {
		out.ColdStartExploreEnabled = BoolPtr(true)
	}
	if out.Tiers.Primary <= 0 {
		out.Tiers.Primary = def.Tiers.Primary
	}
	if out.Tiers.Secondary <= out.Tiers.Primary {
		out.Tiers.Secondary = def.Tiers.Secondary
	}
	if out.Tiers.Standby <= out.Tiers.Secondary {
		out.Tiers.Standby = def.Tiers.Standby
	}
	if out.Tiers.Degraded <= out.Tiers.Standby {
		out.Tiers.Degraded = def.Tiers.Degraded
	}
	if out.Tiers.Quarantine <= out.Tiers.Degraded {
		out.Tiers.Quarantine = def.Tiers.Quarantine
	}
	if out.Tiers.Dead <= out.Tiers.Quarantine {
		out.Tiers.Dead = def.Tiers.Dead
	}
	if out.Tiers.Dead > 1000 {
		out.Tiers.Dead = 1000
	}
	if math.IsNaN(out.HeadGapPoints) || math.IsInf(out.HeadGapPoints, 0) || out.HeadGapPoints <= 0 {
		out.HeadGapPoints = def.HeadGapPoints
	}
	if math.IsNaN(out.HeadMinScore) || math.IsInf(out.HeadMinScore, 0) || out.HeadMinScore <= 0 {
		out.HeadMinScore = def.HeadMinScore
	}
	if math.IsNaN(out.MinProvenSamples) || math.IsInf(out.MinProvenSamples, 0) || out.MinProvenSamples <= 0 {
		out.MinProvenSamples = def.MinProvenSamples
	}
	if math.IsNaN(out.TierHysteresisMargin) || math.IsInf(out.TierHysteresisMargin, 0) || out.TierHysteresisMargin < 0 {
		out.TierHysteresisMargin = def.TierHysteresisMargin
	}
	if out.DemoteConfirmTicks <= 0 {
		out.DemoteConfirmTicks = def.DemoteConfirmTicks
	}
	if out.PromoteConfirmTicks <= 0 {
		out.PromoteConfirmTicks = def.PromoteConfirmTicks
	}
	if out.MinHoldSeconds < 0 {
		out.MinHoldSeconds = def.MinHoldSeconds
	}
	if out.QuarantineWaitMinutes <= 0 {
		out.QuarantineWaitMinutes = def.QuarantineWaitMinutes
	}
	if out.CanaryDurationMinutes <= 0 {
		out.CanaryDurationMinutes = def.CanaryDurationMinutes
	}
	if out.CanaryBackoffBaseMinutes <= 0 {
		out.CanaryBackoffBaseMinutes = def.CanaryBackoffBaseMinutes
	}
	if out.MaxCanariesPerGroup <= 0 {
		out.MaxCanariesPerGroup = def.MaxCanariesPerGroup
	}
	if out.AuthLockMinutes < 0 {
		out.AuthLockMinutes = def.AuthLockMinutes
	}
	if out.TTFTCircuitBreakAvgMs <= 0 {
		out.TTFTCircuitBreakAvgMs = def.TTFTCircuitBreakAvgMs
	}
	if out.TTFTCircuitBreakMinSamples <= 0 {
		out.TTFTCircuitBreakMinSamples = def.TTFTCircuitBreakMinSamples
	}
	if out.TTFTCircuitBreakMinSlowCount <= 0 {
		out.TTFTCircuitBreakMinSlowCount = def.TTFTCircuitBreakMinSlowCount
	}
	if out.TTFTCircuitBreakMinSlowCount > out.TTFTCircuitBreakMinSamples {
		out.TTFTCircuitBreakMinSlowCount = out.TTFTCircuitBreakMinSamples
	}
	if out.TTFTCircuitBreakMinSpanSeconds <= 0 {
		out.TTFTCircuitBreakMinSpanSeconds = def.TTFTCircuitBreakMinSpanSeconds
	}
	if out.TTFTCircuitBreakConfirmTicks <= 0 {
		out.TTFTCircuitBreakConfirmTicks = def.TTFTCircuitBreakConfirmTicks
	}
	if out.TTFTCircuitBreakMaxGroupDisablePct <= 0 {
		out.TTFTCircuitBreakMaxGroupDisablePct = def.TTFTCircuitBreakMaxGroupDisablePct
	}
	if out.TTFTCircuitBreakMinutes <= 0 {
		out.TTFTCircuitBreakMinutes = def.TTFTCircuitBreakMinutes
	}
	if out.ExploreDurationMinutes <= 0 {
		out.ExploreDurationMinutes = def.ExploreDurationMinutes
	}
	if out.ExploreCooldownMinutes <= 0 {
		out.ExploreCooldownMinutes = def.ExploreCooldownMinutes
	}
	if out.ExploreMinSamples <= 0 {
		out.ExploreMinSamples = def.ExploreMinSamples
	}
	return out
}

// EffectiveDimensions resolves tri-state ScoringDimensionsCfg where nil classic dims default to true,
// nil cache_rate defaults to false (opt-in), and explicit boolean pointers are preserved.
func (sc ScoringConfig) EffectiveDimensions() ResolvedDimensions {
	res := ResolvedDimensions{
		Reliability: true,
		TTFT:        true,
		Latency:     true,
		Stability:   true,
		CacheRate:   false,
	}
	if sc.Dimensions == nil {
		return res
	}
	if sc.Dimensions.Reliability != nil {
		res.Reliability = *sc.Dimensions.Reliability
	}
	if sc.Dimensions.TTFT != nil {
		res.TTFT = *sc.Dimensions.TTFT
	}
	if sc.Dimensions.Latency != nil {
		res.Latency = *sc.Dimensions.Latency
	}
	if sc.Dimensions.Stability != nil {
		res.Stability = *sc.Dimensions.Stability
	}
	if sc.Dimensions.CacheRate != nil {
		res.CacheRate = *sc.Dimensions.CacheRate
	}
	return res
}

// EffectiveAllowDurationFallback resolves tri-state AllowDurationFallback (nil => true).
func (sc ScoringConfig) EffectiveAllowDurationFallback() bool {
	if sc.Latency.AllowDurationFallback == nil {
		return true
	}
	return *sc.Latency.AllowDurationFallback
}

// EffectiveMissingActiveDataPolicy returns a valid MissingActiveDataPolicy,
// falling back to MissingPolicyHoldPriority on empty or unrecognized values.
func (sc ScoringConfig) EffectiveMissingActiveDataPolicy() string {
	switch strings.ToLower(strings.TrimSpace(sc.Scheduling.MissingActiveDataPolicy)) {
	case MissingPolicyHoldPriority:
		return MissingPolicyHoldPriority
	case MissingPolicyFallbackPrior:
		return MissingPolicyFallbackPrior
	default:
		return MissingPolicyHoldPriority
	}
}

// ActiveDimensionIDs returns enabled dimension identifiers in canonical order:
// reliability, ttft, latency, stability, cache_rate.
func (sc ScoringConfig) ActiveDimensionIDs() []string {
	d := sc.EffectiveDimensions()
	out := make([]string, 0, 5)
	if d.Reliability {
		out = append(out, DimReliability)
	}
	if d.TTFT {
		out = append(out, DimTTFT)
	}
	if d.Latency {
		out = append(out, DimLatency)
	}
	if d.Stability {
		out = append(out, DimStability)
	}
	if d.CacheRate {
		out = append(out, DimCacheRate)
	}
	return out
}

// DisabledDimensionIDs returns disabled dimension identifiers in canonical order:
// reliability, ttft, latency, stability, cache_rate.
func (sc ScoringConfig) DisabledDimensionIDs() []string {
	d := sc.EffectiveDimensions()
	out := make([]string, 0, 5)
	if !d.Reliability {
		out = append(out, DimReliability)
	}
	if !d.TTFT {
		out = append(out, DimTTFT)
	}
	if !d.Latency {
		out = append(out, DimLatency)
	}
	if !d.Stability {
		out = append(out, DimStability)
	}
	if !d.CacheRate {
		out = append(out, DimCacheRate)
	}
	return out
}

// EffectiveNormalizedWeights normalizes configured weights across enabled dimensions only.
// If all enabled dimensions have zero weight, it falls back to default weight proportions among
// enabled dimensions; if all dimensions are disabled, it falls back to default 4-dimension weights
// with CacheRate = 0.
func (sc ScoringConfig) EffectiveNormalizedWeights() ScoringWeightsCfg {
	d := sc.EffectiveDimensions()
	if !d.Reliability && !d.TTFT && !d.Latency && !d.Stability && !d.CacheRate {
		def := DefaultScoringConfig().Weights
		def.CacheRate = 0
		return def
	}
	clean := func(v float64) float64 {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return 0
		}
		return v
	}
	var out ScoringWeightsCfg
	if d.Reliability {
		out.Reliability = clean(sc.Weights.Reliability)
	}
	if d.TTFT {
		out.TTFT = clean(sc.Weights.TTFT)
	}
	if d.Latency {
		out.Latency = clean(sc.Weights.Latency)
	}
	if d.Stability {
		out.Stability = clean(sc.Weights.Stability)
	}
	if d.CacheRate {
		out.CacheRate = clean(sc.Weights.CacheRate)
	}
	sum := out.Reliability + out.TTFT + out.Latency + out.Stability + out.CacheRate
	if sum <= 0 {
		def := DefaultScoringConfig().Weights
		if d.Reliability {
			out.Reliability = def.Reliability
		}
		if d.TTFT {
			out.TTFT = def.TTFT
		}
		if d.Latency {
			out.Latency = def.Latency
		}
		if d.Stability {
			out.Stability = def.Stability
		}
		if d.CacheRate {
			out.CacheRate = def.CacheRate
		}
		sum = out.Reliability + out.TTFT + out.Latency + out.Stability + out.CacheRate
	}
	if sum > 0 {
		out.Reliability /= sum
		out.TTFT /= sum
		out.Latency /= sum
		out.Stability /= sum
		out.CacheRate /= sum
	}
	return out
}

// EffectiveWeightsMap returns the normalized weights rounded to 4 decimal places keyed by dimension constants.
func (sc ScoringConfig) EffectiveWeightsMap() map[string]float64 {
	w := sc.EffectiveNormalizedWeights()
	round4 := func(v float64) float64 {
		return math.Round(v*10000.0) / 10000.0
	}
	return map[string]float64{
		DimReliability: round4(w.Reliability),
		DimTTFT:        round4(w.TTFT),
		DimLatency:     round4(w.Latency),
		DimStability:   round4(w.Stability),
		DimCacheRate:   round4(w.CacheRate),
	}
}

// DimensionProfile classifies the active dimension combination into a canonical profile name.
func (sc ScoringConfig) DimensionProfile() string {
	d := sc.EffectiveDimensions()
	switch {
	case d.Reliability && d.TTFT && d.Latency && d.Stability && d.CacheRate:
		return "all_with_cache"
	case d.Reliability && d.TTFT && d.Latency && d.Stability && !d.CacheRate:
		return "all"
	case d.Reliability && d.TTFT && !d.Latency && !d.Stability && d.CacheRate:
		return "cache_cost_priority"
	case !d.Reliability && !d.TTFT && !d.Latency && !d.Stability && d.CacheRate:
		return "cache_rate_only"
	case !d.Reliability && !d.TTFT && d.Latency && !d.Stability && !d.CacheRate:
		return "latency_only"
	case d.Reliability && !d.TTFT && d.Latency && !d.Stability && !d.CacheRate:
		return "latency_reliability"
	case d.Reliability && d.TTFT && !d.Latency && !d.Stability && !d.CacheRate:
		return "ttft_reliability"
	case d.Reliability && d.TTFT && !d.Latency && d.Stability && !d.CacheRate:
		return "ttft_reliability_stability"
	case d.Reliability && !d.TTFT && !d.Latency && !d.Stability && !d.CacheRate:
		return "reliability_only"
	case !d.Reliability && d.TTFT && !d.Latency && !d.Stability && !d.CacheRate:
		return "ttft_only"
	default:
		return "custom"
	}
}

// SchedulingControlDigest binds live writes to the evaluated settings. Pins
// are checked per account. Daily reporting does not control live scheduling.
func (sc ScoringConfig) SchedulingControlDigest() string {
	sc.Scheduling.PinnedAccountIDs = nil
	sc.Daily = DailyReportCfg{}
	data, err := json.Marshal(sc)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(append(data, sc.ScoringProfileHash()...))
	return hex.EncodeToString(sum[:])
}

// ScoringProfileHash returns a deterministic 12-hex-char SHA-256 fingerprint of the active
// dimensions, normalized weights, duration fallback toggle, missing-active-data policy,
// error exemption policy, reliability severity weights, optional cache_rate, TPS, and
// TTFT penalty scoring parameters, and algorithm version profile.
func (sc ScoringConfig) ScoringProfileHash() string {
	d := sc.EffectiveDimensions()
	active := sc.ActiveDimensionIDs()
	w := sc.EffectiveNormalizedWeights()
	wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor := sc.Reliability.EffectiveWeights()
	canonical := fmt.Sprintf(
		"dims=%s|w=%.4f,%.4f,%.4f,%.4f|dur_fb=%t|miss=%s|exempt=%t|rel_w=%.3f,%.3f,%.3f,%.3f,%.3f,%.3f,%.3f",
		strings.Join(active, ","),
		w.Reliability, w.TTFT, w.Latency, w.Stability,
		sc.EffectiveAllowDurationFallback(),
		sc.EffectiveMissingActiveDataPolicy(),
		sc.Reliability.EffectiveExemptNonUpstream(),
		wAuth, wTimeout, w5xx, w429, w4xx, wOther, recFactor,
	)
	if d.CacheRate {
		canonical += fmt.Sprintf(
			"|w_cache=%.4f|cache=%.2f,%.2f,%d,%d|cache_v=2",
			w.CacheRate,
			sc.CacheRate.GoodPct,
			sc.CacheRate.WarnPct,
			sc.CacheRate.MinInputTokens,
			sc.CacheRate.MinRequests,
		)
	}
	if sc.TPS.EffectiveEnabled() {
		warnTPS := sc.TPS.WarnTPS
		if math.IsNaN(warnTPS) || math.IsInf(warnTPS, 0) || warnTPS <= 0 {
			warnTPS = 25.0
		}
		maxPen := sc.TPS.MaxPenalty
		if math.IsNaN(maxPen) || math.IsInf(maxPen, 0) || maxPen < 0 {
			maxPen = 25.0
		}
		minSamp := sc.TPS.MinSamples
		if minSamp <= 0 {
			minSamp = 3
		}
		canonical += fmt.Sprintf("|tps=%.2f,%.2f,%d", warnTPS, maxPen, minSamp)
	}
	if d.TTFT && sc.TTFTPenalty.EffectiveEnabled() {
		canonical += fmt.Sprintf(
			"|ttft_pen=%d,%.2f,%d",
			sc.TTFTPenalty.EffectiveWarnMs(),
			sc.TTFTPenalty.EffectiveMaxPenalty(),
			sc.TTFTPenalty.EffectiveMinSamples(),
		)
	}
	if sc.EffectiveAlgorithmVersion() == AlgorithmVersionV2 {
		v2Eff := sc.EffectiveV2()
		canonical += fmt.Sprintf("|alg=v2.4|explore=%t", v2Eff.EffectiveColdStartExploreEnabled())
	}
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])[:12]
}

// AccountQualityConfig is the persisted plugin configuration (GET/PUT /config).
type AccountQualityConfig struct {
	ModelHealth                 *ModelHealthConfig `json:"model_health,omitempty"`
	FinOps                      *FinOpsConfig      `json:"finops,omitempty"`
	ConfigVersion               int64              `json:"config_version"`
	DefaultWindow               string             `json:"default_window"`
	AutoRefreshSeconds          int                `json:"auto_refresh_seconds"`
	IncludeRecoveredFailovers   bool               `json:"include_recovered_failovers"`
	AuthErrorImmediateUnhealthy bool               `json:"auth_error_immediate_unhealthy"`
	MinSampleCount              int                `json:"min_sample_count"`
	Thresholds                  Thresholds         `json:"thresholds"`
	Scoring                     *ScoringConfig     `json:"scoring,omitempty"`
}

// DefaultConfig returns the signed-off default configuration from docs/metrics-product-spec.md
// plus the incremental default scoring configuration.
func DefaultConfig() AccountQualityConfig {
	sc := DefaultScoringConfig()
	f := DefaultFinOpsConfig()
	mh := DefaultModelHealthConfig()
	return AccountQualityConfig{
		FinOps:                      &f,
		ModelHealth:                 &mh,
		ConfigVersion:               1,
		DefaultWindow:               "1h",
		AutoRefreshSeconds:          30,
		IncludeRecoveredFailovers:   true,
		AuthErrorImmediateUnhealthy: true,
		MinSampleCount:              8,
		Thresholds: Thresholds{
			TTFTP95GoodMs:    8000,
			TTFTP95WarnMs:    20000,
			ErrorRateGoodPct: 5.0,
			ErrorRateWarnPct: 15.0,
		},
		Scoring: &sc,
	}
}

// EffectiveScoring returns a deep copy of Scoring if present, or DefaultScoringConfig otherwise.
func (c AccountQualityConfig) EffectiveScoring() ScoringConfig {
	if c.Scoring == nil {
		return DefaultScoringConfig()
	}
	return c.Scoring.Clone()
}

// Clone returns a deep copy of AccountQualityConfig.
func (c AccountQualityConfig) Clone() AccountQualityConfig {
	cp := c
	f := c.EffectiveFinOps()
	cp.FinOps = &f
	mh := c.EffectiveModelHealth()
	cp.ModelHealth = &mh
	if c.Scoring != nil {
		sc := c.Scoring.Clone()
		cp.Scoring = &sc
	}
	return cp
}

// TierTransition describes a deferred move. AssignedTier retains its target semantics.
type TierTransition struct {
	Effective    string `json:"effective"`
	Target       string `json:"target"`
	Status       string `json:"status"`
	RemainingSec int64  `json:"remaining_sec,omitempty"`
	Progress     string `json:"progress,omitempty"`
}

// ScoreBreakdownLite carries compact per-dimension dynamic score breakdown inside AccountQualityMetric.
type ScoreBreakdownLite struct {
	Transition *TierTransition `json:"tier_transition,omitempty"`

	Reliability            float64  `json:"reliability"`
	TTFT                   float64  `json:"ttft"`
	Latency                float64  `json:"latency"`
	Stability              float64  `json:"stability"`
	CacheRate              float64  `json:"cache_rate"`
	ScoringCacheHitRatePct *float64 `json:"scoring_cache_hit_rate_pct,omitempty"`
	RawScore               float64  `json:"raw_score"`
	EMAScore               float64  `json:"ema_score"`
	Confidence             float64  `json:"confidence"`
	Penalty                float64  `json:"penalty"`
	TPSValue               *float64 `json:"tps_value,omitempty"`
	TPSPenalty             float64  `json:"tps_penalty,omitempty"`
	TTFTPenalty            float64  `json:"ttft_penalty,omitempty"`
	TTFTPenaltyAvgMs       *int     `json:"ttft_penalty_avg_ms,omitempty"`
	HealthState            string   `json:"health_state,omitempty"`
	AssignedTier           string   `json:"assigned_tier,omitempty"`
	ActiveDimensions       []string `json:"active_dimensions,omitempty"`
	DisabledDimensions     []string `json:"disabled_dimensions,omitempty"`
}

// ScoreEnricher optionally enriches batch metrics with live dynamic scores and projected priorities.
// Implemented by internal/scoring.Service via dependency inversion (zero import cycles).
type ScoreEnricher interface {
	EnrichBatch(
		ctx context.Context,
		metrics map[string]AccountQualityMetric,
		accounts map[int64]AccountRuntimeRow,
		now time.Time,
	) map[string]AccountQualityMetric
}

// BatchThresholds matches the thresholds block returned in /metrics/batch responses.
type BatchThresholds struct {
	MinSampleCount              int     `json:"min_sample_count"`
	AuthErrorImmediateUnhealthy bool    `json:"auth_error_immediate_unhealthy"`
	TTFTP95GoodMs               int     `json:"ttft_p95_good_ms"`
	TTFTP95WarnMs               int     `json:"ttft_p95_warn_ms"`
	ErrorRateGoodPct            float64 `json:"error_rate_good_pct"`
	ErrorRateWarnPct            float64 `json:"error_rate_warn_pct"`
	CacheRateGoodPct            float64 `json:"cache_rate_good_pct,omitempty"`
	CacheRateWarnPct            float64 `json:"cache_rate_warn_pct,omitempty"`
	CacheRateMinInputTokens     int64   `json:"cache_rate_min_input_tokens,omitempty"`
	TPSEnabled                  bool    `json:"tps_enabled"`
	TPSGood                     float64 `json:"tps_good,omitempty"`
	TPSWarn                     float64 `json:"tps_warn,omitempty"`
	TPSMaxPenalty               float64 `json:"tps_max_penalty,omitempty"`
	TPSMinSamples               int     `json:"tps_min_samples,omitempty"`
}

// DataCompleteness communicates whether ops_error_logs monitoring is enabled in Sub2API.
type DataCompleteness struct {
	OpsMonitoringEnabled bool   `json:"ops_monitoring_enabled"`
	Warning              string `json:"warning"`
}

// BatchMetricsRequest is the POST body for /api/plugins/account-quality/metrics/batch.
type BatchMetricsRequest struct {
	AccountIDs                []int64 `json:"account_ids"`
	Window                    string  `json:"window"`
	IncludeRecoveredFailovers *bool   `json:"include_recovered_failovers"`
}

// BatchMetricsResponse is the response data for /metrics/batch.
type BatchMetricsResponse struct {
	Window           string                          `json:"window"`
	WindowStart      string                          `json:"window_start"`
	WindowEnd        string                          `json:"window_end"`
	GeneratedAt      string                          `json:"generated_at"`
	CacheHit         bool                            `json:"cache_hit"`
	DataCompleteness DataCompleteness                `json:"data_completeness"`
	Thresholds       BatchThresholds                 `json:"thresholds"`
	Items            map[string]AccountQualityMetric `json:"items"`
}

// AccountQualityMetric represents the exact per-account quality telemetry contract.
type AccountQualityMetric struct {
	AuthLocked             bool    `json:"auth_locked,omitempty"`
	AuthLockRemainingSec   int64   `json:"auth_lock_remaining_sec,omitempty"`
	AuthLockUntil          *string `json:"auth_lock_until,omitempty"`
	LastAuthErrorAt        *string `json:"last_auth_error_at,omitempty"`
	AuthResetAt            *string `json:"auth_reset_at,omitempty"`
	CircuitBreakFailCount  int     `json:"circuit_break_fail_count,omitempty"`
	TTFTCBResetAt          *string `json:"ttft_cb_reset_at,omitempty"`
	ManualDrained          bool    `json:"manual_drained,omitempty"`
	ManualDrainedAt        *string `json:"manual_drained_at,omitempty"`
	ManualDrainReason      string  `json:"manual_drain_reason,omitempty"`
	PreDrainPriority       *int    `json:"pre_drain_priority,omitempty"`
	LastInterventionAction string  `json:"last_intervention_action,omitempty"`
	LastInterventionAt     *string `json:"last_intervention_at,omitempty"`
	Pinned                 bool    `json:"pinned,omitempty"`
	CircuitBrokenByPlugin  bool    `json:"circuit_broken_by_plugin,omitempty"`
	CircuitBreakResumeAt   *string `json:"circuit_break_resume_at,omitempty"`

	AccountID                int64               `json:"account_id"`
	HealthGrade              string              `json:"health_grade"`
	HealthScore              *int                `json:"health_score"`
	HealthReasons            []string            `json:"health_reasons"`
	TotalRequests            int64               `json:"total_requests"`
	SuccessCount             int64               `json:"success_count"`
	ErrorCount               int64               `json:"error_count"`
	RecoveredFailoverCount   int64               `json:"recovered_failover_count"`
	ClientVisibleErrorCount  int64               `json:"client_visible_error_count"`
	ErrorRatePct             *float64            `json:"error_rate_pct"`
	SuccessRatePct           *float64            `json:"success_rate_pct"`
	Error429Count            int64               `json:"error_429_count"`
	ErrorAuthCount           int64               `json:"error_auth_count"`
	Error5xxCount            int64               `json:"error_5xx_count"`
	ErrorTimeoutCount        int64               `json:"error_timeout_count"`
	ErrorOther4xxCount       int64               `json:"error_other_4xx_count"`
	ErrorOtherCount          int64               `json:"error_other_count"`
	ExemptErrorCount         int64               `json:"exempt_error_count"`
	TTFTSampleCount          int64               `json:"ttft_sample_count"`
	TTFTAvgMs                *int                `json:"ttft_avg_ms"`
	TTFTP50Ms                *int                `json:"ttft_p50_ms"`
	TTFTP95Ms                *int                `json:"ttft_p95_ms"`
	TTFTP99Ms                *int                `json:"ttft_p99_ms"`
	DurationP50Ms            *int                `json:"duration_p50_ms"`
	DurationP95Ms            *int                `json:"duration_p95_ms"`
	OutputTokens             int64               `json:"output_tokens"`
	TPSSampleCount           int64               `json:"tps_sample_count"`
	TPSAvg                   *float64            `json:"tps_avg"`
	TPSP50                   *float64            `json:"tps_p50"`
	TPSEffective             *float64            `json:"tps_effective"`
	TPSSource                string              `json:"tps_source,omitempty"`
	TPSPenalty               float64             `json:"tps_penalty,omitempty"`
	TTFTPenalty              float64             `json:"ttft_penalty,omitempty"`
	CacheHitRatePct          *float64            `json:"cache_hit_rate_pct"`
	CacheEligibleHitRatePct  *float64            `json:"cache_eligible_hit_rate_pct,omitempty"`
	CacheCreationRatePct     *float64            `json:"cache_creation_rate_pct,omitempty"`
	InputTokens              int64               `json:"input_tokens"`
	CacheReadTokens          int64               `json:"cache_read_tokens"`
	CacheCreationTokens      int64               `json:"cache_creation_tokens"`
	CacheTotalInputTokens    int64               `json:"cache_total_input_tokens"`
	CacheEligibleRequests    int64               `json:"cache_eligible_requests"`
	CacheEligibleInputTokens int64               `json:"cache_eligible_input_tokens"`
	CacheHitRequests         int64               `json:"cache_hit_requests,omitempty"`
	LastErrorAt              *string             `json:"last_error_at"`
	LastErrorAgeSec          *int64              `json:"last_error_age_sec"`
	LastErrorStatus          *int                `json:"last_error_status"`
	LastErrorType            string              `json:"last_error_type"`
	LastErrorRecovered       bool                `json:"last_error_recovered"`
	LastErrorSummary         string              `json:"last_error_summary"`
	AccountRuntimeStatus     string              `json:"account_runtime_status"`
	IsRateLimitedNow         bool                `json:"is_rate_limited_now"`
	IsOverloadedNow          bool                `json:"is_overloaded_now"`
	IsTempUnschedNow         bool                `json:"is_temp_unsched_now"`
	RuntimeRecoverAt         *string             `json:"runtime_recover_at"`
	CurrentPriority          *int                `json:"current_priority,omitempty"`
	DynamicScore             *float64            `json:"dynamic_score,omitempty"`
	ProjectedPriority        *int                `json:"projected_priority,omitempty"`
	PriorityDelta            *int                `json:"priority_delta,omitempty"`
	LatencyMsLatest          *int64              `json:"latency_ms_latest,omitempty"`
	LatencyMsAgeSec          *int64              `json:"latency_ms_age_sec,omitempty"`
	LatencySource            string              `json:"latency_source,omitempty"`
	ProbeRecommended         bool                `json:"probe_recommended,omitempty"`
	ScoreBreakdown           *ScoreBreakdownLite `json:"score_breakdown,omitempty"`
}

// AccountMeta holds live account metadata for the detail drawer.
type AccountMeta struct {
	ID                      int64   `json:"id"`
	Name                    string  `json:"name"`
	Platform                string  `json:"platform"`
	Type                    string  `json:"type"`
	Status                  string  `json:"status"`
	Priority                int     `json:"priority,omitempty"`
	Schedulable             bool    `json:"schedulable"`
	ErrorMessage            *string `json:"error_message"`
	RateLimitResetAt        *string `json:"rate_limit_reset_at"`
	OverloadUntil           *string `json:"overload_until"`
	TempUnschedulableUntil  *string `json:"temp_unschedulable_until"`
	TempUnschedulableReason *string `json:"temp_unschedulable_reason"`
	LastUsedAt              *string `json:"last_used_at"`
}

// TimeseriesPoint represents a single zero-filled bucket in the detail timeseries.
type TimeseriesPoint struct {
	Bucket                 string   `json:"bucket"`
	SuccessCount           int64    `json:"success_count"`
	ErrorCount             int64    `json:"error_count"`
	RecoveredFailoverCount int64    `json:"recovered_failover_count"`
	ErrorRatePct           *float64 `json:"error_rate_pct"`
	TTFTAvgMs              *int     `json:"ttft_avg_ms"`
	TTFTP50Ms              *int     `json:"ttft_p50_ms"`
	TTFTP95Ms              *int     `json:"ttft_p95_ms"`
	OutputTokens           int64    `json:"output_tokens"`
	TPSSampleCount         int64    `json:"tps_sample_count"`
	TPSAvg                 *float64 `json:"tps_avg"`
	TPSP50                 *float64 `json:"tps_p50"`
	CacheHitRatePct        *float64 `json:"cache_hit_rate_pct"`
	InputTokens            int64    `json:"input_tokens"`
	CacheReadTokens        int64    `json:"cache_read_tokens"`
	CacheCreationTokens    int64    `json:"cache_creation_tokens"`
	CacheTotalInputTokens  int64    `json:"cache_total_input_tokens"`
}

// ErrorBreakdownItem aggregates error counts by (category, status_code, error_type, exempt, exempt_reason).
type ErrorBreakdownItem struct {
	Category       string `json:"category"`
	StatusCode     int    `json:"status_code"`
	ErrorType      string `json:"error_type"`
	Count          int64  `json:"count"`
	RecoveredCount int64  `json:"recovered_count"`
	Exempt         bool   `json:"exempt,omitempty"`
	ExemptReason   string `json:"exempt_reason,omitempty"`
}

// ModelBreakdownItem aggregates quality metrics per model (up to 100).
type ModelBreakdownItem struct {
	VisibleErrorCount     int64    `json:"visible_error_count,omitempty"`
	RecoveredErrorCount   int64    `json:"recovered_error_count,omitempty"`
	Flags                 []string `json:"flags,omitempty"`
	Model                 string   `json:"model"`
	TotalRequests         int64    `json:"total_requests"`
	SuccessCount          int64    `json:"success_count"`
	ErrorCount            int64    `json:"error_count"`
	ErrorRatePct          *float64 `json:"error_rate_pct"`
	TTFTSampleCount       int64    `json:"ttft_sample_count"`
	TTFTAvgMs             *int     `json:"ttft_avg_ms"`
	TTFTP50Ms             *int     `json:"ttft_p50_ms"`
	TTFTP95Ms             *int     `json:"ttft_p95_ms"`
	OutputTokens          int64    `json:"output_tokens"`
	TPSSampleCount        int64    `json:"tps_sample_count"`
	TPSAvg                *float64 `json:"tps_avg"`
	TPSP50                *float64 `json:"tps_p50"`
	TPSEffective          *float64 `json:"tps_effective"`
	TPSSource             string   `json:"tps_source,omitempty"`
	CacheHitRatePct       *float64 `json:"cache_hit_rate_pct"`
	InputTokens           int64    `json:"input_tokens"`
	CacheReadTokens       int64    `json:"cache_read_tokens"`
	CacheCreationTokens   int64    `json:"cache_creation_tokens"`
	CacheTotalInputTokens int64    `json:"cache_total_input_tokens"`
	CacheEligibleRequests int64    `json:"cache_eligible_requests"`
}

// RecentErrorItem represents one recent error event (up to 20).
type RecentErrorItem struct {
	OccurredAt          string `json:"occurred_at"`
	RequestID           string `json:"request_id"`
	Model               string `json:"model"`
	StatusCode          int    `json:"status_code"`
	ErrorCategory       string `json:"error_category"`
	ErrorType           string `json:"error_type"`
	RecoveredByFailover bool   `json:"recovered_by_failover"`
	Exempt              bool   `json:"exempt,omitempty"`
	ExemptReason        string `json:"exempt_reason,omitempty"`
	Message             string `json:"message"`
}

// AccountDetailResponse is the response data for /accounts/:id/detail.
type AccountDetailResponse struct {
	Window           string               `json:"window"`
	WindowStart      string               `json:"window_start"`
	WindowEnd        string               `json:"window_end"`
	GeneratedAt      string               `json:"generated_at"`
	DataCompleteness DataCompleteness     `json:"data_completeness"`
	AccountMeta      AccountMeta          `json:"account_meta"`
	Summary          AccountQualityMetric `json:"summary"`
	Timeseries       []TimeseriesPoint    `json:"timeseries"`
	ErrorBreakdown   []ErrorBreakdownItem `json:"error_breakdown"`
	ModelBreakdown   []ModelBreakdownItem `json:"model_breakdown"`
	RecentErrors     []RecentErrorItem    `json:"recent_errors"`
}

type AntiNoiseV2Config struct {
	// 1. R9 模型撕裂 → T1 门禁
	ModelTearingT1GateEnabled         *bool   `json:"model_tearing_t1_gate_enabled,omitempty"`          // 默认 true
	ModelTearingMinReqs               int     `json:"model_tearing_min_reqs,omitempty"`                 // 默认 10, [1, 1000]
	ModelTearingMinRevenueSharePct    float64 `json:"model_tearing_min_revenue_share_pct,omitempty"`    // 默认 15.0, [1, 100]
	ModelTearingMinRequestSharePct    float64 `json:"model_tearing_min_request_share_pct,omitempty"`    // 默认 15.0, [1, 100]
	ModelTearingSevereRevenueSharePct float64 `json:"model_tearing_severe_revenue_share_pct,omitempty"` // 默认 50.0, [10, 100] (>= MinRevenueSharePct)

	// 2. 主力防饿死 2.0 (72h 优质记忆 + 延展 + 45m 无错冷却)
	ProvenGoodMemoryEnabled     *bool   `json:"proven_good_memory_enabled,omitempty"`     // 默认 true
	ProvenGoodMemoryHours       int     `json:"proven_good_memory_hours,omitempty"`       // 默认 72, [6, 336]
	ProvenGoodMinScore          float64 `json:"proven_good_min_score,omitempty"`          // 默认 85.0, [60, 99]
	ExploreIdleExtensionEnabled *bool   `json:"explore_idle_extension_enabled,omitempty"` // 默认 true
	ExploreIdleCooldownMinutes  int     `json:"explore_idle_cooldown_minutes,omitempty"`  // 默认 45, [10, 360]

	// 3. 多模型缓存同口径 & 低样本 & EMA 平滑
	CacheTokenWeightedBaselineEnabled *bool `json:"cache_token_weighted_baseline_enabled,omitempty"` // 默认 true
	CacheSmoothDampingEnabled         *bool `json:"cache_smooth_damping_enabled,omitempty"`          // 默认 true
	OnlineProvenMinSamples            int   `json:"online_proven_min_samples,omitempty"`             // 默认 5, [2, 50]
	RelativeTTFTMinSamples            int   `json:"relative_ttft_min_samples,omitempty"`             // 默认 3, [2, 30]
	EMAResetGapMinutes                int   `json:"ema_reset_gap_minutes,omitempty"`                 // 默认 120, [30, 720]

	// 4. 零流量僵尸探针阻尼
	ZeroTrafficProbeDampingEnabled *bool `json:"zero_traffic_probe_damping_enabled,omitempty"`  // 默认 true
	ZeroTrafficProbeMinHoldMinutes int   `json:"zero_traffic_probe_min_hold_minutes,omitempty"` // 默认 30, [10, 240]
	ZeroTrafficProbeConfirmTicks   int   `json:"zero_traffic_probe_confirm_ticks,omitempty"`    // 默认 3, [2, 10]
}

func (sc ScoringConfig) EffectiveAntiNoiseV2() AntiNoiseV2Config {
	var c AntiNoiseV2Config
	if sc.AntiNoiseV2 != nil {
		c = *sc.AntiNoiseV2
	}
	{
		v := c.EffectiveModelTearingT1GateEnabled()
		c.ModelTearingT1GateEnabled = &v
	}
	if c.ModelTearingMinReqs == 0 {
		c.ModelTearingMinReqs = 10
	}
	if c.ModelTearingMinRevenueSharePct == 0 {
		c.ModelTearingMinRevenueSharePct = 15
	}
	if c.ModelTearingMinRequestSharePct == 0 {
		c.ModelTearingMinRequestSharePct = 15
	}
	if c.ModelTearingSevereRevenueSharePct == 0 {
		c.ModelTearingSevereRevenueSharePct = 50
	}
	{
		v := c.EffectiveProvenGoodMemoryEnabled()
		c.ProvenGoodMemoryEnabled = &v
	}
	if c.ProvenGoodMemoryHours == 0 {
		c.ProvenGoodMemoryHours = 72
	}
	if c.ProvenGoodMinScore == 0 {
		c.ProvenGoodMinScore = 85
	}
	{
		v := c.EffectiveExploreIdleExtensionEnabled()
		c.ExploreIdleExtensionEnabled = &v
	}
	if c.ExploreIdleCooldownMinutes == 0 {
		c.ExploreIdleCooldownMinutes = 45
	}
	{
		v := c.EffectiveCacheTokenWeightedBaselineEnabled()
		c.CacheTokenWeightedBaselineEnabled = &v
	}
	{
		v := c.EffectiveCacheSmoothDampingEnabled()
		c.CacheSmoothDampingEnabled = &v
	}
	if c.OnlineProvenMinSamples == 0 {
		c.OnlineProvenMinSamples = 5
	}
	if c.RelativeTTFTMinSamples == 0 {
		c.RelativeTTFTMinSamples = 3
	}
	if c.EMAResetGapMinutes == 0 {
		c.EMAResetGapMinutes = 120
	}
	{
		v := c.EffectiveZeroTrafficProbeDampingEnabled()
		c.ZeroTrafficProbeDampingEnabled = &v
	}
	if c.ZeroTrafficProbeMinHoldMinutes == 0 {
		c.ZeroTrafficProbeMinHoldMinutes = 30
	}
	if c.ZeroTrafficProbeConfirmTicks == 0 {
		c.ZeroTrafficProbeConfirmTicks = 3
	}
	return c
}
func (c AntiNoiseV2Config) EffectiveModelTearingT1GateEnabled() bool {
	return c.ModelTearingT1GateEnabled == nil || *c.ModelTearingT1GateEnabled
}
func (c AntiNoiseV2Config) EffectiveProvenGoodMemoryEnabled() bool {
	return c.ProvenGoodMemoryEnabled == nil || *c.ProvenGoodMemoryEnabled
}
func (c AntiNoiseV2Config) EffectiveExploreIdleExtensionEnabled() bool {
	return c.ExploreIdleExtensionEnabled == nil || *c.ExploreIdleExtensionEnabled
}
func (c AntiNoiseV2Config) EffectiveCacheTokenWeightedBaselineEnabled() bool {
	return c.CacheTokenWeightedBaselineEnabled == nil || *c.CacheTokenWeightedBaselineEnabled
}
func (c AntiNoiseV2Config) EffectiveCacheSmoothDampingEnabled() bool {
	return c.CacheSmoothDampingEnabled == nil || *c.CacheSmoothDampingEnabled
}
func (c AntiNoiseV2Config) EffectiveZeroTrafficProbeDampingEnabled() bool {
	return c.ZeroTrafficProbeDampingEnabled == nil || *c.ZeroTrafficProbeDampingEnabled
}
