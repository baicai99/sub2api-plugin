package scoring

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestCachePeerContinuity(t *testing.T) {
	var last, score float64
	for i := 7500; i <= 9000; i++ {
		good, warn := v2CacheThresholds(90, 80, float64(i)/100)
		s := engCacheRateScore(73.54, good, warn)
		if math.Abs(warn-good*8/9) > 1e-9 || good-warn < 8 || math.IsNaN(s) || (i > 7500 && (warn < last || warn-last > .01 || math.Abs(s-score) > .06)) {
			t.Fatalf("P75=%d: good=%v warn=%v score=%v", i, good, warn, s)
		}
		last, score = warn, s
	}
	for _, bad := range []float64{0, -1, math.Inf(1), math.NaN(), 95} {
		g, w := v2CacheThresholds(bad, bad, 80.95)
		if !(g > w && w >= 0 && g <= 100) {
			t.Fatal(g, w)
		}
	}
}

func TestCacheColdReplay(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	now := time.Date(2026, 12, 30, 7, 6, 55, 0, time.UTC)
	acc := telemetry.AccountRuntimeRow{ID: 143, Status: "active", Schedulable: true, Priority: 1, Platform: "openai"}
	prev := AccountScoringState{AssignedTier: TierPrimary, HasEMA: true, EMAScore: 94.59}
	cold := CacheColdStats{2, 140694 + 5632 + 142956 + 5760, 5632 + 5760}
	twice := CacheColdStats{4, cold.Input + 157066 + 5632 + 171018 + 5760, cold.Read + 5632 + 5760}
	win := func(n, total int64, pct float64, c CacheColdStats) WindowTelemetry {
		return combineWindowTelemetry(WindowUsageStats{SuccessCount: n, TTFTSampleCount: n, TTFTAvgMs: v2IntPtr(1780), TTFTP50Ms: v2IntPtr(1770), TTFTP95Ms: v2IntPtr(2321), CacheEligibleRequests: n, CacheEligibleInputTokens: total, CacheReadTokens: int64(math.Round(float64(total) * pct / 100)), LargeCold: c}, WindowErrorStats{})
	}
	// The RCA totals are rounded snapshots. Also exercise the exact warm sequence.
	warm := win(16, 814000, 57.62, cold)
	for _, r := range [][2]int64{{141696, 159462}, {148780, 159662}, {159657, 162140}} {
		warm.CacheReadTokens += r[0]
		warm.CacheEligibleInputTokens += r[1]
		warm.CacheEligibleRequests++
		warm.SuccessCount++
	}
	if math.Abs(v2CacheRate(warm)-89.49367) > .001 {
		t.Fatal(v2CacheRate(warm))
	}
	broken := win(80, 11000000, 3, CacheColdStats{80, 11000000, 330000})
	for i, row := range [][3]WindowTelemetry{
		{win(16, 814000, 57.62, cold), win(24, 1010000, 62.03, cold), win(39, 2890000, 70.95, cold)},
		{win(16, 939000, 61.73, cold), win(25, 1170000, 65.67, cold), win(40, 3050000, 71.89, cold)},
		{win(21, 1490000, 71.96, cold), win(38, 2020000, 75.31, cold), win(53, 3900000, 75.53, cold)},
		{win(21, 1890000, 59.94, twice), win(41, 2530000, 66.4, twice), win(56, 4410000, 70.39, twice)},
		{broken, win(1000, 200000000, 86, broken.LargeCold), win(2000, 400000000, 90, broken.LargeCold)},
		{broken, broken, broken},
	} {
		input := V2EvalInput{Base: AccountEvalInput{Account: acc, OpsMonitoringEnabled: true, Thresholds: telemetry.DefaultConfig().Thresholds, Short: row[0], Medium: row[1], Long: row[2]},
			AccountModelStats:  []AccountModelStatsRow{{Model: "sol", CacheEligibleRequests: row[2].CacheEligibleRequests, CacheEligibleInputTokens: row[2].CacheEligibleInputTokens}},
			ModelPeerBaselines: ModelPeerBaselines{ByModel: map[string]ModelPeerRef{"sol": {CacheAccountCount: 5, RefCacheHitRatePct: 78, RefCacheP75Pct: 80.95}}}}
		ev, st := EvaluateAccountV2(input, prev, cfg, now)
		b := ev.Eval.Breakdown
		a := AssignV2GroupTiers([]V2TierCandidate{{Account: acc, GroupIDs: []int64{21, 62}, PrevTier: TierPrimary, Eval: ev}}, cfg)[143]
		out, next := ApplyV2Control(V2ControlInput{AccountID: 143, CurrentPriority: 1, Schedulable: true, Assignment: a, Eval: ev}, st, cfg, now)
		if !b.CacheRateAvailable || b.CacheHitRatePct == nil {
			t.Fatal("missing cache evidence")
		}
		t.Logf("snapshot %d cache=%.2f score=%.2f dynamic=%.2f tier=%s reasons=%v", i, *b.CacheHitRatePct, b.CacheRateScore, ev.Eval.DynamicScore, a.Tier, a.TierReasons)
		if i < 4 {
			if math.Abs(*b.CacheHitRatePct-[]float64{82.49, 83.22, 85.44, 84.80}[i]) > .01 || b.CacheRateScore < 88 || a.Tier != TierPrimary || out.Hysteresis.ProjectedPriority != 1 {
				t.Fatalf("snapshot %d: %+v %+v", i, a, ev.Health)
			}
		} else {
			if b.CacheRateScore >= 10 || a.Tier == TierPrimary {
				t.Fatal("sustained loss protected")
			}
			for tick := 1; tick < 6 && !out.Hysteresis.Changed; tick++ {
				out, next = ApplyV2Control(V2ControlInput{AccountID: 143, CurrentPriority: 1, Schedulable: true, Assignment: a, Eval: ev}, next, cfg, now.Add(time.Duration(tick)*30*time.Second))
			}
			if out.Hysteresis.ProjectedPriority <= 1 {
				t.Fatal(out)
			}
		}
		prev = next
		switch i {
		case 1:
			now = now.Add(365 * time.Second)
		case 2:
			now = now.Add(330 * time.Second)
		default:
			now = now.Add(30 * time.Second)
		}
	}
}

func cacheCandidate(id int64, score float64) V2TierCandidate {
	rate := 63.67
	return V2TierCandidate{
		Account:  telemetry.AccountRuntimeRow{ID: id, Priority: 10, Schedulable: true, Status: "active"},
		GroupIDs: []int64{21, 62},
		Eval: V2EvalOutput{
			Health: V2HealthAssessment{State: HealthStateHealthy, IsProven: true, OnlineProven: true},
			Eval: AccountEvalOutput{DynamicScore: score, HasActiveEvidence: true, Breakdown: ScoreBreakdown{
				CacheHitRatePct: &rate, CacheRateEnabled: true, CacheRateAvailable: true, CacheRateScore: 34.84,
				ReliabilityAvailable: true, ReliabilityEnabled: true, ReliabilityScore: 100,
				TTFTEnabled: true, TTFTAvailable: true, TTFTScore: 98.99,
				StabilityEnabled: true, StabilityAvailable: true, StabilityScore: 100,
			}},
		},
	}
}

func TestCacheFallbackAndDwell(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	v := cfg.EffectiveV2()
	a, b := cacheCandidate(143, 83.58), cacheCandidate(120, 79.41)
	m := AssignV2GroupTiers([]V2TierCandidate{b, a}, cfg)
	if m[143].Tier != TierPrimary || !slices.Contains(m[143].TierReasons, "t1_fallback_group_best") || m[120].Tier != TierSecondary {
		t.Fatal(m)
	}
	for _, pct := range []float64{39.9, 40} {
		x := a
		x.Eval.Eval.Breakdown.CacheHitRatePct = &pct
		if v2BuildGroupPoolInfo([]V2TierCandidate{x}, v, false).HasT1 != (pct >= 40) {
			t.Fatalf("fallback at %.1f", pct)
		}
	}
	for _, mutate := range []func(*V2TierCandidate){
		func(c *V2TierCandidate) { c.Eval.Eval.Breakdown.TTFTScore = 40 },
		func(c *V2TierCandidate) { c.Eval.Eval.Breakdown.ReliabilityScore = 65 },
		func(c *V2TierCandidate) { c.Eval.Eval.Breakdown.StabilityScore = 12 },
		func(c *V2TierCandidate) { c.Eval.Health.SevereTTFTCircuitBreak = true },
		func(c *V2TierCandidate) { c.Eval.Eval.DynamicScore = 74 },
		func(c *V2TierCandidate) { c.Account.Schedulable = false },
		func(c *V2TierCandidate) { c.CircuitBroken = true },
		func(c *V2TierCandidate) { c.IsPinned = true },
		func(c *V2TierCandidate) {
			c.Eval.Health.OnlineProven = false
			c.Eval.Eval.Breakdown.EffectiveSamples = 10
		},
	} {
		x, y := a, b
		mutate(&x)
		mutate(&y)
		if v2BuildGroupPoolInfo([]V2TierCandidate{x, y}, v, false).HasT1 {
			t.Fatal("unsafe fallback")
		}
	}
	now := time.Now()
	in := V2ControlInput{CurrentPriority: 1, AccountID: 143, Schedulable: true, Eval: a.Eval, Assignment: V2TierAssignment{Tier: TierSecondary, TargetPriority: 10, TierReasons: []string{"t1_shortboard_cache_rate", "v2_pool_rank_t2"}}}
	in.LongWindowHardErrors = 1 // a recovered timeout outside the recent windows
	in.Eval.Eval.Breakdown.ReliabilityScore = 90
	st := AccountScoringState{AssignedTier: TierPrimary}
	for i := 1; i <= 6; i++ {
		out, next := ApplyV2Control(in, st, cfg, now)
		if (i == 6) != out.Hysteresis.Changed || (i < 6 && next.PendingDwellTicks != i) {
			t.Fatalf("tick %d %+v", i, out)
		}
		if i == 1 {
			tr := v2DeferredTransition(1, TierSecondary, out, v.Tiers)
			lite := ScoreBreakdown{AssignedTier: TierSecondary, Transition: tr}.ToLite()
			if lite.AssignedTier != TierSecondary || tr == nil || lite.Transition.Effective != TierPrimary || tr.Progress != "1/6" || tr.Target != TierSecondary {
				t.Fatal(lite)
			}
			fault := in
			fault.ShortWindowHardErrors = 1
			fast, reset := ApplyV2Control(fault, next, cfg, now)
			if fast.DwellProgress != "1/2" || reset.PendingCacheOnly {
				t.Fatal(fast)
			}
			fault.ShortWindowHardErrors, fault.BurstHardErrors = 0, 1
			fast, reset = ApplyV2Control(fault, next, cfg, now)
			if fast.DwellProgress != "1/2" || reset.PendingCacheOnly {
				t.Fatal(fast)
			}
			fault.Eval.Health.BurstFastDemote = true
			fast, _ = ApplyV2Control(fault, next, cfg, now)
			if !fast.Hysteresis.Changed {
				t.Fatal(fast)
			}
		}
		data, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		st = AccountScoringState{}
		if err = json.Unmarshal(data, &st); err != nil {
			t.Fatal(err)
		}
		now = now.Add(30 * time.Second)
	}
	st.LastPriorityChangeAt = &now
	out, _ := ApplyV2Control(in, st, cfg, now.Add(time.Minute))
	tr := v2DeferredTransition(1, TierSecondary, out, v.Tiers)
	if tr == nil || tr.RemainingSec != int64(v.MinHoldSeconds-60) || tr.Status != HysteresisCooldown {
		t.Fatal(out)
	}
}

// Derive column order from the generated SELECT so a Scan offset regression fails
// on either threshold path, including the appended candidate burst fields.
func TestCacheColdSingleScan(t *testing.T) {
	for _, cand := range []map[int64]int{nil, {143: 10000}} {
		q := &fakePGQueryer{fn: func(sql string, _ ...any) (pgRows, error) {
			if strings.Count(sql, "FROM usage_logs") != 1 || strings.Count(sql, largeColdSQL) != 9 {
				t.Fatal("cold aggregate scan changed")
			}
			cols := regexp.MustCompile("(?m) AS ([a-z_0-9]+),?$").FindAllStringSubmatch(strings.Split(sql, "FROM usage_logs")[0], -1)
			row := []any{int64(143)}
			for _, col := range cols {
				var val any
				switch col[1] {
				case "s_cold_n":
					val = int64(2)
				case "m_cold_input":
					val = int64(295042)
				case "l_cold_read":
					val = int64(11392)
				case "cand_b_ttft_slow_n":
					val = int64(5)
				}
				row = append(row, val)
			}
			return &fakePGRows{data: [][]any{row}}, nil
		}}
		repo := &PostgresFeatureRepo{queryer: q}
		now := time.Now()
		base, alt, err := repo.QueryUsageMultiWindowBatchDualThresholds(context.Background(), []int64{143}, now.Add(-6*time.Hour), now.Add(-time.Hour), now.Add(-15*time.Minute), now, 15000, nil, cand, nil)
		if err != nil || len(q.queries) != 1 {
			t.Fatal(err)
		}
		r := base[143]
		if r.Short.LargeCold.Requests != 2 || r.Medium.LargeCold.Input != 295042 || r.Long.LargeCold.Read != 11392 {
			t.Fatal(r)
		}
		if cand != nil && (alt[143].Short.LargeCold != r.Short.LargeCold || alt[143].BurstTTFTSlowCount != 5) {
			t.Fatal(alt)
		}
	}
}

func TestCacheLossAgainstWarmHistory(t *testing.T) {
	cfg := telemetry.DefaultScoringConfig()
	now := time.Now()
	acc := cacheCandidate(143, 94).Account
	acc.Priority = 1
	win := func(n, pct int64) WindowTelemetry {
		return WindowTelemetry{SuccessCount: n, TTFTSampleCount: n, TTFTAvgMs: v2IntPtr(1780), TTFTP50Ms: v2IntPtr(1770), TTFTP95Ms: v2IntPtr(2321),
			CacheEligibleRequests: n, CacheEligibleInputTokens: n * 25000, CacheReadTokens: n * 250 * pct}
	}
	malformed := win(50, 80)
	malformed.LargeCold = CacheColdStats{Requests: 1, Input: malformed.CacheEligibleInputTokens + 1, Read: 500}
	if got := v2CacheRate(malformed); got != 80 {
		t.Fatal(got)
	}
	for pct := int64(20); pct <= 35; pct++ {
		input := V2EvalInput{Base: AccountEvalInput{Account: acc, OpsMonitoringEnabled: true, Thresholds: telemetry.DefaultConfig().Thresholds,
			Short: win(50, pct), Medium: win(1000, 88), Long: win(5000, 90)},
			AccountModelStats:  []AccountModelStatsRow{{Model: "sol", CacheEligibleRequests: 5000, CacheEligibleInputTokens: 125000000}},
			ModelPeerBaselines: ModelPeerBaselines{ByModel: map[string]ModelPeerRef{"sol": {CacheAccountCount: 5, RefCacheHitRatePct: 78, RefCacheP75Pct: 80.95}}}}
		prev := AccountScoringState{AssignedTier: TierPrimary, HasEMA: true, EMAScore: 94}
		for tick := 0; tick < 6; tick++ {
			at := now.Add(time.Duration(tick) * 30 * time.Second)
			ev, st := EvaluateAccountV2(input, prev, cfg, at)
			b := ev.Eval.Breakdown
			a := AssignV2GroupTiers([]V2TierCandidate{{Account: acc, GroupIDs: []int64{21}, PrevTier: TierPrimary, Eval: ev}}, cfg)[143]
			if !b.CacheRateAvailable || b.CacheRateScore >= 75.5 || a.Tier == TierPrimary || !slices.Contains(a.TierReasons, "t1_shortboard_cache_rate") {
				t.Errorf("short=%d score=%.2f tier=%s reasons=%v", pct, b.CacheRateScore, a.Tier, a.TierReasons)
				break
			}
			out, next := ApplyV2Control(V2ControlInput{AccountID: 143, CurrentPriority: 1, Schedulable: true, Assignment: a, Eval: ev}, st, cfg, at)
			if out.Hysteresis.ProjectedPriority > 1 {
				break
			}
			if tick == 5 {
				t.Fatalf("short=%d still P1", pct)
			}
			prev = next
		}
	}
}
