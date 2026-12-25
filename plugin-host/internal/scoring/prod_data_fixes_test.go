package scoring

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

// TestProdFix_P02_P13_P14_DailyAndPeriodExactQuantilesSoftDeletedAndParity verifies:
// - P0-2: Exact SQL quantiles override hourly/daily averaged quantiles in Daily & Period reports.
// - P1-3: Soft-deleted accounts with in-window traffic reconcile 100% into pool totals while
//         strictly excluded from recharge/topup recommendations and rankings.
// - P1-4: Pool-level & 4-period TPS uses SUM(output_tokens)*1000/SUM(effective_ms) (never averaged
//         TPSEffective), and same-day Daily vs Yesterday Period reconcile 100% identically.
func TestProdFix_P02_P13_P14_DailyAndPeriodExactQuantilesSoftDeletedAndParity(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	dayStart := time.Date(2026, 12, 24, 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(2 * time.Hour)

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 136, Name: "pro-cicadas", Platform: "openai", Type: "oauth", Status: "active", Priority: 10, Schedulable: true},
		{ID: 481, Name: "uf-anc1ent", Platform: "openai", Type: "oauth", Status: "active", Priority: 1, Schedulable: true},
		// Soft-deleted account that served traffic during the day (must count in pool, excluded from recharge!)
		{ID: 159, Name: "pro-spectrarouter", Platform: "openai", Type: "oauth", Status: "active", Priority: 50, Schedulable: false, IsDeleted: true},
	}

	// Synthetic hourly buckets whose naive weighted average of P95 would be ~13,446ms,
	// whereas the true exact daily P95 from SQL is 57,536ms (reproducing prod #136).
	hAvg136, hP50_136, hP95Low, hP95Spike := 4200, 3000, 5000, 60000
	hDur50, hDur95Low := 12000, 20000
	tpsP50Low, tpsP50High := 22.0, 90.0

	hourlyUsage := map[int64][]HourlyUsageRow{
		136: {
			{
				AccountID: 136, HourIdx: 14, SuccessCount: 80, TTFTSampleCount: 80,
				TTFTAvgMs: &hAvg136, TTFTP50Ms: &hP50_136, TTFTP95Ms: &hP95Low,
				DurationP50Ms: &hDur50, DurationP95Ms: &hDur95Low,
				OutputTokens: 16000, TPSSampleCount: 80, TPSP50: &tpsP50Low, TPSOutputTokens: 16000, TPSDecodeMs: 800000, // 20 TPS
				InputTokens: 100000, CacheReadTokens: 700000, CacheEligibleRequests: 75, CacheEligibleInputTokens: 780000,
			},
			{
				AccountID: 136, HourIdx: 20, SuccessCount: 18, TTFTSampleCount: 18,
				TTFTAvgMs: &hAvg136, TTFTP50Ms: &hP50_136, TTFTP95Ms: &hP95Spike,
				DurationP50Ms: &hDur50, DurationP95Ms: &hDur95Low,
				OutputTokens: 3600, TPSSampleCount: 18, TPSP50: &tpsP50Low, TPSOutputTokens: 3600, TPSDecodeMs: 180000,
				InputTokens: 20000, CacheReadTokens: 180000, CacheEligibleRequests: 18, CacheEligibleInputTokens: 200000,
			},
		},
		481: {
			{
				AccountID: 481, HourIdx: 14, SuccessCount: 200, TTFTSampleCount: 200,
				TTFTAvgMs: dailyIntPtr(2200), TTFTP50Ms: dailyIntPtr(1800), TTFTP95Ms: dailyIntPtr(4500),
				DurationP50Ms: dailyIntPtr(9000), DurationP95Ms: dailyIntPtr(18000),
				OutputTokens: 40000, TPSSampleCount: 200, TPSP50: &tpsP50High, TPSOutputTokens: 40000, TPSDecodeMs: 500000, // 80 TPS
				InputTokens: 200000, CacheReadTokens: 800000, CacheEligibleRequests: 190, CacheEligibleInputTokens: 980000,
			},
		},
		159: {
			{
				AccountID: 159, HourIdx: 14, SuccessCount: 232, TTFTSampleCount: 232,
				TTFTAvgMs: dailyIntPtr(1500), TTFTP50Ms: dailyIntPtr(1200), TTFTP95Ms: dailyIntPtr(3000),
				DurationP50Ms: dailyIntPtr(7000), DurationP95Ms: dailyIntPtr(12000),
				OutputTokens: 30000, TPSSampleCount: 232, TPSP50: dailyFloatPtr(60.0), TPSOutputTokens: 30000, TPSDecodeMs: 500000, // 60 TPS
				InputTokens: 100000, CacheReadTokens: 900000, CacheEligibleRequests: 230, CacheEligibleInputTokens: 995000,
			},
		},
	}

	// Exact SQL quantiles from PG GROUPING SETS.
	exactDaily := []ExactUsageQuantileRow{
		{
			AccountID: 136, PeriodIdx: -1, SuccessCount: 98, TTFTSampleCount: 98,
			TTFTAvgMs: dailyIntPtr(4200), TTFTP50Ms: dailyIntPtr(3100), TTFTP95Ms: dailyIntPtr(57536),
			DurationP50Ms: dailyIntPtr(13000), DurationP95Ms: dailyIntPtr(89000),
			TPSSampleCount: 98, TPSP50: dailyFloatPtr(24.5), TPSOutputTokens: 19600, TPSDecodeMs: 980000,
		},
		{
			AccountID: 481, PeriodIdx: -1, SuccessCount: 200, TTFTSampleCount: 200,
			TTFTAvgMs: dailyIntPtr(2200), TTFTP50Ms: dailyIntPtr(1800), TTFTP95Ms: dailyIntPtr(4800),
			DurationP50Ms: dailyIntPtr(9000), DurationP95Ms: dailyIntPtr(19500),
			TPSSampleCount: 200, TPSP50: dailyFloatPtr(78.0), TPSOutputTokens: 40000, TPSDecodeMs: 500000,
		},
		{
			AccountID: 159, PeriodIdx: -1, SuccessCount: 232, TTFTSampleCount: 232,
			TTFTAvgMs: dailyIntPtr(1500), TTFTP50Ms: dailyIntPtr(1200), TTFTP95Ms: dailyIntPtr(3100),
			DurationP50Ms: dailyIntPtr(7000), DurationP95Ms: dailyIntPtr(12500),
			TPSSampleCount: 232, TPSP50: dailyFloatPtr(59.0), TPSOutputTokens: 30000, TPSDecodeMs: 500000,
		},
		// Afternoon (period_idx=2) exact pool rollup: true TPS Avg = (16000+40000+30000)*1000 / (800000+500000+500000) = 47.78
		{
			AccountID: 0, PeriodIdx: 2, SuccessCount: 512, TTFTSampleCount: 512,
			TTFTP95Ms: dailyIntPtr(17313), TPSSampleCount: 512, TPSP50: dailyFloatPtr(52.0),
			TPSOutputTokens: 86000, TPSDecodeMs: 1800000,
		},
		// Pool full day rollup (account_id=0, period_idx=-1)
		{
			AccountID: 0, PeriodIdx: -1, SuccessCount: 530, TTFTSampleCount: 530,
			TTFTP95Ms: dailyIntPtr(19200), TPSSampleCount: 530, TPSP50: dailyFloatPtr(50.5),
			TPSOutputTokens: 89600, TPSDecodeMs: 1980000,
		},
	}

	dailyRep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-24",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               cfg,
		Accounts:             accounts,
		HourlyUsage:          hourlyUsage,
		ExactQuantiles:       exactDaily,
	})

	// 1. P0-2: Verify #136 gets EXACT TTFT P95 (57536ms), Duration P95 (89000ms), TPS P50 (24.5) instead of hourly average (~15100ms).
	var d136, d159 *DailyAccountReport
	for i := range dailyRep.Accounts {
		switch dailyRep.Accounts[i].AccountID {
		case 136:
			d136 = &dailyRep.Accounts[i]
		case 159:
			d159 = &dailyRep.Accounts[i]
		}
	}
	if d136 == nil || d159 == nil {
		t.Fatalf("missing expected accounts in daily report: d136=%v d159=%v", d136 != nil, d159 != nil)
	}
	if d136.Totals.TTFTP95Ms == nil || *d136.Totals.TTFTP95Ms != 57536 {
		t.Fatalf("P0-2 failed: #136 daily TTFT P95 = %v, want exact 57536", d136.Totals.TTFTP95Ms)
	}
	if d136.Totals.DurationP95Ms == nil || *d136.Totals.DurationP95Ms != 89000 {
		t.Fatalf("P0-2 failed: #136 daily Duration P95 = %v, want exact 89000", d136.Totals.DurationP95Ms)
	}
	if d136.Totals.TPSP50 == nil || *d136.Totals.TPSP50 != 24.5 {
		t.Fatalf("P0-2 failed: #136 daily TPS P50 = %v, want exact 24.5", d136.Totals.TPSP50)
	}

	// 2. P1-3: Soft-deleted #159 MUST be included in pool totals (98+200+232 = 530),
	//    explicitly marked deleted, and STRICTLY excluded from recharge recommendations & rankings.
	if dailyRep.PoolSummary.TotalRequests != 530 || dailyRep.PoolSummary.TotalSuccess != 530 {
		t.Fatalf("P1-3 failed: pool total_requests=%d total_success=%d, want 530 (including soft-deleted #159)",
			dailyRep.PoolSummary.TotalRequests, dailyRep.PoolSummary.TotalSuccess)
	}
	if !d159.IsDeleted || d159.Status != "deleted" {
		t.Fatalf("P1-3 failed: soft-deleted #159 must be marked is_deleted=true status=deleted, got is_deleted=%v status=%q",
			d159.IsDeleted, d159.Status)
	}
	if d159.RechargeRecommendation.Tier != RechargeTierExcludedDisabled || d159.DailyScore != nil || d159.RankOverall != nil {
		t.Fatalf("P1-3 failed: soft-deleted #159 must be excluded from recharge & ranking, got tier=%q score=%v rank=%v",
			d159.RechargeRecommendation.Tier, d159.DailyScore, d159.RankOverall)
	}

	// 3. P1-4: Verify afternoon 4-period pool summary uses exact TTFTP95 (17313) and true token/ms TPSAvg (86000*1000/1800000 = 47.78).
	afternoon := dailyRep.PeriodSummary[2]
	if afternoon.TTFTP95Ms == nil || *afternoon.TTFTP95Ms != 17313 {
		t.Fatalf("P0-2 failed: afternoon pool TTFT P95 = %v, want exact 17313", afternoon.TTFTP95Ms)
	}
	if afternoon.TPSAvg == nil || math.Abs(*afternoon.TPSAvg-47.78) > 0.01 {
		t.Fatalf("P1-4 failed: afternoon pool TPSAvg = %v, want 47.78 (SUM(out)*1000/SUM(ms))", afternoon.TPSAvg)
	}
	if afternoon.TPSP50 == nil || *afternoon.TPSP50 != 52.0 {
		t.Fatalf("P0-2 failed: afternoon pool TPSP50 = %v, want exact 52.0", afternoon.TPSP50)
	}

	// 4. P1-4 + P2-8: Same-day PeriodReport (preset=yesterday) MUST reconcile 100% with DailyReport!
	exactPeriod := []ExactUsageQuantileRow{exactDaily[0], exactDaily[1], exactDaily[2], exactDaily[4]}
	periodRep := BuildPeriodReport(PeriodBuildInput{
		Preset:         PeriodPresetYesterday,
		StartDate:      "2026-12-24",
		EndDate:        "2026-12-24",
		Dates:          []string{"2026-12-24"},
		Timezone:       "Asia/Shanghai",
		Now:            now,
		Config:         cfg,
		Accounts:       accounts,
		DailyReports:   []*DailyReport{dailyRep},
		ExactQuantiles: exactPeriod,
	})

	if periodRep.PoolSummary.TotalRequests != dailyRep.PoolSummary.TotalRequests ||
		periodRep.PoolSummary.TotalSuccess != dailyRep.PoolSummary.TotalSuccess {
		t.Fatalf("Daily vs Yesterday Period request mismatch: daily=%d period=%d",
			dailyRep.PoolSummary.TotalRequests, periodRep.PoolSummary.TotalRequests)
	}
	if periodRep.PoolSummary.OverallCacheHitRatePct == nil || dailyRep.PoolSummary.OverallCacheHitRatePct == nil ||
		*periodRep.PoolSummary.OverallCacheHitRatePct != *dailyRep.PoolSummary.OverallCacheHitRatePct {
		t.Fatalf("Daily vs Yesterday Period cache rate mismatch: daily=%v period=%v",
			dailyRep.PoolSummary.OverallCacheHitRatePct, periodRep.PoolSummary.OverallCacheHitRatePct)
	}
	// Exact pool TPS = (19600+40000+30000)*1000 / (980000+500000+500000) = 89600000 / 1980000 = 45.25
	if periodRep.PoolSummary.OverallTPSAvg == nil || dailyRep.PoolSummary.OverallTPSAvg == nil ||
		*periodRep.PoolSummary.OverallTPSAvg != *dailyRep.PoolSummary.OverallTPSAvg ||
		math.Abs(*periodRep.PoolSummary.OverallTPSAvg-45.25) > 0.01 {
		t.Fatalf("P1-4 Daily vs Yesterday Period overall_tps_avg mismatch: daily=%v period=%v want=45.25",
			dailyRep.PoolSummary.OverallTPSAvg, periodRep.PoolSummary.OverallTPSAvg)
	}
	if periodRep.PoolSummary.TTFTP95Ms == nil || *periodRep.PoolSummary.TTFTP95Ms != 19200 {
		t.Fatalf("P0-2 Period pool TTFT P95 = %v, want exact 19200", periodRep.PoolSummary.TTFTP95Ms)
	}
	if periodRep.DailyTrend[0].TTFTP95Ms == nil || *periodRep.DailyTrend[0].TTFTP95Ms != 19200 {
		t.Fatalf("P0-2 Period DailyTrend[0] TTFT P95 = %v, want exact 19200 from DailyPoolSummary", periodRep.DailyTrend[0].TTFTP95Ms)
	}

	var p136, p159 *PeriodAccountReport
	for i := range periodRep.Accounts {
		switch periodRep.Accounts[i].AccountID {
		case 136:
			p136 = &periodRep.Accounts[i]
		case 159:
			p159 = &periodRep.Accounts[i]
		}
	}
	if p136 == nil || p136.Totals.TTFTP95Ms == nil || *p136.Totals.TTFTP95Ms != 57536 {
		t.Fatalf("P0-2 Period #136 TTFT P95 = %v, want 57536", p136)
	}
	if p136.Totals.CacheEligibleHitRatePct == nil || d136.Totals.CacheEligibleHitRatePct == nil ||
		*p136.Totals.CacheEligibleHitRatePct != *d136.Totals.CacheEligibleHitRatePct {
		t.Fatalf("P2-8 Period #136 cache_eligible_hit_rate_pct (%v) must match Daily (%v)",
			p136.Totals.CacheEligibleHitRatePct, d136.Totals.CacheEligibleHitRatePct)
	}
	if p159 == nil || !p159.IsDeleted || p159.Status != "deleted" ||
		p159.RechargeRecommendation.Tier != RechargeTierExcludedDisabled || p159.PeriodScore != nil {
		t.Fatalf("P1-3 Period soft-deleted #159 must be excluded from recharge, got %+v", p159)
	}
}

// TestProdFix_P15_EnrichBatchDoesNotOverwriteWindowPenalties verifies that EnrichBatch never
// overwrites queried-window m.TPSPenalty / m.TTFTPenalty (e.g. 7d healthy or 1h idle) with
// 15m/1h/6h dynamic scoring penalties, keeping 6h penalties strictly in m.ScoreBreakdown.
func TestProdFix_P15_EnrichBatchDoesNotOverwriteWindowPenalties(t *testing.T) {
	svc, repo, _, _, _ := newTestServiceHarness(t)
	now := svc.nowFunc()

	// Make account 101 slow in 6h overview (14 TPS + 14s TTFT Avg -> triggers both 6h scoring penalties).
	slowTTFT := 14000
	slowP95 := 18000
	slowTPS := 14.0
	repo.usageMulti[101] = MultiWindowUsageRow{
		AccountID: 101,
		Short: WindowUsageStats{
			SuccessCount: 15, TTFTSampleCount: 15, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowP95,
			TPSSampleCount: 15, TPSP50: &slowTPS, TPSOutputTokens: 2100, TPSDecodeMs: 150000,
		},
		Medium: WindowUsageStats{
			SuccessCount: 30, TTFTSampleCount: 30, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowP95,
			TPSSampleCount: 30, TPSP50: &slowTPS, TPSOutputTokens: 4200, TPSDecodeMs: 300000,
		},
		Long: WindowUsageStats{
			SuccessCount: 60, TTFTSampleCount: 60, TTFTAvgMs: &slowTTFT, TTFTP50Ms: &slowTTFT, TTFTP95Ms: &slowP95,
			TPSSampleCount: 60, TPSP50: &slowTPS, TPSOutputTokens: 8400, TPSDecodeMs: 600000,
		},
	}

	// Simulate a 7d healthy window (TPSPenalty=0, TTFTPenalty=0) and a 1h idle window (0 requests, 0 penalty).
	base7d := map[string]telemetry.AccountQualityMetric{
		"101": {
			AccountID:      101,
			TotalRequests:  500,
			SuccessCount:   500,
			TPSSampleCount: 400,
			TPSEffective:   dailyFloatPtr(32.5),
			TPSPenalty:     0,
			TTFTAvgMs:      dailyIntPtr(3200),
			TTFTPenalty:    0,
		},
	}
	enriched := svc.EnrichBatch(context.Background(), base7d, nil, now)
	m101 := enriched["101"]
	if m101.TPSPenalty != 0 || m101.TTFTPenalty != 0 {
		t.Fatalf("P1-5 failed: EnrichBatch overwrote healthy window penalties: tps_pen=%.2f ttft_pen=%.2f",
			m101.TPSPenalty, m101.TTFTPenalty)
	}
	if m101.ScoreBreakdown == nil || m101.ScoreBreakdown.TPSPenalty <= 0 || m101.ScoreBreakdown.TTFTPenalty <= 0 {
		t.Fatalf("P1-5 failed: expected 6h scoring penalties preserved in ScoreBreakdown, got %+v", m101.ScoreBreakdown)
	}

	// Idle 1h window (0 requests) must also remain 0 penalty at top level.
	base1hIdle := map[string]telemetry.AccountQualityMetric{
		"101": {AccountID: 101, TotalRequests: 0, TPSPenalty: 0, TTFTPenalty: 0},
	}
	enrichedIdle := svc.EnrichBatch(context.Background(), base1hIdle, nil, now)
	if enrichedIdle["101"].TPSPenalty != 0 || enrichedIdle["101"].TTFTPenalty != 0 {
		t.Fatalf("P1-5 failed: idle window got non-zero top-level penalties: %+v", enrichedIdle["101"])
	}
}

// TestProdFix_P16_OverviewCacheNumeratorParityAndV2TPSWeights verifies:
// - overview item CacheHitRatePct strictly equals CacheReadTokens / CacheTotalInputTokens * 100;
// - ScoringCacheHitRatePct carries the 15m/1h/6h adaptive weighted eligible rate (and propagates to ToLite);
// - v2EvaluateTPS uses v2AdaptiveWindowWeights so 1 sparse 15m outlier cannot hijack 100 normal 6h samples;
// - overview.summary.avg_tps uses raw SUM(TPSOutputTokens)*1000/SUM(TPSDecodeMs).
func TestProdFix_P16_OverviewCacheNumeratorParityAndV2TPSWeights(t *testing.T) {
	svc, repo, _, _, _ := newTestServiceHarness(t)

	// Replicate #383: 15m eligible cache=90%, 6h raw total cache = 763,300 / 1,000,000 = 76.33%.
	p50, p95 := 1200, 2400
	tps15mOutlier := 10.0 // 1 slow sample in 15m
	tps6hNormal := 60.0   // 100 fast samples in 6h
	repo.usageMulti[101] = MultiWindowUsageRow{
		AccountID: 101,
		Short: WindowUsageStats{
			SuccessCount: 6, TTFTSampleCount: 6, TTFTAvgMs: &p50, TTFTP50Ms: &p50, TTFTP95Ms: &p95,
			TPSSampleCount: 1, TPSP50: &tps15mOutlier, TPSOutputTokens: 100, TPSDecodeMs: 10000,
			InputTokens: 10000, CacheReadTokens: 90000, CacheEligibleRequests: 6, CacheEligibleInputTokens: 100000,
		},
		Medium: WindowUsageStats{
			SuccessCount: 12, TTFTSampleCount: 12, TTFTAvgMs: &p50, TTFTP50Ms: &p50, TTFTP95Ms: &p95,
			TPSSampleCount: 10, TPSP50: &tps6hNormal, TPSOutputTokens: 6000, TPSDecodeMs: 100000,
			InputTokens: 40000, CacheReadTokens: 160000, CacheEligibleRequests: 12, CacheEligibleInputTokens: 200000,
		},
		Long: WindowUsageStats{
			SuccessCount: 105, TTFTSampleCount: 105, TTFTAvgMs: &p50, TTFTP50Ms: &p50, TTFTP95Ms: &p95,
			TPSSampleCount: 100, TPSP50: &tps6hNormal, TPSOutputTokens: 60000, TPSDecodeMs: 1000000, // 60 TPS
			InputTokens: 236700, CacheReadTokens: 763300, CacheEligibleRequests: 100, CacheEligibleInputTokens: 980000,
		},
	}

	ov, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview failed: %v", err)
	}
	var item101 *AccountScoringOverviewItem
	for i := range ov.Accounts {
		if ov.Accounts[i].AccountID == 101 {
			item101 = &ov.Accounts[i]
			break
		}
	}
	if item101 == nil {
		t.Fatal("account 101 missing from overview")
	}
	// CacheHitRatePct MUST equal exact 6h raw 763300 / 1000000 * 100 = 76.33%
	if item101.CacheHitRatePct == nil || math.Abs(*item101.CacheHitRatePct-76.33) > 0.01 {
		t.Fatalf("P1-6 failed: overview cache_hit_rate_pct=%v, want exact 6h raw 76.33", item101.CacheHitRatePct)
	}
	// ScoringCacheHitRatePct must carry the 15m/1h/6h weighted eligible rate (> 76.33%)
	if item101.ScoringCacheHitRatePct == nil || *item101.ScoringCacheHitRatePct <= *item101.CacheHitRatePct {
		t.Fatalf("P1-6 failed: expected scoring_cache_hit_rate_pct > 76.33, got %v", item101.ScoringCacheHitRatePct)
	}
	// ScoreBreakdown.ToLite() must carry ScoringCacheHitRatePct for the Detail Drawer (P2-8)
	lite := item101.ScoreBreakdown.ToLite()
	if lite.ScoringCacheHitRatePct == nil || *lite.ScoringCacheHitRatePct != *item101.ScoringCacheHitRatePct {
		t.Fatalf("P2-8 failed: ToLite().ScoringCacheHitRatePct=%v want %v", lite.ScoringCacheHitRatePct, item101.ScoringCacheHitRatePct)
	}
	// v2EvaluateTPS with v2AdaptiveWindowWeights: 1 sparse 15m sample (10 TPS) must NOT hijack 100 6h samples (60 TPS)!
	// Under old v1 weights (0.50 short weight with dampK=2), 1 sample got ~1/3 weight dragging TPS down to ~40;
	// under v2AdaptiveWindowWeights (targetBudget=50), 1 sample gets ~1/(1+9*0.7+90*0.4*... ) <= 4% weight -> TPS stays >= 55!
	if item101.TPSEffective == nil || *item101.TPSEffective < 54.0 {
		t.Fatalf("P1-6 failed: 1 sparse 15m outlier hijacked v2EvaluateTPS: got %.2f, want >= 54.0", derefFloat(item101.TPSEffective))
	}
	// Summary AvgTPS uses raw 6h tokens/ms (60000*1000/1000000 = 60.0)
	if ov.Summary.AvgTPS == nil || math.Abs(*ov.Summary.AvgTPS-60.0) > 0.01 {
		t.Fatalf("P1-6 failed: overview.summary.avg_tps = %v, want 60.0 from raw 6h tokens/ms", ov.Summary.AvgTPS)
	}
}

// TestProdFix_P17_ScheduledTestPassRateIncludesBalanceFailsWhileScoringExempts verifies:
// - #120 style (54 pass + 18 balance fail): scheduled_test_pass_rate_pct == 75.0%, balance_fail_count == 18,
//   yet daily/period scoring exempts those 18 balance failures.
// - #124 style (0 pass + 72 balance fail): scheduled_test_pass_rate_pct == 0.0% (NOT nil!), balance_fail_count == 72,
//   ProbeAllFailed (non-balance) == false while IsBalanceExhausted == true in realtime health.
// - 0 tests: scheduled_test_pass_rate_pct == nil.
func TestProdFix_P17_ScheduledTestPassRateIncludesBalanceFailsWhileScoringExempts(t *testing.T) {
	svc, repo, _, _, _ := newTestServiceHarness(t)
	now := svc.nowFunc()
	lat := int64(2000)
	testedAt := now.Add(-5 * time.Minute)
	balAt := now.Add(-2 * time.Minute)

	// Account 101: #120 style (54 pass, 18 balance fail -> 75.0% real pass rate)
	repo.schedTests[101] = ScheduledTestAggRow{
		AccountID:              101,
		PlanCount:              1,
		HasEnabledPlan:         true,
		LatestLatencyMs:        &lat,
		LatestStatus:           "success",
		LatestCreatedAt:        &testedAt,
		WindowTotalCount:       72,
		WindowSuccessCount:     54,
		WindowFailCount:        18,
		WindowBalanceFailCount: 18,
		AvgLatencyMs:           &lat,
		P50LatencyMs:           &lat,
		P95LatencyMs:           &lat,
	}
	// Account 102: #124 style (0 pass, 72 balance fail -> 0.0% real pass rate, NOT nil!)
	repo.schedTests[102] = ScheduledTestAggRow{
		AccountID:              102,
		PlanCount:              1,
		HasEnabledPlan:         true,
		WindowTotalCount:       72,
		WindowSuccessCount:     0,
		WindowFailCount:        72,
		WindowBalanceFailCount: 72,
		RecentBalanceFailCount: 72,
		LatestBalanceFailAt:    &balAt,
	}
	// Account 103: 0 tests -> nil pass rate
	delete(repo.schedTests, 103)

	ov, err := svc.GetOverview(context.Background(), OverviewFilter{IncludeDisabled: true, Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview failed: %v", err)
	}
	byID := make(map[int64]AccountScoringOverviewItem)
	for _, a := range ov.Accounts {
		byID[a.AccountID] = a
	}

	a101 := byID[101]
	if a101.ScheduledTestPassRatePct == nil || *a101.ScheduledTestPassRatePct != 75.0 || a101.ScheduledTestBalanceFailCount != 18 {
		t.Fatalf("P1-7 #120 style failed: pass_rate=%v bal_fails=%d, want 75.0%% and 18",
			a101.ScheduledTestPassRatePct, a101.ScheduledTestBalanceFailCount)
	}
	a102 := byID[102]
	if a102.ScheduledTestPassRatePct == nil || *a102.ScheduledTestPassRatePct != 0.0 || a102.ScheduledTestBalanceFailCount != 72 {
		t.Fatalf("P1-7 #124 style failed: pass_rate=%v bal_fails=%d, want 0.0%% (non-nil) and 72",
			a102.ScheduledTestPassRatePct, a102.ScheduledTestBalanceFailCount)
	}
	a103 := byID[103]
	if a103.ScheduledTestPassRatePct != nil {
		t.Fatalf("P1-7 0-sample edge case failed: expected nil pass_rate, got %v", *a103.ScheduledTestPassRatePct)
	}

	// Verify realtime v2 health: 72 balance fails triggers IsBalanceExhausted=true, NOT non-balance ProbeAllFailed!
	health102 := AssessV2Health(V2HealthInput{
		Account:          repo.accounts[1],
		Latency:          LatencySignal{WindowTotalCount: 72, WindowSuccessCount: 0, WindowFailCount: 72, WindowBalanceFailCount: 72, RecentBalanceFailCount: 72, LatestBalanceFailAt: &balAt},
		FailRecentHours:  2.0,
		OnlineRecoverySucc: 2,
	}, now)
	if !health102.IsBalanceExhausted || health102.ProbeAllFailed {
		t.Fatalf("P1-7 health failed: expected IsBalanceExhausted=true ProbeAllFailed=false, got exhausted=%v allFailed=%v",
			health102.IsBalanceExhausted, health102.ProbeAllFailed)
	}

	// Verify daily report exposes truthful 0% pass rate AND TestBalanceFailCount=72,
	// while NOT triggering stop_topup solely due to balance-insufficient scheduled tests!
	dayStart := now.Add(-24 * time.Hour)
	dailyRep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               now,
		Now:                  now.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{repo.accounts[1]},
		HourlyUsage: map[int64][]HourlyUsageRow{
			102: {{AccountID: 102, HourIdx: 12, SuccessCount: 15, TTFTSampleCount: 15, TTFTAvgMs: dailyIntPtr(1200), TTFTP50Ms: dailyIntPtr(1000), TTFTP95Ms: dailyIntPtr(2000)}},
		},
		ScheduledTests: map[int64]ScheduledTestAggRow{102: repo.schedTests[102]},
	})
	d102 := dailyRep.Accounts[0]
	if d102.Totals.TestPassRatePct == nil || *d102.Totals.TestPassRatePct != 0.0 || d102.Totals.TestBalanceFailCount != 72 {
		t.Fatalf("P1-7 daily display failed: pass_rate=%v bal_fails=%d, want 0.0%% and 72",
			d102.Totals.TestPassRatePct, d102.Totals.TestBalanceFailCount)
	}
	if d102.RechargeRecommendation.Tier == RechargeTierStopTopup {
		t.Fatalf("P1-7 daily exemption failed: balance-only test failures must NOT trigger stop_topup, got %+v", d102.RechargeRecommendation)
	}
	if !strings.Contains(d102.AnomalyAttribution.Summary, "含余额不足 72 次") {
		t.Fatalf("Minor #4 failed: expected balance-fail suffix in daily summary, got %q", d102.AnomalyAttribution.Summary)
	}
}

type windowFailOpenTestRepo struct {
	*mockFeatureRepo
	windowAccErr       error
	windowAccounts     []telemetry.AccountRuntimeRow
	dailyExactCalls    int
	periodExactCalls   int
	dailyExactRows     []ExactUsageQuantileRow
	periodExactRows    []ExactUsageQuantileRow
}

func (r *windowFailOpenTestRepo) QueryAccountsForWindow(ctx context.Context, start, end time.Time) ([]telemetry.AccountRuntimeRow, error) {
	if r.windowAccErr != nil {
		return nil, r.windowAccErr
	}
	if len(r.windowAccounts) > 0 {
		return r.windowAccounts, nil
	}
	return r.QueryAllActiveAccounts(ctx)
}

func (r *windowFailOpenTestRepo) QueryDailyExactQuantilesBatch(ctx context.Context, accountIDs []int64, dayStart, dayEnd time.Time) ([]ExactUsageQuantileRow, error) {
	r.dailyExactCalls++
	return r.dailyExactRows, nil
}

func (r *windowFailOpenTestRepo) QueryPeriodExactQuantilesBatch(ctx context.Context, accountIDs []int64, start, end time.Time) ([]ExactUsageQuantileRow, error) {
	r.periodExactCalls++
	return r.periodExactRows, nil
}

// TestProdFix_BlindReviewRegressions verifies all blind-review fixes:
// - Blocker 1: QueryAccountsForWindow timeout/error fails open to QueryAllActiveAccounts (no HTTP 500)
// - Major 2: Multi-day shared.accounts soft-deleted account with 0 requests/0 exempt errors does NOT pollute single-day snapshot
// - Major 4: Soft-deleted account Chinese anomaly summary in Daily & Period reports says soft-deleted (not manually disabled)
// - Minor 1: 4-period pool TPSSampleCount & TPSAvg share the exact same cohort when poolPeriodExact[i] is present
// - Minor 2: Single-day GetPeriodReport reuses dailyReports[0] exact quantiles (0 QueryPeriodExactQuantilesBatch calls),
//            and multi-day TTL skew clamps TPSSampleCount <= SuccessCount
func TestProdFix_BlindReviewRegressions(t *testing.T) {
	_, baseRepo, syncClient, store, cfgStore := newTestServiceHarness(t)
	now := time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC)

	// 1. Blocker 1: QueryAccountsForWindow fails -> GetDailyReport and GetPeriodReport fail open to active accounts.
	extRepo := &windowFailOpenTestRepo{
		mockFeatureRepo: baseRepo,
		windowAccErr:    errors.New("canceling statement due to statement timeout"),
		dailyExactRows: []ExactUsageQuantileRow{
			{AccountID: 101, PeriodIdx: -1, SuccessCount: 25, TTFTSampleCount: 25, TTFTP95Ms: dailyIntPtr(9876), TPSSampleCount: 20, TPSP50: dailyFloatPtr(44.5), TPSOutputTokens: 20000, TPSDecodeMs: 500000},
			{AccountID: 0, PeriodIdx: -1, SuccessCount: 25, TTFTSampleCount: 25, TTFTP95Ms: dailyIntPtr(9876), TPSSampleCount: 20, TPSP50: dailyFloatPtr(44.5), TPSOutputTokens: 20000, TPSDecodeMs: 500000},
		},
	}
	baseRepo.hourlyUsage = map[int64][]HourlyUsageRow{
		101: {
			{AccountID: 101, HourIdx: 12, SuccessCount: 25, TTFTSampleCount: 25, TTFTAvgMs: dailyIntPtr(2000), TTFTP50Ms: dailyIntPtr(1800), TTFTP95Ms: dailyIntPtr(3000), TPSSampleCount: 20, TPSP50: dailyFloatPtr(44.5), TPSOutputTokens: 20000, TPSDecodeMs: 500000},
		},
	}
	svc := NewService(extRepo, store, cfgStore, syncClient, nil)
	svc.nowFunc = func() time.Time { return now }

	dailyRep, err := svc.GetDailyReport(context.Background(), "2026-12-24", "Asia/Shanghai", true)
	if err != nil {
		t.Fatalf("Blocker 1 failed: GetDailyReport returned error instead of failing open: %v", err)
	}
	if dailyRep.PoolSummary.TTFTP95Ms == nil || *dailyRep.PoolSummary.TTFTP95Ms != 9876 {
		t.Fatalf("expected daily exact pool TTFT P95 = 9876, got %v", dailyRep.PoolSummary.TTFTP95Ms)
	}

	// Minor 2: Single-day GetPeriodReport (preset=yesterday) reuses cached dailyReports[0] with 0 QueryPeriodExactQuantilesBatch calls!
	periodYesterday, err := svc.GetPeriodReport(context.Background(), PeriodPresetYesterday, "", "", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("Blocker 1 failed: GetPeriodReport returned error instead of failing open: %v", err)
	}
	if extRepo.periodExactCalls != 0 {
		t.Fatalf("Minor 2 failed: single-day preset=yesterday should reuse dailyReports[0] without calling QueryPeriodExactQuantilesBatch, got %d calls", extRepo.periodExactCalls)
	}
	if periodYesterday.PoolSummary.TTFTP95Ms == nil || *periodYesterday.PoolSummary.TTFTP95Ms != 9876 {
		t.Fatalf("Minor 2 failed: single-day period did not inherit DailyPoolSummary.TTFTP95Ms=9876, got %v", periodYesterday.PoolSummary.TTFTP95Ms)
	}

	// 2. Major 2 & Major 4: Zero-traffic soft-deleted account in shared.accounts must NOT pollute single-day report,
	//    while an active-traffic soft-deleted account IS included with soft-deleted Chinese summary (not "已手动停用").
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dayStart := time.Date(2026, 12, 24, 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)
	accsWithDeleted := []telemetry.AccountRuntimeRow{
		{ID: 101, Name: "active-101", Platform: "openai", Status: "active", Priority: 1, Schedulable: true},
		{ID: 159, Name: "deleted-with-traffic", Platform: "openai", Status: "active", Priority: 50, IsDeleted: true},
		{ID: 160, Name: "deleted-zero-on-this-day", Platform: "openai", Status: "active", Priority: 50, IsDeleted: true},
	}
	dRep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-24",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             accsWithDeleted,
		HourlyUsage: map[int64][]HourlyUsageRow{
			101: {{AccountID: 101, HourIdx: 14, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: dailyIntPtr(1500), TTFTP50Ms: dailyIntPtr(1200), TTFTP95Ms: dailyIntPtr(2500), TPSSampleCount: 100, TPSP50: dailyFloatPtr(50.0), TPSOutputTokens: 50000, TPSDecodeMs: 1000000}},
			159: {{AccountID: 159, HourIdx: 14, SuccessCount: 20, TTFTSampleCount: 20, TTFTAvgMs: dailyIntPtr(1500), TTFTP50Ms: dailyIntPtr(1200), TTFTP95Ms: dailyIntPtr(2500), E2ETPSSampleCount: 20, E2ETPSOutputTokens: 4000, E2ETPSDurationMs: 200000}},
		},
		ExactQuantiles: []ExactUsageQuantileRow{
			// Minor 1: Pool afternoon exact row has 100 streaming samples (50000/1000000 = 50.0 TPS) + 20 e2e samples.
			// ResolveEffectiveTPS selects the streaming cohort (100 samples, 50.0 TPS) so TPSSampleCount and TPSAvg match 100%!
			{AccountID: 0, PeriodIdx: 2, SuccessCount: 120, TTFTSampleCount: 120, TTFTP95Ms: dailyIntPtr(2500), TPSSampleCount: 100, TPSP50: dailyFloatPtr(50.0), TPSOutputTokens: 50000, TPSDecodeMs: 1000000, E2ETPSSampleCount: 20, E2ETPSOutputTokens: 4000, E2ETPSDurationMs: 200000},
		},
	})

	if dRep.PoolSummary.TotalAccounts != 2 || len(dRep.Accounts) != 2 {
		t.Fatalf("Major 2 failed: zero-traffic soft-deleted #160 polluted daily report: total_accounts=%d len=%d, want 2",
			dRep.PoolSummary.TotalAccounts, len(dRep.Accounts))
	}
	if dRep.PoolSummary.TierCounts[RechargeTierExcludedDisabled] != 1 {
		t.Fatalf("Major 2 failed: excluded_disabled tier count = %d, want 1 (only #159, not #160)",
			dRep.PoolSummary.TierCounts[RechargeTierExcludedDisabled])
	}
	var found159 *DailyAccountReport
	for i := range dRep.Accounts {
		if dRep.Accounts[i].AccountID == 160 {
			t.Fatal("Major 2 failed: #160 should not appear in daily report accounts")
		}
		if dRep.Accounts[i].AccountID == 159 {
			found159 = &dRep.Accounts[i]
		}
	}
	if found159 == nil || found159.AnomalyAttribution.Summary != "账号已软删除，历史流量计入全池对账，不参与评估" {
		t.Fatalf("Major 4 failed: daily soft-deleted summary = %q, want soft-deleted text", found159.AnomalyAttribution.Summary)
	}
	// Minor 1: Afternoon pool summary must have TPSSampleCount=100 AND TPSAvg=50.0 (same exact SQL cohort, not mixed E2E 45.0).
	aft := dRep.PeriodSummary[2]
	if aft.TPSSampleCount != 100 || aft.TPSAvg == nil || *aft.TPSAvg != 50.0 {
		t.Fatalf("Minor 1 failed: afternoon pool TPS cohort mismatch: samples=%d avg=%v, want 100 and 50.0", aft.TPSSampleCount, aft.TPSAvg)
	}

	// 3. Major 2, Major 4, and Minor 2 (TTL skew clamp) on PeriodReport:
	pRep := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPreset7D,
		StartDate:    "2026-12-23",
		EndDate:      "2026-12-24",
		Dates:        []string{"2026-12-23", "2026-12-24"},
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       telemetry.DefaultConfig(),
		Accounts:     accsWithDeleted,
		DailyReports: []*DailyReport{nil, dRep},
		ExactQuantiles: []ExactUsageQuantileRow{
			// Simulate live DB having 105 TPS samples while cached daily snapshot had 100 successes (TTL skew)
			{AccountID: 101, PeriodIdx: -1, SuccessCount: 105, TTFTSampleCount: 105, TTFTP95Ms: dailyIntPtr(2600), TPSSampleCount: 105, TPSP50: dailyFloatPtr(51.0), TPSOutputTokens: 52500, TPSDecodeMs: 1050000},
		},
	})
	if pRep.PoolSummary.TotalAccounts != 2 || len(pRep.Accounts) != 2 {
		t.Fatalf("Major 2 failed in period report: zero-traffic soft-deleted #160 leaked: total=%d", pRep.PoolSummary.TotalAccounts)
	}
	for _, a := range pRep.Accounts {
		if a.AccountID == 159 && a.AnomalyAttribution.Summary != "账号已软删除，历史流量计入全池对账，不参与评估" {
			t.Fatalf("Major 4 failed: period soft-deleted summary = %q", a.AnomalyAttribution.Summary)
		}
		if a.AccountID == 101 && a.Totals.TPSSampleCount > a.Totals.SuccessCount {
			t.Fatalf("Minor 2 failed: period TPSSampleCount (%d) exceeded SuccessCount (%d) under TTL skew",
				a.Totals.TPSSampleCount, a.Totals.SuccessCount)
		}
	}
}
