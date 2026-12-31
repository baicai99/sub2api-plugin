package telemetry

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxPinnedAccountIDs caps the number of pinned account IDs persisted in config.
	MaxPinnedAccountIDs = 500
)

// PresetScoringConfig returns one of the signed-off operational presets
// ("balanced", "aggressive", "conservative").
func PresetScoringConfig(preset string) (ScoringConfig, bool) {
	sc := DefaultScoringConfig()
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "balanced":
		sc.Preset = "balanced"
		return sc, true
	case "aggressive":
		sc.Preset = "aggressive"
		sc.EMA.AlphaDown = 0.70
		sc.EMA.AlphaUp = 0.20
		sc.Reliability.BayesK = 5.0
		sc.Curve.HeadScoreThreshold = 82.0
		sc.Curve.HeadPriorityCeil = 15
		sc.Curve.TailSteepness = 2.8
		sc.Curve.HeadTiers = []PriorityTier{
			{MinScore: 93.0, Priority: 1},
			{MinScore: 87.0, Priority: 5},
			{MinScore: 82.0, Priority: 12},
		}
		sc.Hysteresis.MinPriorityDelta = 3
		sc.Hysteresis.CooldownSeconds = 180
		sc.Hysteresis.MaxStepUp = 200
		if sc.V2 != nil {
			sc.V2.HeadGapPoints = 3.0
			sc.V2.HeadMinScore = 78.0
			sc.V2.TierHysteresisMargin = 2.0
			sc.V2.DemoteConfirmTicks = 1
			sc.V2.PromoteConfirmTicks = 4
			sc.V2.MinHoldSeconds = 300
		}
		return sc, true
	case "conservative":
		sc.Preset = "conservative"
		sc.EMA.AlphaDown = 0.40
		sc.EMA.AlphaUp = 0.30
		sc.Reliability.BayesK = 12.0
		sc.Curve.HeadScoreThreshold = 76.0
		sc.Curve.HeadPriorityCeil = 25
		sc.Curve.TailSteepness = 2.0
		sc.Curve.HeadTiers = []PriorityTier{
			{MinScore: 90.0, Priority: 1},
			{MinScore: 83.0, Priority: 8},
			{MinScore: 76.0, Priority: 20},
		}
		sc.Hysteresis.MinPriorityDelta = 10
		sc.Hysteresis.CooldownSeconds = 600
		sc.Hysteresis.MaxStepUp = 100
		if sc.V2 != nil {
			sc.V2.HeadGapPoints = 4.5
			sc.V2.HeadMinScore = 72.0
			sc.V2.TierHysteresisMargin = 3.5
			sc.V2.DemoteConfirmTicks = 3
			sc.V2.PromoteConfirmTicks = 6
			sc.V2.MinHoldSeconds = 900
		}
		return sc, true
	default:
		return ScoringConfig{}, false
	}
}

func isInvalidFloat(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0)
}

// ValidatePriorityCurve validates PriorityCurveCfg bounds for both config save and live curve preview.
func ValidatePriorityCurve(c PriorityCurveCfg) error {
	switch c.Type {
	case "head_cluster_tail_spread", "power", "sigmoid":
	default:
		return fmt.Errorf("scoring.curve.type must be head_cluster_tail_spread, power, or sigmoid (got %q)", c.Type)
	}
	if c.PriorityMin < 1 || c.PriorityMin > 999 {
		return fmt.Errorf("scoring.curve.priority_min must be between 1 and 999 (got %d)", c.PriorityMin)
	}
	if c.PriorityMax < 2 || c.PriorityMax > 1000 {
		return fmt.Errorf("scoring.curve.priority_max must be between 2 and 1000 (got %d)", c.PriorityMax)
	}
	if c.PriorityMin >= c.PriorityMax {
		return fmt.Errorf("scoring.curve.priority_min (%d) must be strictly less than priority_max (%d)", c.PriorityMin, c.PriorityMax)
	}
	if isInvalidFloat(c.HeadScoreThreshold) || c.HeadScoreThreshold <= 0 || c.HeadScoreThreshold >= 100 {
		return fmt.Errorf("scoring.curve.head_score_threshold must be strictly between 0 and 100")
	}
	if c.HeadPriorityCeil <= c.PriorityMin || c.HeadPriorityCeil >= c.PriorityMax {
		return fmt.Errorf("scoring.curve.head_priority_ceil (%d) must be strictly between priority_min (%d) and priority_max (%d)",
			c.HeadPriorityCeil, c.PriorityMin, c.PriorityMax)
	}
	if isInvalidFloat(c.HeadExponent) || c.HeadExponent < 0.5 || c.HeadExponent > 4.0 {
		return fmt.Errorf("scoring.curve.head_exponent must be between 0.5 and 4.0")
	}
	if isInvalidFloat(c.TailSteepness) || c.TailSteepness < 1.0 || c.TailSteepness > 5.0 {
		return fmt.Errorf("scoring.curve.tail_steepness must be between 1.0 and 5.0")
	}
	switch c.HeadBucketMode {
	case "tiered", "continuous":
	default:
		return fmt.Errorf("scoring.curve.head_bucket_mode must be tiered or continuous (got %q)", c.HeadBucketMode)
	}
	if isInvalidFloat(c.HeadTierHysteresis) || c.HeadTierHysteresis < 0 || c.HeadTierHysteresis > 10 {
		return fmt.Errorf("scoring.curve.head_tier_hysteresis must be between 0 and 10")
	}
	for i, tier := range c.HeadTiers {
		if isInvalidFloat(tier.MinScore) || tier.MinScore < 0 || tier.MinScore > 100 {
			return fmt.Errorf("scoring.curve.head_tiers[%d].min_score must be between 0 and 100", i)
		}
		if tier.Priority < c.PriorityMin || tier.Priority > c.PriorityMax {
			return fmt.Errorf("scoring.curve.head_tiers[%d].priority must be between %d and %d", i, c.PriorityMin, c.PriorityMax)
		}
	}
	return nil
}

// ValidateAntiNoiseV2Config validates a fully overlaid draft before normalization.
func ValidateAntiNoiseV2Config(c AntiNoiseV2Config) error {
	if !(c.ModelTearingMinReqs >= 1 && c.ModelTearingMinReqs <= 1000) {
		return fmt.Errorf("anti_noise_v2.model_tearing_min_reqs must be in [1,1000]")
	}
	if !(c.ModelTearingMinRevenueSharePct >= 1 && c.ModelTearingMinRevenueSharePct <= 100) {
		return fmt.Errorf("anti_noise_v2.model_tearing_min_revenue_share_pct must be in [1,100]")
	}
	if !(c.ModelTearingMinRequestSharePct >= 1 && c.ModelTearingMinRequestSharePct <= 100) {
		return fmt.Errorf("anti_noise_v2.model_tearing_min_request_share_pct must be in [1,100]")
	}
	if !(c.ModelTearingSevereRevenueSharePct >= 10 && c.ModelTearingSevereRevenueSharePct <= 100) {
		return fmt.Errorf("anti_noise_v2.model_tearing_severe_revenue_share_pct must be in [10,100]")
	}
	if !(c.ProvenGoodMemoryHours >= 6 && c.ProvenGoodMemoryHours <= 336) {
		return fmt.Errorf("anti_noise_v2.proven_good_memory_hours must be in [6,336]")
	}
	if !(c.ProvenGoodMinScore >= 60 && c.ProvenGoodMinScore <= 99) {
		return fmt.Errorf("anti_noise_v2.proven_good_min_score must be in [60,99]")
	}
	if !(c.ExploreIdleCooldownMinutes >= 10 && c.ExploreIdleCooldownMinutes <= 360) {
		return fmt.Errorf("anti_noise_v2.explore_idle_cooldown_minutes must be in [10,360]")
	}
	if !(c.OnlineProvenMinSamples >= 2 && c.OnlineProvenMinSamples <= 50) {
		return fmt.Errorf("anti_noise_v2.online_proven_min_samples must be in [2,50]")
	}
	if !(c.RelativeTTFTMinSamples >= 2 && c.RelativeTTFTMinSamples <= 30) {
		return fmt.Errorf("anti_noise_v2.relative_ttft_min_samples must be in [2,30]")
	}
	if !(c.EMAResetGapMinutes >= 30 && c.EMAResetGapMinutes <= 720) {
		return fmt.Errorf("anti_noise_v2.ema_reset_gap_minutes must be in [30,720]")
	}
	if !(c.ZeroTrafficProbeMinHoldMinutes >= 10 && c.ZeroTrafficProbeMinHoldMinutes <= 240) {
		return fmt.Errorf("anti_noise_v2.zero_traffic_probe_min_hold_minutes must be in [10,240]")
	}
	if !(c.ZeroTrafficProbeConfirmTicks >= 2 && c.ZeroTrafficProbeConfirmTicks <= 10) {
		return fmt.Errorf("anti_noise_v2.zero_traffic_probe_confirm_ticks must be in [2,10]")
	}
	if c.ModelTearingSevereRevenueSharePct < c.ModelTearingMinRevenueSharePct {
		return fmt.Errorf("anti_noise_v2 severe revenue share below minimum")
	}
	return nil
}

// ValidateScoringConfig enforces mathematical and operational safety bounds.
func ValidateScoringConfig(sc ScoringConfig) error {
	if e := ValidateAntiNoiseV2Config(sc.EffectiveAntiNoiseV2()); e != nil {
		return e
	}
	if err := ValidateGroupPolicies(sc.GroupPolicies); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(sc.AlgorithmVersion)) {
	case "", AlgorithmVersionV1, AlgorithmVersionV2:
	default:
		return fmt.Errorf("scoring.algorithm_version must be v2 or v1 (got %q)", sc.AlgorithmVersion)
	}
	switch sc.Preset {
	case "balanced", "aggressive", "conservative", "custom":
	default:
		return fmt.Errorf("scoring.preset must be balanced, aggressive, conservative, or custom (got %q)", sc.Preset)
	}

	// Dimensions (at least one enabled across all 5 dimensions)
	dims := sc.EffectiveDimensions()
	enabledCount := 0
	if dims.Reliability {
		enabledCount++
	}
	if dims.TTFT {
		enabledCount++
	}
	if dims.Latency {
		enabledCount++
	}
	if dims.Stability {
		enabledCount++
	}
	if dims.CacheRate {
		enabledCount++
	}
	if enabledCount == 0 {
		return fmt.Errorf("scoring.dimensions must enable at least one dimension")
	}

	// Weights (each in [0, 1]; enabled sum >= 0.01; relative weights are normalized at runtime)
	w := sc.Weights
	for name, val := range map[string]float64{
		"reliability": w.Reliability,
		"ttft":        w.TTFT,
		"latency":     w.Latency,
		"stability":   w.Stability,
		"cache_rate":  w.CacheRate,
	} {
		if isInvalidFloat(val) || val < 0 || val > 1 {
			return fmt.Errorf("scoring.weights.%s must be between 0 and 1", name)
		}
	}
	enabledSum := 0.0
	if dims.Reliability {
		enabledSum += w.Reliability
	}
	if dims.TTFT {
		enabledSum += w.TTFT
	}
	if dims.Latency {
		enabledSum += w.Latency
	}
	if dims.Stability {
		enabledSum += w.Stability
	}
	if dims.CacheRate {
		enabledSum += w.CacheRate
	}
	if enabledSum < 0.01 {
		return fmt.Errorf("scoring.weights enabled dimensions must sum to >= 0.01, got %.4f", enabledSum)
	}

	// Cache rate thresholds and sample guards
	cr := sc.CacheRate
	if isInvalidFloat(cr.GoodPct) || cr.GoodPct <= 0 || cr.GoodPct > 100 {
		return fmt.Errorf("scoring.cache_rate.good_pct must be in (0, 100]")
	}
	if isInvalidFloat(cr.WarnPct) || cr.WarnPct < 0 || cr.WarnPct >= cr.GoodPct {
		return fmt.Errorf("scoring.cache_rate.warn_pct must be >= 0 and strictly less than good_pct")
	}
	if cr.MinInputTokens < 0 || cr.MinInputTokens > 100000000 {
		return fmt.Errorf("scoring.cache_rate.min_input_tokens must be between 0 and 100000000")
	}
	if cr.MinRequests < 1 || cr.MinRequests > 1000 {
		return fmt.Errorf("scoring.cache_rate.min_requests must be between 1 and 1000")
	}

	// Output throughput (TPS) thresholds & penalty bounds
	tps := sc.TPS
	if isInvalidFloat(tps.GoodTPS) || tps.GoodTPS <= 0 || tps.GoodTPS > TPSMaxSanityCap {
		return fmt.Errorf("scoring.tps.good_tps must be in (0, %.0f]", TPSMaxSanityCap)
	}
	if isInvalidFloat(tps.WarnTPS) || tps.WarnTPS <= 0 || tps.WarnTPS > tps.GoodTPS {
		return fmt.Errorf("scoring.tps.warn_tps must be > 0 and <= good_tps")
	}
	if isInvalidFloat(tps.MaxPenalty) || tps.MaxPenalty < 0 || tps.MaxPenalty > 50 {
		return fmt.Errorf("scoring.tps.max_penalty must be between 0 and 50")
	}
	if tps.MinSamples < 1 || tps.MinSamples > 100 {
		return fmt.Errorf("scoring.tps.min_samples must be between 1 and 100")
	}

	// Absolute high-TTFT Avg penalty bounds (>10s mandatory deduction)
	tp := sc.TTFTPenalty
	if tp.WarnMs != 0 && (tp.WarnMs < 2000 || tp.WarnMs > 60000) {
		return fmt.Errorf("scoring.ttft_penalty.warn_ms must be between 2000 and 60000")
	}
	if isInvalidFloat(tp.MaxPenalty) || tp.MaxPenalty < 0 || tp.MaxPenalty > 60 {
		return fmt.Errorf("scoring.ttft_penalty.max_penalty must be between 0 and 60")
	}
	if tp.MinSamples != 0 && (tp.MinSamples < 1 || tp.MinSamples > 100) {
		return fmt.Errorf("scoring.ttft_penalty.min_samples must be between 1 and 100")
	}

	// Windows
	win := sc.Windows
	if win.ShortMinutes < 1 || win.ShortMinutes > 120 {
		return fmt.Errorf("scoring.windows.short_minutes must be between 1 and 120")
	}
	if win.MediumMinutes <= win.ShortMinutes || win.MediumMinutes > 720 {
		return fmt.Errorf("scoring.windows.medium_minutes must be greater than short_minutes and <= 720")
	}
	if win.LongMinutes <= win.MediumMinutes || win.LongMinutes > 10080 {
		return fmt.Errorf("scoring.windows.long_minutes must be greater than medium_minutes and <= 10080")
	}
	for name, val := range map[string]float64{
		"short_weight":  win.ShortWeight,
		"medium_weight": win.MediumWeight,
		"long_weight":   win.LongWeight,
	} {
		if isInvalidFloat(val) || val < 0 || val > 1 {
			return fmt.Errorf("scoring.windows.%s must be between 0 and 1", name)
		}
	}
	winSum := win.ShortWeight + win.MediumWeight + win.LongWeight
	if math.Abs(winSum-1.0) > 0.01 {
		return fmt.Errorf("scoring.windows weights must sum to 1.0 (±0.01), got %.4f", winSum)
	}
	if isInvalidFloat(win.WindowDampK) || win.WindowDampK < 0 || win.WindowDampK > 100 {
		return fmt.Errorf("scoring.windows.window_damp_k must be between 0 and 100")
	}

	// Latency
	lat := sc.Latency
	if lat.GoodMs < 50 || lat.GoodMs > 60000 {
		return fmt.Errorf("scoring.latency.good_ms must be between 50 and 60000")
	}
	if lat.WarnMs <= lat.GoodMs || lat.WarnMs > 180000 {
		return fmt.Errorf("scoring.latency.warn_ms must be greater than good_ms and <= 180000")
	}
	if isInvalidFloat(lat.HalfLifeHours) || lat.HalfLifeHours <= 0 || lat.HalfLifeHours > 168 {
		return fmt.Errorf("scoring.latency.half_life_hours must be in (0, 168]")
	}
	if isInvalidFloat(lat.MaxAgeHours) || lat.MaxAgeHours < lat.HalfLifeHours || lat.MaxAgeHours > 720 {
		return fmt.Errorf("scoring.latency.max_age_hours must be >= half_life_hours and <= 720")
	}
	if isInvalidFloat(lat.FailCapNonAuth) || lat.FailCapNonAuth < 0 || lat.FailCapNonAuth > 100 {
		return fmt.Errorf("scoring.latency.fail_cap_non_auth must be between 0 and 100")
	}
	if isInvalidFloat(lat.FailCapAuth) || lat.FailCapAuth < 0 || lat.FailCapAuth > 100 {
		return fmt.Errorf("scoring.latency.fail_cap_auth must be between 0 and 100")
	}
	if isInvalidFloat(lat.FailRecentHours) || lat.FailRecentHours <= 0 || lat.FailRecentHours > 48 {
		return fmt.Errorf("scoring.latency.fail_recent_hours must be in (0, 48]")
	}
	if lat.OnlineRecoverySuccesses < 1 || lat.OnlineRecoverySuccesses > 50 {
		return fmt.Errorf("scoring.latency.online_recovery_successes must be between 1 and 50")
	}
	if lat.DurationGoodMs < 100 || lat.DurationWarnMs <= lat.DurationGoodMs || lat.DurationWarnMs > 300000 {
		return fmt.Errorf("scoring.latency duration_good_ms/duration_warn_ms bounds invalid")
	}
	if isInvalidFloat(lat.ProbeBayesK) || (lat.ProbeBayesK != 0 && (lat.ProbeBayesK < 0.01 || lat.ProbeBayesK > 20.0)) {
		return fmt.Errorf("scoring.latency.probe_bayes_k must be 0 or between 0.01 and 20.0")
	}

	// Reliability
	rel := sc.Reliability
	if isInvalidFloat(rel.PriorScore) || rel.PriorScore < 0 || rel.PriorScore > 100 {
		return fmt.Errorf("scoring.reliability.prior_score must be between 0 and 100")
	}
	if isInvalidFloat(rel.BayesK) || rel.BayesK < 0 || rel.BayesK > 200 {
		return fmt.Errorf("scoring.reliability.bayes_k must be between 0 and 200")
	}
	for name, val := range map[string]float64{
		"weight_auth":    rel.WeightAuth,
		"weight_timeout": rel.WeightTimeout,
		"weight_5xx":     rel.Weight5xx,
		"weight_429":     rel.Weight429,
		"weight_4xx":     rel.Weight4xx,
		"weight_other":   rel.WeightOther,
	} {
		if isInvalidFloat(val) || val < 0 || val > 20 {
			return fmt.Errorf("scoring.reliability.%s must be between 0 and 20", name)
		}
	}
	if isInvalidFloat(rel.RecoveredFailoverFactor) || rel.RecoveredFailoverFactor < 0 || rel.RecoveredFailoverFactor > 1 {
		return fmt.Errorf("scoring.reliability.recovered_failover_factor must be between 0 and 1")
	}

	// EMA
	if isInvalidFloat(sc.EMA.AlphaUp) || sc.EMA.AlphaUp <= 0 || sc.EMA.AlphaUp > 1 {
		return fmt.Errorf("scoring.ema.alpha_up must be in (0, 1]")
	}
	if isInvalidFloat(sc.EMA.AlphaDown) || sc.EMA.AlphaDown <= 0 || sc.EMA.AlphaDown > 1 {
		return fmt.Errorf("scoring.ema.alpha_down must be in (0, 1]")
	}
	if sc.EMA.ResetGapMinutes < 1 || sc.EMA.ResetGapMinutes > 1440 {
		return fmt.Errorf("scoring.ema.reset_gap_minutes must be between 1 and 1440")
	}

	// Curve
	if err := ValidatePriorityCurve(sc.Curve); err != nil {
		return err
	}

	// Hysteresis
	h := sc.Hysteresis
	if isInvalidFloat(h.MinScoreDelta) || h.MinScoreDelta < 0 || h.MinScoreDelta > 50 {
		return fmt.Errorf("scoring.hysteresis.min_score_delta must be between 0 and 50")
	}
	if h.MinPriorityDelta < 0 || h.MinPriorityDelta > 500 {
		return fmt.Errorf("scoring.hysteresis.min_priority_delta must be between 0 and 500")
	}
	if h.CooldownSeconds < 0 || h.CooldownSeconds > 86400 {
		return fmt.Errorf("scoring.hysteresis.cooldown_seconds must be between 0 and 86400")
	}
	if h.MaxStepUp < 1 || h.MaxStepUp > 1000 {
		return fmt.Errorf("scoring.hysteresis.max_step_up must be between 1 and 1000")
	}
	if isInvalidFloat(h.EmergencyDropDelta) || h.EmergencyDropDelta < 5 || h.EmergencyDropDelta > 100 {
		return fmt.Errorf("scoring.hysteresis.emergency_drop_delta must be between 5 and 100")
	}

	// Anti-starvation
	as := sc.AntiStarvation
	if as.DemotedPriorityThreshold < sc.Curve.PriorityMin || as.DemotedPriorityThreshold > sc.Curve.PriorityMax {
		return fmt.Errorf("scoring.anti_starvation.demoted_priority_threshold must be within [%d, %d]",
			sc.Curve.PriorityMin, sc.Curve.PriorityMax)
	}
	if as.CooldownMinutes < 1 || as.CooldownMinutes > 1440 {
		return fmt.Errorf("scoring.anti_starvation.cooldown_minutes must be between 1 and 1440")
	}
	if as.ProbePriority < sc.Curve.PriorityMin || as.ProbePriority > sc.Curve.PriorityMax {
		return fmt.Errorf("scoring.anti_starvation.probe_priority must be within [%d, %d]",
			sc.Curve.PriorityMin, sc.Curve.PriorityMax)
	}
	if as.ProbeBudgetPerHour < 0 || as.ProbeBudgetPerHour > 100 {
		return fmt.Errorf("scoring.anti_starvation.probe_budget_per_hour must be between 0 and 100")
	}
	if as.AuthLockMinutes < 0 || as.AuthLockMinutes > 1440 {
		return fmt.Errorf("scoring.anti_starvation.auth_lock_minutes must be between 0 and 1440")
	}
	if as.ProbeCooldownHours < 1 || as.ProbeCooldownHours > 168 {
		return fmt.Errorf("scoring.anti_starvation.probe_cooldown_hours must be between 1 and 168")
	}

	// Engine v2 discrete tier & anti-flap bounds
	if sc.V2 != nil {
		if err := ValidateScoringV2Config(*sc.V2); err != nil {
			return err
		}
	}

	// Scheduling sync
	switch sc.Scheduling.Mode {
	case "dry_run", "auto":
	default:
		return fmt.Errorf("scoring.scheduling.mode must be dry_run or auto (got %q)", sc.Scheduling.Mode)
	}
	if sc.Scheduling.IntervalSeconds < 15 || sc.Scheduling.IntervalSeconds > 3600 {
		return fmt.Errorf("scoring.scheduling.interval_seconds must be between 15 and 3600")
	}
	if sc.Scheduling.MaxChangesPerRun < 1 || sc.Scheduling.MaxChangesPerRun > 500 {
		return fmt.Errorf("scoring.scheduling.max_changes_per_run must be between 1 and 500")
	}
	switch strings.ToLower(strings.TrimSpace(sc.Scheduling.MissingActiveDataPolicy)) {
	case "", MissingPolicyHoldPriority, MissingPolicyFallbackPrior:
	default:
		return fmt.Errorf("scoring.scheduling.missing_active_data_policy must be hold_priority or fallback_prior (got %q)",
			sc.Scheduling.MissingActiveDataPolicy)
	}
	if len(sc.Scheduling.PinnedAccountIDs) > MaxPinnedAccountIDs {
		return fmt.Errorf("scoring.scheduling.pinned_account_ids exceeds maximum limit of %d (got %d)",
			MaxPinnedAccountIDs, len(sc.Scheduling.PinnedAccountIDs))
	}

	// Daily report
	d := sc.Daily
	if strings.TrimSpace(d.DefaultTimezone) == "" {
		return fmt.Errorf("scoring.daily.default_timezone must not be empty")
	}
	if _, err := time.LoadLocation(d.DefaultTimezone); err != nil {
		return fmt.Errorf("scoring.daily.default_timezone %q invalid: %w", d.DefaultTimezone, err)
	}
	if d.RetentionDays < 1 || d.RetentionDays > 365 {
		return fmt.Errorf("scoring.daily.retention_days must be between 1 and 365")
	}
	if d.TodayCacheTTLSeconds < 10 || d.TodayCacheTTLSeconds > 3600 {
		return fmt.Errorf("scoring.daily.today_cache_ttl_seconds must be between 10 and 3600")
	}
	if d.MinRequestsForDecision < 1 || d.MinRequestsForDecision > 10000 {
		return fmt.Errorf("scoring.daily.min_requests_for_decision must be between 1 and 10000")
	}
	if d.StrongTopupMinRequests < d.MinRequestsForDecision || d.StrongTopupMinRequests > 100000 {
		return fmt.Errorf("scoring.daily.strong_topup_min_requests must be >= min_requests_for_decision and <= 100000")
	}
	if d.PeakMinRequests < 1 || d.PeakMinRequests > 10000 {
		return fmt.Errorf("scoring.daily.peak_min_requests must be between 1 and 10000")
	}

	return nil
}

// ValidateScoringV2Config enforces strict bounds for Engine v2 discrete tiers, dwell control, and canary probing.
func ValidateScoringV2Config(v ScoringV2Cfg) error {
	if outside(v.DefaultMinAvailableAccountsFloor, 1, 100) || outside(v.DefaultMinAvailableConcurrencyFloor, 0, 100000) || outside(v.DefaultMinAvailableConcurrencyRatioPct, 0, 95) {
		return fmt.Errorf("invalid global SLA floors")
	}
	t := v.Tiers
	if t.Primary < 1 || t.Dead > 1000 {
		return fmt.Errorf("scoring.v2.tiers priorities must lie within [1, 1000]")
	}
	if !(t.Primary < t.Secondary && t.Secondary < t.Standby && t.Standby < t.Degraded && t.Degraded < t.Quarantine && t.Quarantine < t.Dead) {
		return fmt.Errorf("scoring.v2.tiers must be strictly ascending: primary(%d) < secondary(%d) < standby(%d) < degraded(%d) < quarantine(%d) < dead(%d)",
			t.Primary, t.Secondary, t.Standby, t.Degraded, t.Quarantine, t.Dead)
	}
	if isInvalidFloat(v.HeadGapPoints) || v.HeadGapPoints < 1 || v.HeadGapPoints > 25 {
		return fmt.Errorf("scoring.v2.head_gap_points must be between 1 and 25")
	}
	if isInvalidFloat(v.HeadMinScore) || v.HeadMinScore < 50 || v.HeadMinScore > 98 {
		return fmt.Errorf("scoring.v2.head_min_score must be between 50 and 98")
	}
	if isInvalidFloat(v.MinProvenSamples) || v.MinProvenSamples < 1 || v.MinProvenSamples > 100 {
		return fmt.Errorf("scoring.v2.min_proven_samples must be between 1 and 100")
	}
	if isInvalidFloat(v.TierHysteresisMargin) || v.TierHysteresisMargin < 0 || v.TierHysteresisMargin > 15 {
		return fmt.Errorf("scoring.v2.tier_hysteresis_margin must be between 0 and 15")
	}
	if v.DemoteConfirmTicks < 1 || v.DemoteConfirmTicks > 20 {
		return fmt.Errorf("scoring.v2.demote_confirm_ticks must be between 1 and 20")
	}
	if v.PromoteConfirmTicks < 1 || v.PromoteConfirmTicks > 30 {
		return fmt.Errorf("scoring.v2.promote_confirm_ticks must be between 1 and 30")
	}
	if v.MinHoldSeconds < 0 || v.MinHoldSeconds > 86400 {
		return fmt.Errorf("scoring.v2.min_hold_seconds must be between 0 and 86400")
	}
	if v.QuarantineWaitMinutes < 5 || v.QuarantineWaitMinutes > 1440 {
		return fmt.Errorf("scoring.v2.quarantine_wait_minutes must be between 5 and 1440")
	}
	if v.CanaryDurationMinutes < 5 || v.CanaryDurationMinutes > 120 {
		return fmt.Errorf("scoring.v2.canary_duration_minutes must be between 5 and 120")
	}
	if v.CanaryBackoffBaseMinutes < 5 || v.CanaryBackoffBaseMinutes > 720 {
		return fmt.Errorf("scoring.v2.canary_backoff_base_minutes must be between 5 and 720")
	}
	if v.MaxCanariesPerGroup < 1 || v.MaxCanariesPerGroup > 5 {
		return fmt.Errorf("scoring.v2.max_canaries_per_group must be between 1 and 5")
	}
	if v.AuthLockMinutes < 0 || v.AuthLockMinutes > 1440 {
		return fmt.Errorf("scoring.v2.auth_lock_minutes must be between 0 and 1440")
	}
	if v.TTFTCircuitBreakAvgMs != 0 && (v.TTFTCircuitBreakAvgMs < 3000 || v.TTFTCircuitBreakAvgMs > 120000) {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_avg_ms must be between 3000 and 120000")
	}
	if v.TTFTCircuitBreakMinSamples != 0 && (v.TTFTCircuitBreakMinSamples < 2 || v.TTFTCircuitBreakMinSamples > 100) {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_min_samples must be between 2 and 100")
	}
	if v.TTFTCircuitBreakMinSlowCount != 0 && (v.TTFTCircuitBreakMinSlowCount < 1 || v.TTFTCircuitBreakMinSlowCount > 50) {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_min_slow_count must be between 1 and 50")
	}
	if v.TTFTCircuitBreakMinSamples != 0 && v.TTFTCircuitBreakMinSlowCount != 0 && v.TTFTCircuitBreakMinSlowCount > v.TTFTCircuitBreakMinSamples {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_min_slow_count (%d) must be <= ttft_circuit_break_min_samples (%d)", v.TTFTCircuitBreakMinSlowCount, v.TTFTCircuitBreakMinSamples)
	}
	if v.TTFTCircuitBreakMinSpanSeconds != 0 && (v.TTFTCircuitBreakMinSpanSeconds < 30 || v.TTFTCircuitBreakMinSpanSeconds > 900) {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_min_span_seconds must be between 30 and 900")
	}
	if v.TTFTCircuitBreakConfirmTicks != 0 && (v.TTFTCircuitBreakConfirmTicks < 1 || v.TTFTCircuitBreakConfirmTicks > 20) {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_confirm_ticks must be between 1 and 20")
	}
	if v.TTFTCircuitBreakMaxGroupDisablePct != 0 && (v.TTFTCircuitBreakMaxGroupDisablePct < 10 || v.TTFTCircuitBreakMaxGroupDisablePct > 80) {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_max_group_disable_pct must be between 10 and 80")
	}
	if v.TTFTCircuitBreakMinutes != 0 && (v.TTFTCircuitBreakMinutes < 5 || v.TTFTCircuitBreakMinutes > 1440) {
		return fmt.Errorf("scoring.v2.ttft_circuit_break_minutes must be between 5 and 1440")
	}
	if v.ExploreDurationMinutes != 0 && (v.ExploreDurationMinutes < 2 || v.ExploreDurationMinutes > 60) {
		return fmt.Errorf("scoring.v2.explore_duration_minutes must be between 2 and 60")
	}
	if v.ExploreCooldownMinutes != 0 && (v.ExploreCooldownMinutes < 10 || v.ExploreCooldownMinutes > 1440) {
		return fmt.Errorf("scoring.v2.explore_cooldown_minutes must be between 10 and 1440")
	}
	if v.ExploreMinSamples != 0 && (v.ExploreMinSamples < 1 || v.ExploreMinSamples > 20) {
		return fmt.Errorf("scoring.v2.explore_min_samples must be between 1 and 20")
	}
	return nil
}

func normalizeScoringConfig(sc *ScoringConfig) {
	if sc == nil {
		return
	}
	def := DefaultScoringConfig()
	switch strings.ToLower(strings.TrimSpace(sc.AlgorithmVersion)) {
	case AlgorithmVersionV1:
		sc.AlgorithmVersion = AlgorithmVersionV1
	default:
		sc.AlgorithmVersion = AlgorithmVersionV2
	}
	if sc.Preset == "" {
		sc.Preset = def.Preset
	}
	// Tri-state dimension toggles: nil classic dims default to true, cache_rate defaults to false (opt-in);
	// never overwrite explicit boolean pointers.
	if sc.Dimensions == nil {
		sc.Dimensions = &ScoringDimensionsCfg{
			Reliability: BoolPtr(true),
			TTFT:        BoolPtr(true),
			Latency:     BoolPtr(true),
			Stability:   BoolPtr(true),
			CacheRate:   BoolPtr(false),
		}
	} else {
		if sc.Dimensions.Reliability == nil {
			sc.Dimensions.Reliability = BoolPtr(true)
		}
		if sc.Dimensions.TTFT == nil {
			sc.Dimensions.TTFT = BoolPtr(true)
		}
		if sc.Dimensions.Latency == nil {
			sc.Dimensions.Latency = BoolPtr(true)
		}
		if sc.Dimensions.Stability == nil {
			sc.Dimensions.Stability = BoolPtr(true)
		}
		if sc.Dimensions.CacheRate == nil {
			sc.Dimensions.CacheRate = BoolPtr(false)
		}
	}
	// Sentinel for legacy configs missing the cache_rate block.
	if sc.CacheRate.GoodPct <= 0 {
		sc.CacheRate = def.CacheRate
		if sc.Weights.CacheRate == 0 && !sc.EffectiveDimensions().CacheRate {
			sc.Weights.CacheRate = def.Weights.CacheRate
		}
	} else if sc.CacheRate.MinRequests <= 0 {
		sc.CacheRate.MinRequests = def.CacheRate.MinRequests
	}
	// Sentinel for legacy configs missing the tps block.
	if sc.TPS.GoodTPS <= 0 && sc.TPS.WarnTPS <= 0 {
		explicitEnabled := sc.TPS.Enabled
		sc.TPS = def.TPS
		if explicitEnabled != nil {
			sc.TPS.Enabled = cloneBoolPtr(explicitEnabled)
		}
	} else {
		if sc.TPS.Enabled == nil {
			sc.TPS.Enabled = BoolPtr(true)
		}
		if sc.TPS.GoodTPS <= 0 {
			sc.TPS.GoodTPS = math.Max(def.TPS.GoodTPS, sc.TPS.WarnTPS)
		}
		if sc.TPS.WarnTPS <= 0 {
			sc.TPS.WarnTPS = math.Min(def.TPS.WarnTPS, sc.TPS.GoodTPS)
		}
		if sc.TPS.MinSamples <= 0 {
			sc.TPS.MinSamples = def.TPS.MinSamples
		}
	}
	// Sentinel for legacy configs missing the ttft_penalty block.
	if sc.TTFTPenalty.WarnMs <= 0 && sc.TTFTPenalty.MaxPenalty <= 0 && sc.TTFTPenalty.MinSamples <= 0 {
		explicitEnabled := sc.TTFTPenalty.Enabled
		sc.TTFTPenalty = def.TTFTPenalty
		if explicitEnabled != nil {
			sc.TTFTPenalty.Enabled = cloneBoolPtr(explicitEnabled)
		}
	} else {
		if sc.TTFTPenalty.Enabled == nil {
			sc.TTFTPenalty.Enabled = BoolPtr(true)
		}
		if sc.TTFTPenalty.WarnMs <= 0 {
			sc.TTFTPenalty.WarnMs = def.TTFTPenalty.WarnMs
		}
		if sc.TTFTPenalty.MinSamples <= 0 {
			sc.TTFTPenalty.MinSamples = def.TTFTPenalty.MinSamples
		}
	}
	if sc.Windows.WindowDampK == 0 && sc.Windows.ShortMinutes == def.Windows.ShortMinutes {
		sc.Windows.WindowDampK = def.Windows.WindowDampK
	}
	if sc.Latency.OnlineRecoverySuccesses == 0 {
		sc.Latency.OnlineRecoverySuccesses = def.Latency.OnlineRecoverySuccesses
	}
	if sc.Latency.DurationGoodMs == 0 {
		sc.Latency.DurationGoodMs = def.Latency.DurationGoodMs
	}
	if sc.Latency.DurationWarnMs == 0 {
		sc.Latency.DurationWarnMs = def.Latency.DurationWarnMs
	}
	if sc.Latency.AllowDurationFallback == nil {
		sc.Latency.AllowDurationFallback = BoolPtr(true)
	}
	if sc.Latency.ProbeBayesK <= 0 {
		sc.Latency.ProbeBayesK = def.Latency.ProbeBayesK
	}
	if sc.Reliability.ExemptNonUpstream == nil {
		sc.Reliability.ExemptNonUpstream = BoolPtr(true)
	}
	if sc.EMA.ResetGapMinutes == 0 {
		sc.EMA.ResetGapMinutes = def.EMA.ResetGapMinutes
	}
	if sc.Curve.PriorityMax == 0 {
		sc.Curve.PriorityMax = def.Curve.PriorityMax
	}
	if sc.Curve.HeadPriorityCeil == 0 {
		sc.Curve.HeadPriorityCeil = def.Curve.HeadPriorityCeil
	}
	if sc.Curve.TailSteepness == 0 {
		sc.Curve.TailSteepness = def.Curve.TailSteepness
	}
	if len(sc.Curve.HeadTiers) == 0 {
		sc.Curve.HeadTiers = append([]PriorityTier(nil), def.Curve.HeadTiers...)
	}
	if sc.Hysteresis.MaxStepUp == 0 {
		sc.Hysteresis.MaxStepUp = def.Hysteresis.MaxStepUp
	}
	if sc.AntiStarvation.DemotedPriorityThreshold == 0 {
		sc.AntiStarvation.DemotedPriorityThreshold = def.AntiStarvation.DemotedPriorityThreshold
	}
	if sc.AntiStarvation.ProbePriority == 0 {
		sc.AntiStarvation.ProbePriority = def.AntiStarvation.ProbePriority
	}
	if sc.AntiStarvation.AuthLockMinutes == 0 {
		sc.AntiStarvation.AuthLockMinutes = def.AntiStarvation.AuthLockMinutes
	}
	if sc.AntiStarvation.ProbeCooldownHours == 0 {
		sc.AntiStarvation.ProbeCooldownHours = def.AntiStarvation.ProbeCooldownHours
	}
	// Seamless auto-migration for legacy configs lacking the v2 section.
	v2Eff := sc.EffectiveV2()
	sc.V2 = &v2Eff
	anti := sc.EffectiveAntiNoiseV2()
	sc.AntiNoiseV2 = &anti
	NormalizeGroupPolicies(sc)
	policy := strings.ToLower(strings.TrimSpace(sc.Scheduling.MissingActiveDataPolicy))
	if policy == "" {
		sc.Scheduling.MissingActiveDataPolicy = MissingPolicyHoldPriority
	} else {
		sc.Scheduling.MissingActiveDataPolicy = policy
	}
	// Deduplicate and keep only positive pinned account IDs
	if len(sc.Scheduling.PinnedAccountIDs) > 0 {
		seen := make(map[int64]struct{}, len(sc.Scheduling.PinnedAccountIDs))
		cleaned := make([]int64, 0, len(sc.Scheduling.PinnedAccountIDs))
		for _, id := range sc.Scheduling.PinnedAccountIDs {
			if id <= 0 {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			cleaned = append(cleaned, id)
		}
		sort.Slice(cleaned, func(i, j int) bool { return cleaned[i] < cleaned[j] })
		sc.Scheduling.PinnedAccountIDs = cleaned
	} else {
		sc.Scheduling.PinnedAccountIDs = []int64{}
	}
}

// ValidateConfig enforces all bounds from docs/metrics-product-spec.md Section 3.1
// plus incremental scoring configuration bounds when Scoring is present.
func ValidateConfig(cfg AccountQualityConfig) error {
	if err := ValidateModelHealthConfig(cfg.EffectiveModelHealth()); err != nil {
		return err
	}
	if cfg.FinOps != nil {
		if err := ValidateFinOpsConfig(*cfg.FinOps); err != nil {
			return err
		}
	}
	if _, err := ParseWindow(cfg.DefaultWindow); err != nil {
		return err
	}
	if cfg.AutoRefreshSeconds != 0 && (cfg.AutoRefreshSeconds < 10 || cfg.AutoRefreshSeconds > 300) {
		return fmt.Errorf("auto_refresh_seconds must be 0 or between 10 and 300 (got %d)", cfg.AutoRefreshSeconds)
	}
	if cfg.MinSampleCount < 1 || cfg.MinSampleCount > 1000 {
		return fmt.Errorf("min_sample_count must be between 1 and 1000 (got %d)", cfg.MinSampleCount)
	}
	t := cfg.Thresholds
	if t.TTFTP95GoodMs < 100 || t.TTFTP95GoodMs > 60000 {
		return fmt.Errorf("thresholds.ttft_p95_good_ms must be between 100 and 60000 (got %d)", t.TTFTP95GoodMs)
	}
	if t.TTFTP95WarnMs < 200 || t.TTFTP95WarnMs > 120000 {
		return fmt.Errorf("thresholds.ttft_p95_warn_ms must be between 200 and 120000 (got %d)", t.TTFTP95WarnMs)
	}
	if t.TTFTP95GoodMs >= t.TTFTP95WarnMs {
		return fmt.Errorf("thresholds.ttft_p95_good_ms (%d) must be strictly less than ttft_p95_warn_ms (%d)", t.TTFTP95GoodMs, t.TTFTP95WarnMs)
	}
	if math.IsNaN(t.ErrorRateGoodPct) || math.IsInf(t.ErrorRateGoodPct, 0) || t.ErrorRateGoodPct < 0 || t.ErrorRateGoodPct > 100 {
		return fmt.Errorf("thresholds.error_rate_good_pct must be between 0.0 and 100.0")
	}
	if math.IsNaN(t.ErrorRateWarnPct) || math.IsInf(t.ErrorRateWarnPct, 0) || t.ErrorRateWarnPct < 0.1 || t.ErrorRateWarnPct > 100 {
		return fmt.Errorf("thresholds.error_rate_warn_pct must be between 0.1 and 100.0")
	}
	if t.ErrorRateGoodPct >= t.ErrorRateWarnPct {
		return fmt.Errorf("thresholds.error_rate_good_pct (%.2f) must be strictly less than error_rate_warn_pct (%.2f)", t.ErrorRateGoodPct, t.ErrorRateWarnPct)
	}
	if cfg.Scoring != nil {
		if err := ValidateScoringConfig(*cfg.Scoring); err != nil {
			return err
		}
	}
	return nil
}

// ConfigStore persists AccountQualityConfig atomically to local plugin data storage.
type ConfigStore struct {
	path string

	mu  sync.RWMutex
	cfg AccountQualityConfig
}

// NewConfigStore loads an existing config file if present, or falls back to defaults.
func NewConfigStore(filePath string) (*ConfigStore, error) {
	store := &ConfigStore{
		path: filePath,
		cfg:  DefaultConfig(),
	}
	if err := store.Reload(); err != nil {
		return nil, err
	}
	return store, nil
}

// Get returns a deep copy of the current configuration.
func (s *ConfigStore) Get() AccountQualityConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Clone()
}

// Reload reloads config from disk (or resets to defaults if file does not exist).
// Old v1.1.0 configs without a "scoring" section load cleanly with safe defaults.
func (s *ConfigStore) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.cfg = DefaultConfig()
			return nil
		}
		return fmt.Errorf("read config %q: %w", s.path, err)
	}
	cfg := DefaultConfig()
	// Clear v2 & dimension defaults prior to unmarshal so legacy configs lacking "v2" or
	// "cache_rate" preserve legacy auto-migration semantics in normalizeScoringConfig.
	if cfg.Scoring != nil {
		cfg.Scoring.AlgorithmVersion = ""
		cfg.Scoring.Dimensions = nil
		cfg.Scoring.V2 = nil
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("parse config %q: %w", s.path, err)
	}
	if cfg.ModelHealth == nil {
		return fmt.Errorf("invalid persisted config %q: model_health cannot be null", s.path)
	}
	if cfg.ConfigVersion < 1 {
		cfg.ConfigVersion = 1
	}
	if cfg.Scoring == nil {
		sc := DefaultScoringConfig()
		cfg.Scoring = &sc
	} else {
		normalizeScoringConfig(cfg.Scoring)
	}
	if err := ValidateConfig(cfg); err != nil {
		return fmt.Errorf("invalid persisted config %q: %w", s.path, err)
	}
	s.cfg = cfg.Clone()
	return nil
}

// Save validates and atomically writes the configuration to disk.
func (s *ConfigStore) Save(cfg AccountQualityConfig) error {
	_, _, err := s.UpdateVersioned(nil, func(dst *AccountQualityConfig) error { *dst = cfg.Clone(); return nil })
	return err
}

// Update atomically applies mutate to a deep copy of the current configuration under the
// store write lock, validates, persists atomically to disk, and returns the updated config.
func (s *ConfigStore) Update(mutate func(*AccountQualityConfig)) (AccountQualityConfig, error) {
	return s.UpdateE(func(cfg *AccountQualityConfig) error {
		if mutate != nil {
			mutate(cfg)
		}
		return nil
	})
}

// UpdateE atomically applies a fallible mutate to a deep copy of the current configuration
// under the store write lock, validates, persists atomically with fsync, and commits in memory.
func (s *ConfigStore) UpdateE(mutate func(*AccountQualityConfig) error) (AccountQualityConfig, error) {
	_, saved, err := s.UpdateVersioned(nil, mutate)
	return saved, err
}
func (s *ConfigStore) UpdateVersioned(expected *int64, mutate func(*AccountQualityConfig) error) (AccountQualityConfig, AccountQualityConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	before := s.cfg.Clone()
	if expected != nil && *expected != before.ConfigVersion {
		return before, before, &ConfigVersionConflictError{*expected, before.ConfigVersion}
	}
	cfg := before.Clone()
	if cfg.Scoring == nil {
		sc := DefaultScoringConfig()
		cfg.Scoring = &sc
	}
	if mutate != nil {
		if err := mutate(&cfg); err != nil {
			return before, before, err
		}
	}
	if cfg.Scoring == nil {
		sc := DefaultScoringConfig()
		cfg.Scoring = &sc
	} else {
		normalizeScoringConfig(cfg.Scoring)
	}
	if err := ValidateConfig(cfg); err != nil {
		return before, before, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}

	cfg.ConfigVersion = before.ConfigVersion + 1
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return before, before, err
	}

	if err := atomicWriteFileMode(s.path, append(data, '\n'), 0o644); err != nil {
		return before, before, fmt.Errorf("commit config: %w", err)
	}
	s.cfg = cfg.Clone()
	return before, s.cfg.Clone(), nil
}

func atomicWriteFileMode(target string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	f, err := os.CreateTemp(dir, filepath.Base(target)+".tmp.*")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmp := f.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmp, target); err != nil {
		return fmt.Errorf("rename temp config: %w", err)
	}
	committed = true
	syncDirBestEffort(dir)
	return nil
}

func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}
