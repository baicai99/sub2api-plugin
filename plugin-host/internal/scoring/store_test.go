package scoring

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestLegacyConfigBackwardCompatibilityAndPresets(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "configs", "account-quality.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	// Legacy v1.1.0 JSON without any "scoring" field
	legacyJSON := `{
  "default_window": "6h",
  "auto_refresh_seconds": 60,
  "include_recovered_failovers": false,
  "auth_error_immediate_unhealthy": true,
  "min_sample_count": 10,
  "thresholds": {
    "ttft_p95_good_ms": 1500,
    "ttft_p95_warn_ms": 4000,
    "error_rate_good_pct": 1.5,
    "error_rate_warn_pct": 8.0
  }
}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := telemetry.NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("NewConfigStore failed on legacy config: %v", err)
	}
	got := store.Get()
	if got.DefaultWindow != "6h" || got.MinSampleCount != 10 || got.IncludeRecoveredFailovers {
		t.Fatalf("legacy fields not preserved: %+v", got)
	}
	if got.Scoring == nil {
		t.Fatal("expected default ScoringConfig to be auto-populated for legacy file")
	}
	if !got.Scoring.Enabled || got.Scoring.Preset != "balanced" {
		t.Fatalf("unexpected scoring defaults: %+v", got.Scoring)
	}
	if got.Scoring.Scheduling.Mode != "dry_run" {
		t.Fatalf("expected safe default mode=dry_run, got %q", got.Scoring.Scheduling.Mode)
	}
	if got.Scoring.Curve.Type != "head_cluster_tail_spread" || got.Scoring.Curve.HeadBucketMode != "tiered" {
		t.Fatalf("unexpected curve defaults: %+v", got.Scoring.Curve)
	}

	// Verify all 3 presets pass strict validation
	for _, preset := range []string{"balanced", "aggressive", "conservative"} {
		sc, ok := telemetry.PresetScoringConfig(preset)
		if !ok {
			t.Fatalf("preset %q not found", preset)
		}
		if err := telemetry.ValidateScoringConfig(sc); err != nil {
			t.Fatalf("preset %q failed validation: %v", preset, err)
		}
	}

	// Verify invalid weight bounds (<0, >1, NaN) and enabledSum < 0.01 fail validation.
	for _, tc := range []struct {
		name   string
		mutate func(*telemetry.ScoringConfig)
	}{
		{name: "negative reliability weight", mutate: func(c *telemetry.ScoringConfig) { c.Weights.Reliability = -0.1 }},
		{name: "weight > 1.0", mutate: func(c *telemetry.ScoringConfig) { c.Weights.CacheRate = 1.05 }},
		{name: "NaN weight", mutate: func(c *telemetry.ScoringConfig) { c.Weights.TTFT = math.NaN() }},
		{name: "enabledSum < 0.01", mutate: func(c *telemetry.ScoringConfig) {
			c.Dimensions.CacheRate = telemetry.BoolPtr(false)
			c.Weights = telemetry.ScoringWeightsCfg{
				Reliability: 0.002,
				TTFT:        0.002,
				Latency:     0.002,
				Stability:   0.002,
				CacheRate:   0.90, // disabled above, so enabledSum = 0.008 < 0.01
			}
		}},
	} {
		bad := telemetry.DefaultScoringConfig()
		tc.mutate(&bad)
		if err := telemetry.ValidateScoringConfig(bad); err == nil {
			t.Fatalf("expected %s to fail validation", tc.name)
		}
	}

	// Enabling all 5 dimensions (default weights sum=1.05: 0.30/0.25/0.25/0.05/0.20) MUST pass
	// validation under the relative-weight contract and normalize cleanly to sum 1.0.
	fiveDim := telemetry.DefaultScoringConfig()
	fiveDim.Dimensions.CacheRate = telemetry.BoolPtr(true)
	if err := telemetry.ValidateScoringConfig(fiveDim); err != nil {
		t.Fatalf("expected 5-dim relative weights (sum=1.05) to pass validation, got: %v", err)
	}
	norm := fiveDim.EffectiveNormalizedWeights()
	normSum := norm.Reliability + norm.TTFT + norm.Latency + norm.Stability + norm.CacheRate
	if math.Abs(normSum-1.0) > 1e-9 {
		t.Fatalf("expected EffectiveNormalizedWeights sum == 1.0, got %.6f (%+v)", normSum, norm)
	}
	if math.Abs(norm.Latency-(0.25/1.05)) > 1e-6 || math.Abs(norm.Reliability-(0.30/1.05)) > 1e-6 || math.Abs(norm.CacheRate-(0.20/1.05)) > 1e-6 {
		t.Fatalf("unexpected 5-dim normalized weights: %+v", norm)
	}

	badNaN := telemetry.DefaultScoringConfig()
	badNaN.Curve.TailSteepness = math.NaN()
	if err := telemetry.ValidateScoringConfig(badNaN); err == nil {
		t.Fatal("expected NaN tail_steepness to fail validation")
	}

	badCurve := telemetry.DefaultScoringConfig()
	badCurve.Curve.HeadPriorityCeil = badCurve.Curve.PriorityMax
	if err := telemetry.ValidateScoringConfig(badCurve); err == nil {
		t.Fatal("expected head_priority_ceil >= priority_max to fail validation")
	}
}

func TestConfig_DimensionsBackwardCompatValidationAndCloneIsolation(t *testing.T) {
	// 1. Legacy v2 JSON with "scoring" present but WITHOUT "dimensions" defaults all 4 dimensions to enabled.
	cfgPath := filepath.Join(t.TempDir(), "configs", "account-quality.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyNoDimsJSON := `{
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
  },
  "scoring": {
    "enabled": true,
    "preset": "balanced"
  }
}`
	if err := os.WriteFile(cfgPath, []byte(legacyNoDimsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := telemetry.NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("NewConfigStore failed on legacy scoring JSON without dimensions: %v", err)
	}
	scLoaded := store.Get().EffectiveScoring()
	effDims := scLoaded.EffectiveDimensions()
	if !effDims.Reliability || !effDims.TTFT || !effDims.Latency || !effDims.Stability {
		t.Fatalf("expected all 4 dimensions enabled by default, got %+v", effDims)
	}
	if !scLoaded.EffectiveAllowDurationFallback() {
		t.Fatal("expected allow_duration_fallback to default to true")
	}
	if scLoaded.EffectiveMissingActiveDataPolicy() != telemetry.MissingPolicyHoldPriority {
		t.Fatalf("expected missing_active_data_policy=hold_priority, got %q", scLoaded.EffectiveMissingActiveDataPolicy())
	}

	// Explicit false persisted in JSON must remain false after reload.
	scExplicit := scLoaded.Clone()
	scExplicit.Dimensions.TTFT = telemetry.BoolPtr(false)
	scExplicit.Dimensions.Stability = telemetry.BoolPtr(false)
	scExplicit.Latency.AllowDurationFallback = telemetry.BoolPtr(false)
	cfgSave := store.Get()
	cfgSave.Scoring = &scExplicit
	if err := store.Save(cfgSave); err != nil {
		t.Fatalf("Save explicit false dimensions failed: %v", err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	reloaded := store.Get().EffectiveScoring()
	rd := reloaded.EffectiveDimensions()
	if !rd.Reliability || rd.TTFT || !rd.Latency || rd.Stability {
		t.Fatalf("explicit false dimensions overwritten on reload: %+v", rd)
	}
	if reloaded.EffectiveAllowDurationFallback() {
		t.Fatal("explicit allow_duration_fallback=false overwritten on reload")
	}

	// 2. ValidateScoringConfig: all 4 dimensions disabled -> rejected.
	allOff := telemetry.DefaultScoringConfig()
	allOff.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
	}
	if err := telemetry.ValidateScoringConfig(allOff); err == nil {
		t.Fatal("expected all 4 dimensions disabled to fail validation")
	}

	// 3. ValidateScoringConfig: enabled dimensions weights sum to 0 -> rejected.
	enabledZero := telemetry.DefaultScoringConfig()
	enabledZero.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	enabledZero.Weights = telemetry.ScoringWeightsCfg{
		Reliability: 0.60,
		TTFT:        0.40,
		Latency:     0.0,
		Stability:   0.0,
	}
	if err := telemetry.ValidateScoringConfig(enabledZero); err == nil {
		t.Fatal("expected enabled dimensions weight sum == 0 to fail validation")
	}

	// 4. ValidateScoringConfig: partial disable relaxes total 4-weight sum != 1.0 -> allowed.
	partialRelaxed := telemetry.DefaultScoringConfig()
	partialRelaxed.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(true),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	partialRelaxed.Weights = telemetry.ScoringWeightsCfg{
		Reliability: 0.45,
		TTFT:        0.25,
		Latency:     0.15,
		Stability:   0.15,
	}
	// Even if disabled weights are modified so raw 4-weight sum != 1.0, validation passes as long as enabledSum >= 0.01.
	partialRelaxed.Weights.TTFT = 0.80
	if err := telemetry.ValidateScoringConfig(partialRelaxed); err != nil {
		t.Fatalf("expected partially disabled config with raw total != 1.0 to pass validation, got: %v", err)
	}

	// 5. ValidateScoringConfig: MaxStepUp bounds (150 ok, 1000 ok, 1001 rejected).
	for _, tc := range []struct {
		step   int
		wantOK bool
	}{
		{150, true},
		{1000, true},
		{1001, false},
		{0, false},
	} {
		c := telemetry.DefaultScoringConfig()
		c.Hysteresis.MaxStepUp = tc.step
		err := telemetry.ValidateScoringConfig(c)
		if tc.wantOK && err != nil {
			t.Fatalf("expected MaxStepUp=%d to pass validation, got: %v", tc.step, err)
		}
		if !tc.wantOK && err == nil {
			t.Fatalf("expected MaxStepUp=%d to fail validation", tc.step)
		}
	}

	// 6. ScoringConfig.Clone() deep-copy pointer & slice isolation test.
	orig := telemetry.DefaultScoringConfig()
	orig.Scheduling.PinnedAccountIDs = []int64{10, 20}
	cloned := orig.Clone()

	*cloned.Dimensions.Reliability = false
	*cloned.Dimensions.TTFT = false
	*cloned.Dimensions.Latency = false
	*cloned.Dimensions.Stability = false
	*cloned.Latency.AllowDurationFallback = false
	cloned.Curve.HeadTiers[0].Priority = 99
	cloned.Scheduling.PinnedAccountIDs[0] = 999

	if !*orig.Dimensions.Reliability || !*orig.Dimensions.TTFT || !*orig.Dimensions.Latency || !*orig.Dimensions.Stability {
		t.Fatalf("Clone() leaked Dimensions pointer mutation to original: %+v", orig.EffectiveDimensions())
	}
	if !*orig.Latency.AllowDurationFallback {
		t.Fatal("Clone() leaked AllowDurationFallback pointer mutation to original")
	}
	if orig.Curve.HeadTiers[0].Priority != 1 {
		t.Fatalf("Clone() leaked HeadTiers slice mutation to original: got %d", orig.Curve.HeadTiers[0].Priority)
	}
	if orig.Scheduling.PinnedAccountIDs[0] != 10 {
		t.Fatalf("Clone() leaked PinnedAccountIDs slice mutation to original: got %v", orig.Scheduling.PinnedAccountIDs)
	}
}

func TestConfig_CacheRateBackwardCompatProfileHashValidationAndClone(t *testing.T) {
	// 1. Legacy 4-dim JSON (no dimensions.cache_rate, no weights.cache_rate, no scoring.cache_rate)
	// loads cleanly with opt-in cache_rate=false, backfilled defaults, and identical ScoringProfileHash!
	cfgPath := filepath.Join(t.TempDir(), "configs", "account-quality.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy4DimJSON := `{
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
  },
  "scoring": {
    "enabled": true,
    "preset": "balanced",
    "dimensions": {
      "reliability": true,
      "ttft": true,
      "latency": true,
      "stability": true
    },
    "weights": {
      "reliability": 0.45,
      "ttft": 0.25,
      "latency": 0.15,
      "stability": 0.15
    }
  }
}`
	if err := os.WriteFile(cfgPath, []byte(legacy4DimJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := telemetry.NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("NewConfigStore failed on legacy 4-dim JSON: %v", err)
	}
	loaded := store.Get().EffectiveScoring()
	if loaded.EffectiveDimensions().CacheRate {
		t.Fatal("expected legacy 4-dim config to default EffectiveDimensions().CacheRate == false")
	}
	if loaded.CacheRate.GoodPct != 90.0 ||
		loaded.CacheRate.WarnPct != 80.0 ||
		loaded.CacheRate.MinInputTokens != 16384 ||
		loaded.CacheRate.MinRequests != 8 {
		t.Fatalf("expected backfilled CacheRate defaults (90/80/16384/8), got %+v", loaded.CacheRate)
	}
	if math.Abs(loaded.Weights.CacheRate-0.20) > 1e-9 {
		t.Fatalf("expected backfilled Weights.CacheRate == 0.20, got %.4f", loaded.Weights.CacheRate)
	}
	if loaded.DimensionProfile() != "all" {
		t.Fatalf("expected DimensionProfile == all, got %q", loaded.DimensionProfile())
	}

	// Exact same ScoringProfileHash as a classic 4-dim config with identical weights (zero spurious EMA reset on upgrade),
	// even if CacheRate thresholds differ while cache_rate=false.
	classic4 := telemetry.DefaultScoringConfig()
	classic4.Dimensions.CacheRate = telemetry.BoolPtr(false)
	classic4.Weights = telemetry.ScoringWeightsCfg{Reliability: 0.45, TTFT: 0.25, Latency: 0.15, Stability: 0.15, CacheRate: 0.0}
	classic4.CacheRate = telemetry.ScoringCacheRateCfg{GoodPct: 60.0, WarnPct: 20.0, MinInputTokens: 4096, MinRequests: 3}
	if loaded.ScoringProfileHash() != classic4.ScoringProfileHash() {
		t.Fatalf("legacy 4-dim upgrade must preserve exact ScoringProfileHash: loaded=%q classic=%q",
			loaded.ScoringProfileHash(), classic4.ScoringProfileHash())
	}

	// 2. Enabling cache_rate changes ScoringProfileHash (including |cache_v=2) and sets canonical DimensionProfile names.
	allWithCache := loaded.Clone()
	allWithCache.Dimensions.CacheRate = telemetry.BoolPtr(true)
	if allWithCache.ScoringProfileHash() == loaded.ScoringProfileHash() {
		t.Fatal("enabling cache_rate must change ScoringProfileHash")
	}
	// Verify v2 kernel tag distinguishes cache_rate=true hash from legacy v1 canonical string.
	wNorm := allWithCache.EffectiveNormalizedWeights()
	legacyV1Canonical := fmt.Sprintf(
		"dims=%s|w=%.4f,%.4f,%.4f,%.4f|dur_fb=%t|miss=%s|w_cache=%.4f|cache=%.2f,%.2f,%d,%d",
		strings.Join(allWithCache.ActiveDimensionIDs(), ","),
		wNorm.Reliability, wNorm.TTFT, wNorm.Latency, wNorm.Stability,
		allWithCache.EffectiveAllowDurationFallback(),
		allWithCache.EffectiveMissingActiveDataPolicy(),
		wNorm.CacheRate,
		allWithCache.CacheRate.GoodPct,
		allWithCache.CacheRate.WarnPct,
		allWithCache.CacheRate.MinInputTokens,
		allWithCache.CacheRate.MinRequests,
	)
	legacySum := sha256.Sum256([]byte(legacyV1Canonical))
	legacyV1Hash := hex.EncodeToString(legacySum[:])[:12]
	if allWithCache.ScoringProfileHash() == legacyV1Hash {
		t.Fatalf("cache_rate=true ScoringProfileHash must include cache_v=2 and differ from v1 hash %q", legacyV1Hash)
	}
	if allWithCache.DimensionProfile() != "all_with_cache" {
		t.Fatalf("expected DimensionProfile == all_with_cache, got %q", allWithCache.DimensionProfile())
	}

	cacheOnly := loaded.Clone()
	cacheOnly.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(true),
	}
	if cacheOnly.DimensionProfile() != "cache_rate_only" {
		t.Fatalf("expected DimensionProfile == cache_rate_only, got %q", cacheOnly.DimensionProfile())
	}

	cacheCost := loaded.Clone()
	cacheCost.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(true),
		TTFT:        telemetry.BoolPtr(true),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(true),
	}
	if cacheCost.DimensionProfile() != "cache_cost_priority" {
		t.Fatalf("expected DimensionProfile == cache_cost_priority, got %q", cacheCost.DimensionProfile())
	}

	// 3. ScoringCacheRateCfg validation bounds.
	badCacheCases := []struct {
		name string
		cr   telemetry.ScoringCacheRateCfg
	}{
		{name: "good_pct <= 0", cr: telemetry.ScoringCacheRateCfg{GoodPct: 0, WarnPct: 0, MinInputTokens: 4096, MinRequests: 3}},
		{name: "good_pct > 100", cr: telemetry.ScoringCacheRateCfg{GoodPct: 101, WarnPct: 20, MinInputTokens: 4096, MinRequests: 3}},
		{name: "good_pct NaN", cr: telemetry.ScoringCacheRateCfg{GoodPct: math.NaN(), WarnPct: 20, MinInputTokens: 4096, MinRequests: 3}},
		{name: "warn_pct < 0", cr: telemetry.ScoringCacheRateCfg{GoodPct: 60, WarnPct: -1, MinInputTokens: 4096, MinRequests: 3}},
		{name: "warn_pct == good_pct", cr: telemetry.ScoringCacheRateCfg{GoodPct: 60, WarnPct: 60, MinInputTokens: 4096, MinRequests: 3}},
		{name: "warn_pct > good_pct", cr: telemetry.ScoringCacheRateCfg{GoodPct: 50, WarnPct: 60, MinInputTokens: 4096, MinRequests: 3}},
		{name: "warn_pct NaN", cr: telemetry.ScoringCacheRateCfg{GoodPct: 60, WarnPct: math.NaN(), MinInputTokens: 4096, MinRequests: 3}},
		{name: "min_input_tokens < 0", cr: telemetry.ScoringCacheRateCfg{GoodPct: 60, WarnPct: 20, MinInputTokens: -1, MinRequests: 3}},
		{name: "min_requests < 1", cr: telemetry.ScoringCacheRateCfg{GoodPct: 60, WarnPct: 20, MinInputTokens: 4096, MinRequests: 0}},
	}
	for _, tc := range badCacheCases {
		c := telemetry.DefaultScoringConfig()
		c.CacheRate = tc.cr
		if err := telemetry.ValidateScoringConfig(c); err == nil {
			t.Fatalf("expected invalid ScoringCacheRateCfg (%s) to fail validation", tc.name)
		}
	}

	// Valid boundary values pass.
	validBound := telemetry.DefaultScoringConfig()
	validBound.CacheRate = telemetry.ScoringCacheRateCfg{GoodPct: 100.0, WarnPct: 0.0, MinInputTokens: 0, MinRequests: 1}
	if err := telemetry.ValidateScoringConfig(validBound); err != nil {
		t.Fatalf("expected valid boundary ScoringCacheRateCfg to pass, got: %v", err)
	}

	// 4. Clone() deep-copies Dimensions.CacheRate.
	orig := telemetry.DefaultScoringConfig()
	orig.Dimensions.CacheRate = telemetry.BoolPtr(false)
	cloned := orig.Clone()
	*cloned.Dimensions.CacheRate = true
	if *orig.Dimensions.CacheRate {
		t.Fatal("Clone() leaked Dimensions.CacheRate pointer mutation to original")
	}
}

func TestStore_StateSaveLoadAndPrune(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Empty load returns initialized map
	loaded, err := st.LoadState()
	if err != nil {
		t.Fatalf("LoadState empty: %v", err)
	}
	if loaded.Accounts == nil || len(loaded.Accounts) != 0 {
		t.Fatalf("expected empty accounts map, got %+v", loaded)
	}

	now := time.Now().UTC().Truncate(time.Second)
	staleTime := now.Add(-45 * 24 * time.Hour)
	applied := 20
	state := ScoringStateFile{
		UpdatedAt: now,
		Accounts: map[string]AccountScoringState{
			"101": {
				AccountID:             101,
				EMAScore:              88.5,
				HasEMA:                true,
				LastProjectedPriority: 15,
				LastAppliedPriority:   &applied,
				LastSeenActiveAt:      &now,
			},
			"999": {
				AccountID:        999,
				EMAScore:         50.0,
				HasEMA:           true,
				LastSeenActiveAt: &staleTime,
			},
		},
	}
	if err := st.SaveState(state); err != nil {
		t.Fatalf("SaveState: %v", err)
	}

	got, err := st.LoadState()
	if err != nil {
		t.Fatalf("LoadState after save: %v", err)
	}
	if _, exists := got.Accounts["999"]; exists {
		t.Fatal("expected inactive account older than 30d to be pruned")
	}
	acc101, ok := got.Accounts["101"]
	if !ok || acc101.EMAScore != 88.5 || acc101.LastAppliedPriority == nil || *acc101.LastAppliedPriority != 20 {
		t.Fatalf("unexpected account 101 state: %+v", acc101)
	}
}

func TestStore_DailyReportPathTraversalTimezoneAndRetention(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Path traversal & invalid date guards
	badDates := []string{
		"../secret",
		"2026-13-01",
		"2026-1-5",
		"2026-11-24.json",
		"2026/11/24",
		"",
	}
	for _, d := range badDates {
		if _, err := st.DailyPath(d); err == nil {
			t.Fatalf("expected invalid date %q to be rejected", d)
		}
		if _, _, err := st.LoadDailyReport(d, "Asia/Shanghai"); err == nil {
			t.Fatalf("LoadDailyReport should reject invalid date %q", d)
		}
	}

	avg := 85.2
	today := time.Now().UTC().Format("2006-01-02")
	yesterday := time.Now().UTC().Add(-24 * time.Hour).Format("2006-01-02")
	veryOld := time.Now().UTC().Add(-120 * 24 * time.Hour).Format("2006-01-02")

	// Seed an expired file first
	if err := st.SaveDailyReport(&DailyReport{
		Date:        veryOld,
		Timezone:    "Asia/Shanghai",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
	}, 0); err != nil {
		t.Fatalf("SaveDailyReport veryOld: %v", err)
	}

	if err := st.SaveDailyReport(&DailyReport{
		Date:        yesterday,
		Timezone:    "Asia/Shanghai",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		IsFinalized: true,
		PoolSummary: DailyPoolSummary{AvgDailyScore: &avg},
		Accounts:    []DailyAccountReport{{AccountID: 1}},
	}, 90); err != nil {
		t.Fatalf("SaveDailyReport yesterday: %v", err)
	}

	if err := st.SaveDailyReport(&DailyReport{
		Date:        today,
		Timezone:    "Asia/Shanghai",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		IsFinalized: false,
		PoolSummary: DailyPoolSummary{AvgDailyScore: &avg},
		Accounts:    []DailyAccountReport{{AccountID: 1}, {AccountID: 2}},
	}, 90); err != nil {
		t.Fatalf("SaveDailyReport today: %v", err)
	}

	// Matching timezone hits cache
	rep, hit, err := st.LoadDailyReport(today, "Asia/Shanghai")
	if err != nil || !hit || rep == nil || len(rep.Accounts) != 2 {
		t.Fatalf("expected cache hit for today, got hit=%v err=%v rep=%+v", hit, err, rep)
	}
	// Different timezone misses cache
	_, hitOtherTZ, err := st.LoadDailyReport(today, "UTC")
	if err != nil || hitOtherTZ {
		t.Fatalf("expected timezone mismatch cache miss, got hit=%v err=%v", hitOtherTZ, err)
	}

	// ListDailyDates sorted descending and veryOld pruned
	dates, err := st.ListDailyDates()
	if err != nil {
		t.Fatalf("ListDailyDates: %v", err)
	}
	if len(dates) != 2 {
		t.Fatalf("expected 2 retained dates (veryOld pruned), got %d: %+v", len(dates), dates)
	}
	if dates[0].Date != today || dates[1].Date != yesterday {
		t.Fatalf("expected descending sort [%s, %s], got [%s, %s]", today, yesterday, dates[0].Date, dates[1].Date)
	}
}

func TestStore_AuditAppendCompactionAndReverseList(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	// Tighten limits to exercise line-based compaction deterministically
	st.maxAuditLines = 20
	st.keepAuditLines = 10
	st.maxAuditBytes = 64 * 1024

	for i := 1; i <= 35; i++ {
		err := st.AppendAudit(PriorityAuditRecord{
			RunID:      fmt.Sprintf("run-%03d", i),
			ExecutedAt: time.Now().UTC().Format(time.RFC3339),
			Trigger:    "manual",
			DryRun:     true,
			Reason:     "test compaction",
		})
		if err != nil {
			t.Fatalf("AppendAudit %d: %v", i, err)
		}
	}

	entries, err := st.ListAudit(50)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(entries) > 20 || len(entries) < 10 {
		t.Fatalf("expected compacted audit count in [10,20], got %d", len(entries))
	}
	if entries[0].RunID != "run-035" {
		t.Fatalf("expected newest entry run-035 first, got %q", entries[0].RunID)
	}

	top3, err := st.ListAudit(3)
	if err != nil || len(top3) != 3 || top3[0].RunID != "run-035" || top3[2].RunID != "run-033" {
		t.Fatalf("unexpected top3 audit entries: %+v err=%v", top3, err)
	}
}

func TestStore_LatencySamplesRetentionCapAndConcurrency(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	now := time.Date(2026, 11, 24, 18, 0, 0, 0, time.UTC)

	// 120 valid samples + 1 expired + 1 invalid ID
	batch := make([]ManualLatencySample, 0, 122)
	for i := 0; i < 120; i++ {
		batch = append(batch, ManualLatencySample{
			AccountID: 42,
			LatencyMs: int64(300 + i),
			Status:    "success",
			TestedAt:  now.Add(-time.Duration(i) * time.Minute),
		})
	}
	batch = append(batch,
		ManualLatencySample{AccountID: 42, LatencyMs: 500, Status: "success", TestedAt: now.Add(-10 * 24 * time.Hour)},
		ManualLatencySample{AccountID: 0, LatencyMs: 500, Status: "success", TestedAt: now},
	)

	accepted, err := st.AddLatencySamples(batch, now)
	if err != nil {
		t.Fatalf("AddLatencySamples: %v", err)
	}
	if accepted != 120 {
		t.Fatalf("expected 120 accepted samples, got %d", accepted)
	}

	loaded, err := st.LoadLatencySamples()
	if err != nil {
		t.Fatalf("LoadLatencySamples: %v", err)
	}
	list := loaded.SamplesByAccount["42"]
	if len(list) != maxSamplesPerAccount {
		t.Fatalf("expected ring cap %d, got %d", maxSamplesPerAccount, len(list))
	}
	if list[0].LatencyMs != 300 || !list[0].TestedAt.Equal(now) {
		t.Fatalf("expected newest sample first, got %+v", list[0])
	}

	// Concurrent writes race test
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			_, _ = st.AddLatencySamples([]ManualLatencySample{
				{AccountID: id, LatencyMs: 400, Status: "success", TestedAt: now},
			}, now)
			_ = st.AppendAudit(PriorityAuditRecord{RunID: fmt.Sprintf("conc-%d", id), DryRun: true})
		}(int64(100 + g))
	}
	wg.Wait()

	// PurgeAll resets cleanly
	if err := st.PurgeAll(); err != nil {
		t.Fatalf("PurgeAll: %v", err)
	}
	afterPurge, err := st.LoadLatencySamples()
	if err != nil || len(afterPurge.SamplesByAccount) != 0 {
		t.Fatalf("expected empty samples after purge, got %+v err=%v", afterPurge, err)
	}
}

func TestConfig_TPSBackwardCompatValidationProfileHashAndClone(t *testing.T) {
	// 1. Legacy JSON without scoring.tps backfills defaults (enabled=true, good=30, warn=25, max_penalty=25, min_samples=3).
	cfgPath := filepath.Join(t.TempDir(), "configs", "account-quality.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyJSON := `{
  "default_window": "1h",
  "auto_refresh_seconds": 30,
  "include_recovered_failovers": true,
  "auth_error_immediate_unhealthy": true,
  "min_sample_count": 8,
  "thresholds": {
    "ttft_p95_good_ms": 8000,
    "ttft_p95_warn_ms": 20000,
    "error_rate_good_pct": 5.0,
    "error_rate_warn_pct": 15.0
  },
  "scoring": {
    "enabled": true,
    "preset": "balanced"
  }
}`
	if err := os.WriteFile(cfgPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := telemetry.NewConfigStore(cfgPath)
	if err != nil {
		t.Fatalf("NewConfigStore failed: %v", err)
	}
	sc := store.Get().EffectiveScoring()
	if !sc.TPS.EffectiveEnabled() || sc.TPS.GoodTPS != 30.0 || sc.TPS.WarnTPS != 25.0 || sc.TPS.MaxPenalty != 25.0 || sc.TPS.MinSamples != 3 {
		t.Fatalf("unexpected backfilled TPS defaults: %+v", sc.TPS)
	}

	// 2. Explicit enabled=false survives Save + Reload.
	scOff := sc.Clone()
	scOff.TPS.Enabled = telemetry.BoolPtr(false)
	scOff.TPS.WarnTPS = 20.0
	cfgSave := store.Get()
	cfgSave.Scoring = &scOff
	if err := store.Save(cfgSave); err != nil {
		t.Fatalf("Save TPS config failed: %v", err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	reloaded := store.Get().EffectiveScoring()
	if reloaded.TPS.EffectiveEnabled() || reloaded.TPS.WarnTPS != 20.0 {
		t.Fatalf("explicit TPS settings lost on reload: %+v", reloaded.TPS)
	}

	// 3. ScoringProfileHash changes when toggling TPS or changing warn_tps/max_penalty/min_samples,
	//    and stays stable when only changing display-only good_tps.
	base := telemetry.DefaultScoringConfig()
	baseHash := base.ScoringProfileHash()

	goodOnly := base.Clone()
	goodOnly.TPS.GoodTPS = 40.0
	if goodOnly.ScoringProfileHash() != baseHash {
		t.Fatalf("changing display-only good_tps should not invalidate ScoringProfileHash")
	}

	warnChanged := base.Clone()
	warnChanged.TPS.WarnTPS = 20.0
	if warnChanged.ScoringProfileHash() == baseHash {
		t.Fatalf("changing warn_tps must change ScoringProfileHash to reset EMA safely")
	}

	disabled := base.Clone()
	disabled.TPS.Enabled = telemetry.BoolPtr(false)
	if disabled.ScoringProfileHash() == baseHash {
		t.Fatalf("disabling TPS must change ScoringProfileHash")
	}

	// 4. Validation bounds
	for _, tc := range []struct {
		name   string
		mutate func(*telemetry.ScoringConfig)
	}{
		{name: "good_tps <= 0", mutate: func(c *telemetry.ScoringConfig) { c.TPS.GoodTPS = 0 }},
		{name: "warn_tps > good_tps", mutate: func(c *telemetry.ScoringConfig) { c.TPS.GoodTPS = 25; c.TPS.WarnTPS = 30 }},
		{name: "max_penalty > 50", mutate: func(c *telemetry.ScoringConfig) { c.TPS.MaxPenalty = 55 }},
		{name: "max_penalty < 0", mutate: func(c *telemetry.ScoringConfig) { c.TPS.MaxPenalty = -1 }},
		{name: "min_samples < 1", mutate: func(c *telemetry.ScoringConfig) { c.TPS.MinSamples = 0 }},
	} {
		bad := telemetry.DefaultScoringConfig()
		tc.mutate(&bad)
		if err := telemetry.ValidateScoringConfig(bad); err == nil {
			t.Fatalf("expected %s to fail ValidateScoringConfig", tc.name)
		}
	}

	// 5. Clone isolates TPS.Enabled pointer
	orig := telemetry.DefaultScoringConfig()
	cp := orig.Clone()
	*cp.TPS.Enabled = false
	if !orig.TPS.EffectiveEnabled() {
		t.Fatalf("Clone() leaked TPS.Enabled mutation to original")
	}
}

func TestStore_AuditGetByRunIDRollbackLinksAndFilteredPagination(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Write a legacy JSONL audit line without rollback_of_run_id to prove 100% backward compat.
	legacyLine := `{"run_id":"legacy-001","executed_at":"2026-11-20T10:00:00Z","trigger":"auto","dry_run":false,"actor_auth_type":"scheduler","reason":"legacy sync","summary":{"total_evaluated":2,"eligible":2,"applied":2},"changes":[{"account_id":101,"account_name":"a1","old_priority":50,"new_priority":1,"priority_delta":-49,"status":"applied","http_status":200},{"account_id":102,"account_name":"a2","old_priority":10,"new_priority":600,"priority_delta":590,"status":"applied","http_status":200}]}` + "\n"
	if err := os.WriteFile(st.AuditPath(), []byte(legacyLine), 0o644); err != nil {
		t.Fatalf("write legacy line: %v", err)
	}

	// Append a dry-run rollback (must NOT mark anything rolled back) and a 0-applied failed rollback.
	if err := st.AppendAudit(PriorityAuditRecord{
		RunID:           "rb-dry-1",
		ExecutedAt:      "2026-11-20T10:05:00Z",
		Trigger:         "rollback",
		DryRun:          true,
		RollbackOfRunID: "legacy-001",
		Changes:         []PriorityApplyChange{{AccountID: 101, Status: "dry_run"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendAudit(PriorityAuditRecord{
		RunID:           "rb-fail-1",
		ExecutedAt:      "2026-11-20T10:06:00Z",
		Trigger:         "rollback",
		DryRun:          false,
		RollbackOfRunID: "legacy-001",
		Changes:         []PriorityApplyChange{{AccountID: 101, Status: "failed", HTTPStatus: 401}},
	}); err != nil {
		t.Fatal(err)
	}

	got, found, err := st.GetAuditByRunID("legacy-001")
	if err != nil || !found || got == nil {
		t.Fatalf("GetAuditByRunID legacy-001 failed: found=%v err=%v", found, err)
	}
	if got.RolledBackByRunID != "" || got.RollbackStatus != "" || len(got.RolledBackAccountIDs) != 0 {
		t.Fatalf("dry-run / failed rollbacks must not mark target as rolled back, got %+v", got)
	}

	// Partial live rollback for account 101 -> rollback_status == "partial"
	if err := st.AppendAudit(PriorityAuditRecord{
		RunID:           "rb-live-1",
		ExecutedAt:      "2026-11-20T10:10:00Z",
		Trigger:         "rollback",
		DryRun:          false,
		RollbackOfRunID: "legacy-001",
		Changes:         []PriorityApplyChange{{AccountID: 101, OldPriority: 1, NewPriority: 50, Status: "applied", HTTPStatus: 200}},
	}); err != nil {
		t.Fatal(err)
	}

	gotPartial, found, err := st.GetAuditByRunID("legacy-001")
	if err != nil || !found {
		t.Fatalf("GetAuditByRunID after partial rollback: found=%v err=%v", found, err)
	}
	if gotPartial.RollbackStatus != "partial" || gotPartial.RolledBackByRunID != "rb-live-1" || len(gotPartial.RolledBackAccountIDs) != 1 || gotPartial.RolledBackAccountIDs[0] != 101 {
		t.Fatalf("expected partial rollback metadata, got %+v", gotPartial)
	}

	// Second live rollback for remaining account 102 -> rollback_status == "full"
	if err := st.AppendAudit(PriorityAuditRecord{
		RunID:           "rb-live-2",
		ExecutedAt:      "2026-11-20T10:12:00Z",
		Trigger:         "rollback",
		DryRun:          false,
		RollbackOfRunID: "legacy-001",
		Changes:         []PriorityApplyChange{{AccountID: 102, OldPriority: 600, NewPriority: 10, Status: "applied", HTTPStatus: 200}},
	}); err != nil {
		t.Fatal(err)
	}

	rbState, err := st.GetRollbackState("legacy-001")
	if err != nil || rbState == nil || rbState.Target == nil {
		t.Fatalf("GetRollbackState failed: %+v err=%v", rbState, err)
	}
	if rbState.Target.RollbackStatus != "full" || rbState.Target.RolledBackByRunID != "rb-live-2" {
		t.Fatalf("expected full rollback status linked to newest rb-live-2, got %+v", rbState.Target)
	}
	if rbState.RolledBackAccounts[101] != "rb-live-1" || rbState.RolledBackAccounts[102] != "rb-live-2" {
		t.Fatalf("unexpected RolledBackAccounts map: %+v", rbState.RolledBackAccounts)
	}

	// Filtered audit list (trigger=auto) MUST STILL preserve bidirectional rollback metadata!
	autoRes, err := st.ListAuditFiltered(AuditListOptions{Trigger: "auto", Limit: 10, Offset: 0})
	if err != nil {
		t.Fatalf("ListAuditFiltered(auto): %v", err)
	}
	if autoRes.TotalAvailable != 1 || len(autoRes.Entries) != 1 || autoRes.HasMore {
		t.Fatalf("unexpected auto filtered result: %+v", autoRes)
	}
	if autoRes.Entries[0].RolledBackByRunID != "rb-live-2" || autoRes.Entries[0].RollbackStatus != "full" {
		t.Fatalf("filtered auto entry lost rollback metadata: %+v", autoRes.Entries[0])
	}

	// Pagination check across all entries (5 total: rb-live-2, rb-live-1, rb-fail-1, rb-dry-1, legacy-001)
	page1, err := st.ListAuditFiltered(AuditListOptions{Limit: 2, Offset: 0})
	if err != nil || len(page1.Entries) != 2 || !page1.HasMore || page1.TotalAvailable != 5 {
		t.Fatalf("unexpected page1: %+v err=%v", page1, err)
	}
	page2, err := st.ListAuditFiltered(AuditListOptions{Limit: 2, Offset: 4})
	if err != nil || len(page2.Entries) != 1 || page2.HasMore || page2.Entries[0].RunID != "legacy-001" {
		t.Fatalf("unexpected page2: %+v err=%v", page2, err)
	}

	// Missing run_id returns (nil, false, nil)
	if rec, ok, err := st.GetAuditByRunID("does-not-exist"); err != nil || ok || rec != nil {
		t.Fatalf("expected missing run_id -> (nil, false, nil), got (%v, %v, %v)", rec, ok, err)
	}
}
