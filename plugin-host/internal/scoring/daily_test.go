package scoring

import (
	"math"
	"strings"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

func makeHourlyUniformUsage(accountID int64, hours []int, succPerHour int64, ttftP50, ttftP95, durP50, durP95 int) []HourlyUsageRow {
	rows := make([]HourlyUsageRow, 0, len(hours))
	for _, h := range hours {
		rows = append(rows, HourlyUsageRow{
			AccountID:       accountID,
			HourIdx:         h,
			SuccessCount:    succPerHour,
			TTFTSampleCount: succPerHour,
			TTFTAvgMs:       intPtr((ttftP50 + ttftP95) / 2),
			TTFTP50Ms:       intPtr(ttftP50),
			TTFTP95Ms:       intPtr(ttftP95),
			DurationP50Ms:   intPtr(durP50),
			DurationP95Ms:   intPtr(durP95),
		})
	}
	return rows
}

func all24Hours() []int {
	h := make([]int, 24)
	for i := 0; i < 24; i++ {
		h[i] = i
	}
	return h
}

func TestBuildDailyReport_AllRechargeTiersAndRanking(t *testing.T) {
	loc := time.FixedZone("Asia/Shanghai", 8*3600)
	dayStart := time.Date(2026, 11, 24, 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(15 * time.Minute) // finalized next day 00:15

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "star-claude", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 4, Schedulable: true},
		{ID: 2, Name: "mid-claude", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 20, Schedulable: true},
		{ID: 3, Name: "warn-openai", Platform: "openai", Type: "apikey", Status: "active", Priority: 35, Schedulable: true},
		{ID: 4, Name: "dead-openai", Platform: "openai", Type: "apikey", Status: "active", Priority: 80, Schedulable: true},
		{ID: 5, Name: "backup-openai", Platform: "openai", Type: "apikey", Status: "active", Priority: 50, Schedulable: true},
		{ID: 6, Name: "disabled-claude", Platform: "anthropic", Type: "oauth", Status: "disabled", Priority: 100, Schedulable: false},
	}

	hourlyUsage := map[int64][]HourlyUsageRow{
		// Account 1: 2400 requests across all 24h, super fast & clean -> strong_topup
		1: makeHourlyUniformUsage(1, all24Hours(), 100, 450, 1100, 3500, 7000),
		// Account 2: 50 requests (medium confidence, below strong_topup 80 req threshold) -> maintain
		2: makeHourlyUniformUsage(2, []int{9, 10, 14, 15, 20}, 10, 600, 1400, 4000, 8000),
		// Account 3: 160 requests with ~7% 429/5xx errors -> reduce_observe
		3: makeHourlyUniformUsage(3, []int{2, 3, 9, 10, 14, 15, 20, 21}, 18, 900, 2400, 6000, 14000),
		// Account 4: 100 successes + 30 errors (incl. 4 auth errors) -> stop_topup
		4: makeHourlyUniformUsage(4, []int{8, 9, 14, 15, 20}, 20, 1200, 3500, 7000, 18000),
		// Account 5: only 4 requests total -> insufficient_data
		5: makeHourlyUniformUsage(5, []int{3}, 4, 500, 1000, 3000, 6000),
		// Account 6: disabled with legacy usage -> excluded_disabled
		6: makeHourlyUniformUsage(6, []int{1}, 50, 500, 1000, 3000, 6000),
	}

	hourlyErrors := map[int64][]HourlyErrorRow{
		1: {
			{AccountID: 1, HourIdx: 21, ErrorCount: 10, RecoveredFailoverCount: 6, ClientVisibleErrorCount: 4, Error429Count: 10},
		},
		2: {
			{AccountID: 2, HourIdx: 15, ErrorCount: 1, ClientVisibleErrorCount: 1, Error429Count: 1},
		},
		3: {
			{AccountID: 3, HourIdx: 14, ErrorCount: 4, RecoveredFailoverCount: 2, ClientVisibleErrorCount: 2, Error429Count: 3, Error5xxCount: 1},
			{AccountID: 3, HourIdx: 20, ErrorCount: 5, RecoveredFailoverCount: 2, ClientVisibleErrorCount: 3, Error429Count: 3, Error5xxCount: 2},
			{AccountID: 3, HourIdx: 21, ErrorCount: 4, RecoveredFailoverCount: 1, ClientVisibleErrorCount: 3, Error429Count: 2, ErrorTimeoutCount: 2},
		},
		4: {
			{AccountID: 4, HourIdx: 14, ErrorCount: 10, ClientVisibleErrorCount: 10, ErrorAuthCount: 4, Error5xxCount: 6},
			{AccountID: 4, HourIdx: 20, ErrorCount: 20, ClientVisibleErrorCount: 20, ErrorTimeoutCount: 12, Error5xxCount: 8},
		},
	}

	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             accounts,
		HourlyUsage:          hourlyUsage,
		HourlyErrors:         hourlyErrors,
	})

	if rep.IsPartialDay {
		t.Fatalf("expected IsPartialDay=false, got true")
	}
	if !rep.IsFinalized {
		t.Fatalf("expected IsFinalized=true after dayEnd+5m")
	}
	if len(rep.PeriodSummary) != 4 {
		t.Fatalf("expected 4 pool periods, got %d", len(rep.PeriodSummary))
	}
	expectedPeriods := []struct{ key, label string }{
		{"night_00_06", "凌晨 (00-06)"},
		{"morning_06_12", "上午 (06-12)"},
		{"afternoon_12_18", "下午高峰 (12-18)"},
		{"evening_18_24", "晚间高峰 (18-24)"},
	}
	for i, ep := range expectedPeriods {
		if rep.PeriodSummary[i].Period != ep.key || rep.PeriodSummary[i].Label != ep.label {
			t.Errorf("period[%d] = (%q, %q), want (%q, %q)", i, rep.PeriodSummary[i].Period, rep.PeriodSummary[i].Label, ep.key, ep.label)
		}
	}

	byID := make(map[int64]DailyAccountReport, len(rep.Accounts))
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
		if len(a.Hourly) != 24 {
			t.Errorf("account %d: expected 24 hourly buckets, got %d", a.AccountID, len(a.Hourly))
		}
		if len(a.Periods) != 4 {
			t.Errorf("account %d: expected 4 period stats, got %d", a.AccountID, len(a.Periods))
		}
	}

	// Account 1: strong_topup
	a1 := byID[1]
	if a1.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Errorf("acc 1 tier = %q, want %q (score=%v, reasons=%v)", a1.RechargeRecommendation.Tier, RechargeTierStrongTopup, a1.DailyScore, a1.RechargeRecommendation.Reasons)
	}
	if a1.RechargeRecommendation.Label != "强烈推荐加仓" {
		t.Errorf("acc 1 label = %q, want 强烈推荐加仓", a1.RechargeRecommendation.Label)
	}
	if a1.DailyGrade != "S" {
		t.Errorf("acc 1 grade = %q, want S", a1.DailyGrade)
	}
	if a1.RankOverall == nil || *a1.RankOverall != 1 {
		t.Errorf("acc 1 rank_overall = %v, want 1", a1.RankOverall)
	}
	if a1.RankInPlatform == nil || *a1.RankInPlatform != 1 || a1.PlatformPercentile == nil || *a1.PlatformPercentile != 100.0 {
		t.Errorf("acc 1 platform rank/pct = (%v, %v), want (1, 100.0)", a1.RankInPlatform, a1.PlatformPercentile)
	}
	if a1.RechargeRecommendation.VolumeTier != VolumeTierCoreHigh {
		t.Errorf("acc 1 volume_tier = %q, want %q", a1.RechargeRecommendation.VolumeTier, VolumeTierCoreHigh)
	}

	// Account 2: maintain
	a2 := byID[2]
	if a2.RechargeRecommendation.Tier != RechargeTierMaintain {
		t.Errorf("acc 2 tier = %q, want %q (reasons=%v)", a2.RechargeRecommendation.Tier, RechargeTierMaintain, a2.RechargeRecommendation.Reasons)
	}
	if a2.RechargeRecommendation.Label != "正常维持" {
		t.Errorf("acc 2 label = %q, want 正常维持", a2.RechargeRecommendation.Label)
	}
	if a2.RankInPlatform == nil || *a2.RankInPlatform != 2 {
		t.Errorf("acc 2 rank_in_platform = %v, want 2", a2.RankInPlatform)
	}

	// Account 3: reduce_observe
	a3 := byID[3]
	if a3.RechargeRecommendation.Tier != RechargeTierReduceObserve {
		t.Errorf("acc 3 tier = %q, want %q (score=%v, reasons=%v)", a3.RechargeRecommendation.Tier, RechargeTierReduceObserve, a3.DailyScore, a3.RechargeRecommendation.Reasons)
	}
	if a3.RechargeRecommendation.Label != "降额观察" {
		t.Errorf("acc 3 label = %q, want 降额观察", a3.RechargeRecommendation.Label)
	}

	// Account 4: stop_topup
	a4 := byID[4]
	if a4.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Errorf("acc 4 tier = %q, want %q (score=%v, reasons=%v)", a4.RechargeRecommendation.Tier, RechargeTierStopTopup, a4.DailyScore, a4.RechargeRecommendation.Reasons)
	}
	if a4.RechargeRecommendation.Label != "建议停充" {
		t.Errorf("acc 4 label = %q, want 建议停充", a4.RechargeRecommendation.Label)
	}
	if a4.DailyScore == nil || *a4.DailyScore > 35.0 {
		t.Errorf("acc 4 expected auth hard cap <= 35, got %v", a4.DailyScore)
	}

	// Account 5: insufficient_data
	a5 := byID[5]
	if a5.RechargeRecommendation.Tier != RechargeTierInsufficientData {
		t.Errorf("acc 5 tier = %q, want %q", a5.RechargeRecommendation.Tier, RechargeTierInsufficientData)
	}
	if a5.RechargeRecommendation.Label != "样本不足暂不评估" {
		t.Errorf("acc 5 label = %q, want 样本不足暂不评估", a5.RechargeRecommendation.Label)
	}
	if a5.DailyScore != nil || a5.DailyGrade != "NA" || a5.RankOverall != nil || a5.RankInPlatform != nil {
		t.Errorf("acc 5 should have nil score/ranks and NA grade, got score=%v grade=%q rank=%v", a5.DailyScore, a5.DailyGrade, a5.RankOverall)
	}

	// Account 6: excluded_disabled
	a6 := byID[6]
	if a6.RechargeRecommendation.Tier != RechargeTierExcludedDisabled {
		t.Errorf("acc 6 tier = %q, want %q", a6.RechargeRecommendation.Tier, RechargeTierExcludedDisabled)
	}
	if a6.RechargeRecommendation.Label != "已停用不参评" {
		t.Errorf("acc 6 label = %q, want 已停用不参评", a6.RechargeRecommendation.Label)
	}
	if a6.RechargeRecommendation.Confidence != "excluded" {
		t.Errorf("acc 6 confidence = %q, want excluded", a6.RechargeRecommendation.Confidence)
	}
	if a6.DailyScore != nil || a6.DailyGrade != "NA" || a6.RankOverall != nil {
		t.Errorf("acc 6 should have nil score/rank and NA grade")
	}

	// PoolSummary tier counts
	for _, tier := range []string{
		RechargeTierStrongTopup,
		RechargeTierMaintain,
		RechargeTierReduceObserve,
		RechargeTierStopTopup,
		RechargeTierInsufficientData,
		RechargeTierExcludedDisabled,
	} {
		if rep.PoolSummary.TierCounts[tier] != 1 {
			t.Errorf("PoolSummary.TierCounts[%q] = %d, want 1", tier, rep.PoolSummary.TierCounts[tier])
		}
	}
}

func TestDailyPeakCollapseVetoAndInsufficientNeutral(t *testing.T) {
	dayStart := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 10, Name: "night-hero-evening-crash", Platform: "anthropic", Status: "active", Priority: 10, Schedulable: true},
		{ID: 11, Name: "idle-backup", Platform: "anthropic", Status: "active", Priority: 50, Schedulable: true},
		{ID: 12, Name: "error-low-vol", Platform: "anthropic", Status: "error", Priority: 100, Schedulable: false},
	}

	// Account 10: Night (00-05) & Morning (06-11) & Afternoon (12-17) are pristine (300 reqs, 0 err).
	// Evening (18-23) has 60 reqs with 8 errors (5xx/timeout) + slow TTFT (4800ms) -> evening score < 60,
	// while full-day error rate is only 8/360 = 2.2% and daily_score > 70!
	usage10 := append(
		makeHourlyUniformUsage(10, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17}, 20, 400, 900, 3000, 6000),
		makeHourlyUniformUsage(10, []int{19, 20, 21}, 17, 2500, 5200, 14000, 26000)...,
	)
	errs10 := []HourlyErrorRow{
		{AccountID: 10, HourIdx: 19, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 2, ErrorTimeoutCount: 1},
		{AccountID: 10, HourIdx: 20, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 2, ErrorTimeoutCount: 1},
		{AccountID: 10, HourIdx: 21, ErrorCount: 3, ClientVisibleErrorCount: 3, Error5xxCount: 1, Error429Count: 2},
	}

	// Account 11: Unused backup with 4 reqs (even 1 non-auth timeout = 25% error rate on tiny sample).
	usage11 := makeHourlyUniformUsage(11, []int{2}, 3, 500, 900, 3000, 5000)
	errs11 := []HourlyErrorRow{
		{AccountID: 11, HourIdx: 2, ErrorCount: 1, ClientVisibleErrorCount: 1, ErrorTimeoutCount: 1},
	}

	// Account 12: Persistent error status with 0 successes and 2 errors -> must still be stop_topup!
	errs12 := []HourlyErrorRow{
		{AccountID: 12, HourIdx: 10, ErrorCount: 2, ClientVisibleErrorCount: 2, Error5xxCount: 2},
	}

	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(10 * time.Minute),
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             accounts,
		HourlyUsage: map[int64][]HourlyUsageRow{
			10: usage10,
			11: usage11,
		},
		HourlyErrors: map[int64][]HourlyErrorRow{
			10: errs10,
			11: errs11,
			12: errs12,
		},
	})

	byID := make(map[int64]DailyAccountReport)
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
	}

	// Verify evening peak one-vote veto on Account 10.
	a10 := byID[10]
	if a10.Periods[3].PeriodScore == nil || *a10.Periods[3].PeriodScore >= 60.0 {
		t.Fatalf("acc 10 expected evening period score < 60, got %v", a10.Periods[3].PeriodScore)
	}
	if a10.DailyScore == nil || *a10.DailyScore < 70.0 {
		t.Fatalf("acc 10 expected daily score >= 70 to prove veto triggers even with high day average, got %v", a10.DailyScore)
	}
	if !a10.Stability.PeakHourDegradation {
		t.Errorf("acc 10 expected PeakHourDegradation=true")
	}
	if a10.Stability.PeakDropScore < 15.0 {
		t.Errorf("acc 10 expected PeakDropScore >= 15, got %.2f", a10.Stability.PeakDropScore)
	}
	if a10.RechargeRecommendation.Tier != RechargeTierReduceObserve {
		t.Errorf("acc 10 evening veto failed: tier = %q, want %q (reasons=%v)", a10.RechargeRecommendation.Tier, RechargeTierReduceObserve, a10.RechargeRecommendation.Reasons)
	}
	joinedReasons := strings.Join(a10.RechargeRecommendation.Reasons, " ")
	if !strings.Contains(joinedReasons, "晚间高峰") || !strings.Contains(joinedReasons, "一票降档") {
		t.Errorf("acc 10 reasons should explicitly note evening peak one-vote veto, got %v", a10.RechargeRecommendation.Reasons)
	}
	if len(a10.AnomalyAttribution.BurstHours) != 3 || a10.AnomalyAttribution.BurstHours[0] != 19 || a10.AnomalyAttribution.BurstHours[2] != 21 {
		t.Errorf("acc 10 burst hours = %v, want [19 20 21]", a10.AnomalyAttribution.BurstHours)
	}
	if !strings.Contains(a10.AnomalyAttribution.Summary, "19:00-22:00") {
		t.Errorf("acc 10 summary should include formatted burst hour range 19:00-22:00, got %q", a10.AnomalyAttribution.Summary)
	}

	// Verify Account 11 (unused backup) is NEVER falsely marked stop_topup or reduce_observe!
	a11 := byID[11]
	if a11.RechargeRecommendation.Tier != RechargeTierInsufficientData {
		t.Errorf("acc 11 backup channel tier = %q, want %q", a11.RechargeRecommendation.Tier, RechargeTierInsufficientData)
	}
	if a11.DailyScore != nil {
		t.Errorf("acc 11 insufficient_data should have nil DailyScore, got %v", *a11.DailyScore)
	}

	// Verify Account 12 (status=error sustained) triggers stop_topup even with tiny volume.
	a12 := byID[12]
	if a12.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Errorf("acc 12 persistent error tier = %q, want %q", a12.RechargeRecommendation.Tier, RechargeTierStopTopup)
	}
}

func TestDailyFailoverSilentBleedDetection(t *testing.T) {
	dayStart := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	acc := telemetry.AccountRuntimeRow{
		ID: 20, Name: "silent-bleeder", Platform: "anthropic", Status: "active", Priority: 15, Schedulable: true,
	}

	// 555 successes + 125 errors (105 recovered by failover, only 20 visible to clients!)
	// Client-visible error rate would look like 2.9%, but real upstream error rate is 18.4%
	// and failover bleed rate is 15.4%!
	usage := makeHourlyUniformUsage(20, []int{2, 8, 14, 15, 19, 20, 21}, 80, 700, 1800, 5000, 11000)
	errs := []HourlyErrorRow{
		{AccountID: 20, HourIdx: 14, ErrorCount: 25, RecoveredFailoverCount: 22, ClientVisibleErrorCount: 3, Error5xxCount: 15, Error429Count: 10},
		{AccountID: 20, HourIdx: 19, ErrorCount: 35, RecoveredFailoverCount: 30, ClientVisibleErrorCount: 5, Error5xxCount: 20, ErrorTimeoutCount: 15},
		{AccountID: 20, HourIdx: 20, ErrorCount: 35, RecoveredFailoverCount: 30, ClientVisibleErrorCount: 5, Error5xxCount: 20, ErrorTimeoutCount: 15},
		{AccountID: 20, HourIdx: 21, ErrorCount: 30, RecoveredFailoverCount: 23, ClientVisibleErrorCount: 7, Error5xxCount: 15, Error429Count: 15},
	}

	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{acc},
		HourlyUsage:          map[int64][]HourlyUsageRow{20: usage},
		HourlyErrors:         map[int64][]HourlyErrorRow{20: errs},
	})

	a := rep.Accounts[0]
	if a.Totals.ErrorRatePct == nil || *a.Totals.ErrorRatePct < 15.0 {
		t.Fatalf("expected failover-included error rate >= 15%%, got %v", a.Totals.ErrorRatePct)
	}
	if a.Totals.FailoverBleedRatePct == nil || *a.Totals.FailoverBleedRatePct < 15.0 {
		t.Fatalf("expected failover bleed rate >= 15%%, got %v", a.Totals.FailoverBleedRatePct)
	}
	if !a.AnomalyAttribution.FailoverBleedMasked {
		t.Errorf("expected FailoverBleedMasked=true")
	}
	if a.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Errorf("silent bleeder tier = %q, want %q", a.RechargeRecommendation.Tier, RechargeTierStopTopup)
	}
	if !strings.Contains(a.AnomalyAttribution.Summary, "Failover") {
		t.Errorf("summary should disclose Failover bleed, got %q", a.AnomalyAttribution.Summary)
	}
}

func TestDailyManualLatencyMergeAndZeroTestNoPenalty(t *testing.T) {
	dayStart := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayStart.Add(14 * time.Hour) // partial day!

	accWithTests := telemetry.AccountRuntimeRow{ID: 30, Name: "with-tests", Platform: "anthropic", Status: "active", Priority: 5, Schedulable: true}
	accNoTests := telemetry.AccountRuntimeRow{ID: 31, Name: "no-tests", Platform: "anthropic", Status: "active", Priority: 5, Schedulable: true}

	hours := []int{0, 2, 8, 10, 12, 13, 19, 20}
	usage30 := makeHourlyUniformUsage(30, hours, 20, 500, 1200, 3500, 7000)
	usage31 := makeHourlyUniformUsage(31, hours, 20, 500, 1200, 3500, 7000)

	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{accWithTests, accNoTests},
		HourlyUsage: map[int64][]HourlyUsageRow{
			30: usage30,
			31: usage31,
		},
		ScheduledTests: map[int64]ScheduledTestAggRow{
			30: {
				AccountID:          30,
				WindowTotalCount:   2,
				WindowSuccessCount: 2,
				AvgLatencyMs:       int64Ptr(900),
				P95LatencyMs:       int64Ptr(1000),
			},
		},
		ManualSamples: map[int64][]ManualLatencySample{
			30: {
				// In-day sample -> should merge
				{AccountID: 30, LatencyMs: 1200, Status: "success", TestedAt: dayStart.Add(6 * time.Hour)},
				// Previous-day sample -> must be ignored
				{AccountID: 30, LatencyMs: 9999, Status: "failed", TestedAt: dayStart.Add(-1 * time.Hour)},
			},
		},
	})

	if !rep.IsPartialDay || rep.IsFinalized {
		t.Fatalf("expected IsPartialDay=true, IsFinalized=false; got partial=%v finalized=%v", rep.IsPartialDay, rep.IsFinalized)
	}

	byID := make(map[int64]DailyAccountReport)
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
	}

	a30 := byID[30]
	a31 := byID[31]

	if a30.Totals.TestTotalCount != 3 || a30.Totals.TestPassCount != 3 || a30.Totals.TestFailCount != 0 {
		t.Errorf("acc 30 test counts = (%d/%d/%d), want (3/3/0)", a30.Totals.TestTotalCount, a30.Totals.TestPassCount, a30.Totals.TestFailCount)
	}
	if a30.Totals.LatencyMsAvg == nil || *a30.Totals.LatencyMsAvg != 1000 {
		t.Errorf("acc 30 blended avg latency = %v, want 1000", a30.Totals.LatencyMsAvg)
	}

	// Zero scheduled tests MUST NOT penalize a healthy online account.
	if a30.DailyScore == nil || a31.DailyScore == nil {
		t.Fatalf("expected non-nil scores for both accounts")
	}
	diff := *a30.DailyScore - *a31.DailyScore
	if diff < 0 {
		diff = -diff
	}
	if diff > 1.5 {
		t.Errorf("zero-test account score %.2f diverged too far from tested account %.2f (diff=%.2f)", *a31.DailyScore, *a30.DailyScore, diff)
	}
	if a31.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Errorf("zero-test healthy account should still reach strong_topup, got %q", a31.RechargeRecommendation.Tier)
	}
}

func TestDailyOpsDisabledGuardrail(t *testing.T) {
	dayStart := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)

	acc := telemetry.AccountRuntimeRow{ID: 40, Name: "ops-off", Platform: "anthropic", Status: "active", Priority: 10, Schedulable: true}
	usage := makeHourlyUniformUsage(40, all24Hours(), 20, 450, 1000, 3500, 7000)

	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: false,
		Config:               telemetry.DefaultConfig(),
		Accounts:             []telemetry.AccountRuntimeRow{acc},
		HourlyUsage:          map[int64][]HourlyUsageRow{40: usage},
	})

	if rep.DataCompleteness.OpsMonitoringEnabled || rep.DataCompleteness.Warning == "" {
		t.Errorf("expected ops disabled warning, got %+v", rep.DataCompleteness)
	}
	a := rep.Accounts[0]
	if a.RechargeRecommendation.Confidence != ConfidenceLow {
		t.Errorf("expected confidence=low when ops disabled, got %q", a.RechargeRecommendation.Confidence)
	}
	if a.RechargeRecommendation.Tier == RechargeTierStrongTopup {
		t.Errorf("must NOT recommend strong_topup when ops monitoring is disabled")
	}
}

func TestDailyReport_DecoupledFromRealtimeDimensionToggle(t *testing.T) {
	dayStart := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(30 * time.Minute)

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "star-claude", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 1, Schedulable: true},
		{ID: 2, Name: "bad-openai", Platform: "openai", Type: "apikey", Status: "active", Priority: 600, Schedulable: true},
	}
	hourlyUsage := map[int64][]HourlyUsageRow{
		1: makeHourlyUniformUsage(1, all24Hours(), 25, 420, 950, 3200, 6200),
		2: makeHourlyUniformUsage(2, []int{8, 9, 14, 15, 20, 21}, 20, 1600, 4200, 9000, 20000),
	}
	hourlyErrors := map[int64][]HourlyErrorRow{
		2: {
			{AccountID: 2, HourIdx: 14, ErrorCount: 8, ClientVisibleErrorCount: 8, Error5xxCount: 5, ErrorTimeoutCount: 3},
			{AccountID: 2, HourIdx: 20, ErrorCount: 12, ClientVisibleErrorCount: 12, Error5xxCount: 6, ErrorAuthCount: 2, Error429Count: 4},
		},
	}
	schedTests := map[int64]ScheduledTestAggRow{
		// Both accounts have identical fast LatencyMS tests, proving daily report STILL relies on full online reliability/TTFT/stability!
		1: {AccountID: 1, WindowTotalCount: 4, WindowSuccessCount: 4, AvgLatencyMs: int64Ptr(500), P95LatencyMs: int64Ptr(600)},
		2: {AccountID: 2, WindowTotalCount: 4, WindowSuccessCount: 4, AvgLatencyMs: int64Ptr(500), P95LatencyMs: int64Ptr(600)},
	}

	cfgDefault := telemetry.DefaultConfig()
	cfgLatencyOnly := telemetry.DefaultConfig()
	cfgLatencyOnly.Scoring.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(true),
		Stability:   telemetry.BoolPtr(false),
	}
	cfgLatencyOnly.Scoring.Weights = telemetry.ScoringWeightsCfg{
		Reliability: 0.0,
		TTFT:        0.0,
		Latency:     1.0,
		Stability:   0.0,
	}
	cfgLatencyOnly.Scoring.Latency.AllowDurationFallback = telemetry.BoolPtr(false)

	repDefault := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               cfgDefault,
		Accounts:             accounts,
		HourlyUsage:          hourlyUsage,
		HourlyErrors:         hourlyErrors,
		ScheduledTests:       schedTests,
	})

	repLatOnly := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-24",
		Timezone:             "UTC",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               cfgLatencyOnly,
		Accounts:             accounts,
		HourlyUsage:          hourlyUsage,
		HourlyErrors:         hourlyErrors,
		ScheduledTests:       schedTests,
	})

	if repLatOnly.ScoringScope != "full_daily_baseline" {
		t.Fatalf("expected DailyReport.ScoringScope == full_daily_baseline, got %q", repLatOnly.ScoringScope)
	}
	wantDims := []string{"reliability", "ttft", "latency", "stability", "period_stability", "tps_guardrail", "model_cache"}
	if len(repLatOnly.ActiveDimensions) != len(wantDims) {
		t.Fatalf("expected %d daily baseline dimensions, got %v", len(wantDims), repLatOnly.ActiveDimensions)
	}
	for i, d := range wantDims {
		if repLatOnly.ActiveDimensions[i] != d {
			t.Fatalf("ActiveDimensions[%d] = %q, want %q", i, repLatOnly.ActiveDimensions[i], d)
		}
	}
	if repLatOnly.RealtimeProfileHash != cfgLatencyOnly.EffectiveScoring().ScoringProfileHash() {
		t.Fatalf("expected RealtimeProfileHash=%q, got %q",
			cfgLatencyOnly.EffectiveScoring().ScoringProfileHash(), repLatOnly.RealtimeProfileHash)
	}
	if repLatOnly.RealtimeProfileHash == repDefault.RealtimeProfileHash {
		t.Fatal("expected distinct RealtimeProfileHash between default and latency_only configs")
	}

	if len(repLatOnly.Accounts) != len(repDefault.Accounts) {
		t.Fatalf("account count mismatch: %d vs %d", len(repLatOnly.Accounts), len(repDefault.Accounts))
	}
	for i := range repDefault.Accounts {
		aDef := repDefault.Accounts[i]
		aLat := repLatOnly.Accounts[i]
		if aDef.AccountID != aLat.AccountID {
			t.Fatalf("ordering changed at index %d: %d vs %d", i, aDef.AccountID, aLat.AccountID)
		}
		if (aDef.DailyScore == nil) != (aLat.DailyScore == nil) ||
			(aDef.DailyScore != nil && *aDef.DailyScore != *aLat.DailyScore) {
			t.Fatalf("account %d DailyScore affected by realtime dimension toggle: default=%v latency_only=%v",
				aDef.AccountID, aDef.DailyScore, aLat.DailyScore)
		}
		if aDef.DailyGrade != aLat.DailyGrade || aDef.RechargeRecommendation.Tier != aLat.RechargeRecommendation.Tier {
			t.Fatalf("account %d grade/tier affected by realtime dimension toggle: default=(%s,%s) latency_only=(%s,%s)",
				aDef.AccountID, aDef.DailyGrade, aDef.RechargeRecommendation.Tier, aLat.DailyGrade, aLat.RechargeRecommendation.Tier)
		}
	}
}

func TestDailyReport_CacheRateDecouplingTokenWeightedStatsAndLowCacheNote(t *testing.T) {
	dayStart := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(30 * time.Minute)

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "high-cache-star", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 1, Schedulable: true},
		{ID: 2, Name: "low-cache-eligible", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 2, Schedulable: true},
		{ID: 3, Name: "low-cache-few-reqs", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 3, Schedulable: true},
		{ID: 4, Name: "low-cache-few-tokens", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 4, Schedulable: true},
		{ID: 5, Name: "moderate-cache-25pct", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 5, Schedulable: true},
	}

	// Build identical latency/volume profile for accounts 1..5 across 2 periods (night hour 2, afternoon hour 14)
	// so any difference in DailyScore/Tier would immediately prove unwanted coupling.
	buildUsage := func(accID int64, h2In, h2Create, h2Read, h2EligReq, h2EligIn, h14In, h14Create, h14Read, h14EligReq, h14EligIn int64) []HourlyUsageRow {
		return []HourlyUsageRow{
			{
				AccountID:                accID,
				HourIdx:                  2, // night_00_06
				SuccessCount:             50,
				TTFTSampleCount:          50,
				TTFTAvgMs:                intPtr(500),
				TTFTP50Ms:                intPtr(450),
				TTFTP95Ms:                intPtr(1000),
				DurationP50Ms:            intPtr(3500),
				DurationP95Ms:            intPtr(6500),
				InputTokens:              h2In,
				CacheCreationTokens:      h2Create,
				CacheReadTokens:          h2Read,
				CacheEligibleRequests:    h2EligReq,
				CacheEligibleInputTokens: h2EligIn,
			},
			{
				AccountID:                accID,
				HourIdx:                  14, // afternoon_12_18
				SuccessCount:             50,
				TTFTSampleCount:          50,
				TTFTAvgMs:                intPtr(500),
				TTFTP50Ms:                intPtr(450),
				TTFTP95Ms:                intPtr(1000),
				DurationP50Ms:            intPtr(3500),
				DurationP95Ms:            intPtr(6500),
				InputTokens:              h14In,
				CacheCreationTokens:      h14Create,
				CacheReadTokens:          h14Read,
				CacheEligibleRequests:    h14EligReq,
				CacheEligibleInputTokens: h14EligIn,
			},
		}
	}

	hourlyUsage := map[int64][]HourlyUsageRow{
		// Acc 1: h2 has 20000 total (10000 read = 50%), h14 has 80000 total (70000 read = 87.5%)
		// -> token-weighted daily = 80000 / 100000 = 80.0% (NOT unweighted average 68.75%!), eligible = 80.0% (>=75% -> no note).
		1: buildUsage(1, 6000, 4000, 10000, 20, 20000, 5000, 5000, 70000, 30, 80000),
		// Acc 2: meets severe tier (<50%): eligibleReqs=12 (>=10), eligibleInput=60000 (>=50000), eligible rate=10% (<50%).
		2: buildUsage(2, 20000, 7000, 3000, 6, 30000, 20000, 7000, 3000, 6, 30000),
		// Acc 3: eligibleReqs=9 (<10) -> note MUST NOT fire.
		3: buildUsage(3, 20000, 7000, 3000, 4, 30000, 20000, 7000, 3000, 5, 30000),
		// Acc 4: eligibleInput=49999 (<50000) -> note MUST NOT fire.
		4: buildUsage(4, 15000, 7500, 2500, 6, 25000, 15000, 7499, 2500, 6, 24999),
		// Acc 5: observation tier (50% <= 60% < 75%) using cache_eligible_hit_rate_pct (even though total input has extra short-prompt tokens diluting CacheHitRatePct to 36%).
		5: buildUsage(5, 25000, 7000, 18000, 6, 30000, 25000, 7000, 18000, 6, 30000),
	}

	cfgDefault := telemetry.DefaultConfig()
	cfgCacheOn := telemetry.DefaultConfig()
	cfgCacheOn.Scoring.Dimensions.CacheRate = telemetry.BoolPtr(true)
	cfgCacheOn.Scoring.Weights.CacheRate = 0.50

	cfgCacheOnly := telemetry.DefaultConfig()
	cfgCacheOnly.Scoring.Dimensions = &telemetry.ScoringDimensionsCfg{
		Reliability: telemetry.BoolPtr(false),
		TTFT:        telemetry.BoolPtr(false),
		Latency:     telemetry.BoolPtr(false),
		Stability:   telemetry.BoolPtr(false),
		CacheRate:   telemetry.BoolPtr(true),
	}

	run := func(cfg telemetry.AccountQualityConfig) *DailyReport {
		return BuildDailyReport(DailyBuildInput{
			Date:                 "2026-11-24",
			Timezone:             "UTC",
			DayStart:             dayStart,
			DayEnd:               dayEnd,
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts,
			HourlyUsage:          hourlyUsage,
		})
	}

	repDefault := run(cfgDefault)
	repCacheOn := run(cfgCacheOn)
	repCacheOnly := run(cfgCacheOnly)

	// 1. Bit-for-bit identical DailyScore and RechargeRecommendation.Tier regardless of cache_rate toggle.
	for name, rep := range map[string]*DailyReport{"all_with_cache": repCacheOn, "cache_rate_only": repCacheOnly} {
		if rep.ScoringScope != "full_daily_baseline" {
			t.Fatalf("%s: expected ScoringScope=full_daily_baseline, got %q", name, rep.ScoringScope)
		}
		if len(rep.Accounts) != len(repDefault.Accounts) {
			t.Fatalf("%s: account count mismatch", name)
		}
		for i := range repDefault.Accounts {
			aDef := repDefault.Accounts[i]
			aCur := rep.Accounts[i]
			if aDef.AccountID != aCur.AccountID {
				t.Fatalf("%s: account order changed at %d: %d vs %d", name, i, aDef.AccountID, aCur.AccountID)
			}
			if (aDef.DailyScore == nil) != (aCur.DailyScore == nil) ||
				(aDef.DailyScore != nil && *aDef.DailyScore != *aCur.DailyScore) {
				t.Fatalf("%s: acc %d DailyScore mutated: default=%v cur=%v", name, aDef.AccountID, aDef.DailyScore, aCur.DailyScore)
			}
			if aDef.RechargeRecommendation.Tier != aCur.RechargeRecommendation.Tier {
				t.Fatalf("%s: acc %d Tier mutated: default=%q cur=%q",
					name, aDef.AccountID, aDef.RechargeRecommendation.Tier, aCur.RechargeRecommendation.Tier)
			}
		}
	}

	// 2. Verify token-weighted cache hit rate stats across PoolSummary, Totals, Periods, and Hourly.
	byID := make(map[int64]DailyAccountReport, len(repCacheOn.Accounts))
	for _, a := range repCacheOn.Accounts {
		byID[a.AccountID] = a
	}

	a1 := byID[1]
	if a1.Totals.CacheHitRatePct == nil || *a1.Totals.CacheHitRatePct != 80.0 {
		t.Fatalf("acc 1 token-weighted Totals.CacheHitRatePct = %v, want 80.0", a1.Totals.CacheHitRatePct)
	}
	if a1.Hourly[2].CacheHitRatePct == nil || *a1.Hourly[2].CacheHitRatePct != 50.0 {
		t.Fatalf("acc 1 Hourly[2].CacheHitRatePct = %v, want 50.0", a1.Hourly[2].CacheHitRatePct)
	}
	if a1.Hourly[14].CacheHitRatePct == nil || *a1.Hourly[14].CacheHitRatePct != 87.5 {
		t.Fatalf("acc 1 Hourly[14].CacheHitRatePct = %v, want 87.5", a1.Hourly[14].CacheHitRatePct)
	}
	if a1.Hourly[0].CacheHitRatePct != nil {
		t.Fatalf("acc 1 empty Hourly[0].CacheHitRatePct = %v, want nil", a1.Hourly[0].CacheHitRatePct)
	}
	if a1.Periods[0].CacheHitRatePct == nil || *a1.Periods[0].CacheHitRatePct != 50.0 {
		t.Fatalf("acc 1 night period CacheHitRatePct = %v, want 50.0", a1.Periods[0].CacheHitRatePct)
	}
	if a1.Periods[2].CacheHitRatePct == nil || *a1.Periods[2].CacheHitRatePct != 87.5 {
		t.Fatalf("acc 1 afternoon period CacheHitRatePct = %v, want 87.5", a1.Periods[2].CacheHitRatePct)
	}

	// Pool total cache read = 80000 + 6000 + 6000 + 5000 + 36000 = 133000
	// Pool total cache input = 100000 + 60000 + 60000 + 49999 + 100000 = 369999
	// 133000 / 369999 * 100 = 35.9460... -> 35.95%
	if repCacheOn.PoolSummary.TotalCacheReadTokens != 133000 || repCacheOn.PoolSummary.TotalCacheInputTokens != 369999 {
		t.Fatalf("unexpected PoolSummary cache totals: read=%d input=%d",
			repCacheOn.PoolSummary.TotalCacheReadTokens, repCacheOn.PoolSummary.TotalCacheInputTokens)
	}
	if repCacheOn.PoolSummary.OverallCacheHitRatePct == nil || *repCacheOn.PoolSummary.OverallCacheHitRatePct != 35.95 {
		t.Fatalf("expected PoolSummary.OverallCacheHitRatePct == 35.95, got %v", repCacheOn.PoolSummary.OverallCacheHitRatePct)
	}

	// 3. Two-tier read-only cache attribution note uses CacheEligibleHitRatePct and never alters score or tier:
	//    - acc 2 (eligible=10% < 50%): severe tier note ("严重偏低", "< 50%")
	//    - acc 5 (raw CacheHitRatePct=36%, CacheEligibleHitRatePct=60% in [50%, 75%)): observation tier note ("偏低观察", "< 75%") — proves eligible rate is evaluated!
	//    - acc 1 (80% >= 75%), acc 3 (reqs<10), acc 4 (tokens<50k): NO cache note.
	hasSevereCacheNote := func(notes []string) bool {
		for _, n := range notes {
			if strings.Contains(n, "严重偏低") && strings.Contains(n, "50%") {
				return true
			}
		}
		return false
	}
	hasObserveCacheNote := func(notes []string) bool {
		for _, n := range notes {
			if strings.Contains(n, "偏低观察") && strings.Contains(n, "75%") {
				return true
			}
		}
		return false
	}
	a2 := byID[2]
	if a2.Totals.CacheEligibleHitRatePct == nil || *a2.Totals.CacheEligibleHitRatePct != 10.0 {
		t.Fatalf("expected acc 2 Totals.CacheEligibleHitRatePct == 10.0, got %v", a2.Totals.CacheEligibleHitRatePct)
	}
	if !hasSevereCacheNote(a2.AnomalyAttribution.AttributionNotes) || hasObserveCacheNote(a2.AnomalyAttribution.AttributionNotes) {
		t.Fatalf("expected severe (<50%%) cache note on acc 2, got notes=%v", a2.AnomalyAttribution.AttributionNotes)
	}
	a5 := byID[5]
	if a5.Totals.CacheHitRatePct == nil || *a5.Totals.CacheHitRatePct != 36.0 {
		t.Fatalf("expected acc 5 Totals.CacheHitRatePct == 36.0, got %v", a5.Totals.CacheHitRatePct)
	}
	if a5.Totals.CacheEligibleHitRatePct == nil || *a5.Totals.CacheEligibleHitRatePct != 60.0 {
		t.Fatalf("expected acc 5 Totals.CacheEligibleHitRatePct == 60.0, got %v", a5.Totals.CacheEligibleHitRatePct)
	}
	if !hasObserveCacheNote(a5.AnomalyAttribution.AttributionNotes) || hasSevereCacheNote(a5.AnomalyAttribution.AttributionNotes) {
		t.Fatalf("expected observation (<75%%) cache note based on eligible 60%% on acc 5, got notes=%v", a5.AnomalyAttribution.AttributionNotes)
	}
	// Identical DailyScore & Tier across acc 1 (80%), acc 2 (10%), and acc 5 (60%)!
	if a1.DailyScore == nil || a2.DailyScore == nil || a5.DailyScore == nil ||
		*a1.DailyScore != *a2.DailyScore || *a1.DailyScore != *a5.DailyScore {
		t.Fatalf("low-cache note must NOT alter DailyScore: acc1=%v acc2=%v acc5=%v", a1.DailyScore, a2.DailyScore, a5.DailyScore)
	}
	if a1.RechargeRecommendation.Tier != a2.RechargeRecommendation.Tier ||
		a1.RechargeRecommendation.Tier != a5.RechargeRecommendation.Tier {
		t.Fatalf("low-cache note must NOT alter RechargeRecommendation.Tier: acc1=%q acc2=%q acc5=%q",
			a1.RechargeRecommendation.Tier, a2.RechargeRecommendation.Tier, a5.RechargeRecommendation.Tier)
	}
	for _, id := range []int64{1, 3, 4} {
		notes := byID[id].AnomalyAttribution.AttributionNotes
		if hasSevereCacheNote(notes) || hasObserveCacheNote(notes) {
			t.Fatalf("low-cache note should NOT fire on acc %d, got notes=%v", id, notes)
		}
	}
}

func TestDailyReport_LowTrafficEveningNeverTriggersSevereCollapse(t *testing.T) {
	// Regression for a 2-request evening day (1 success + 1 recovered 520,
	// evening.SharePct = 100%) must stay insufficient_data (NA), never stop_topup / Grade D.
	cfg := telemetry.DefaultConfig()
	dayStart := time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(2 * time.Hour)
	p50, p95, dur50, dur95 := 13931, 13931, 22792, 22792

	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-02",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               cfg,
		Accounts: []telemetry.AccountRuntimeRow{
			{ID: 143, Name: "ch-low-vol-evening", Platform: "openai", Type: "apikey", Status: "active", Priority: 181, Schedulable: true},
		},
		HourlyUsage: map[int64][]HourlyUsageRow{
			143: {
				{AccountID: 143, HourIdx: 20, SuccessCount: 1, TTFTSampleCount: 1, TTFTAvgMs: &p50, TTFTP50Ms: &p50, TTFTP95Ms: &p95, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
			},
		},
		HourlyErrors: map[int64][]HourlyErrorRow{
			143: {
				{AccountID: 143, HourIdx: 20, ErrorCount: 1, RecoveredFailoverCount: 1, Error5xxCount: 1},
			},
		},
	})

	if len(rep.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %d", len(rep.Accounts))
	}
	a := rep.Accounts[0]
	if a.RechargeRecommendation.Tier != RechargeTierInsufficientData {
		t.Fatalf("expected insufficient_data for 2-request evening day, got tier=%s reasons=%v",
			a.RechargeRecommendation.Tier, a.RechargeRecommendation.Reasons)
	}
	if a.DailyScore != nil || a.DailyGrade != "NA" {
		t.Fatalf("expected nil score / NA grade for 2-request day, got score=%v grade=%s", a.DailyScore, a.DailyGrade)
	}
}

func TestDailyCalibration_StrongTopupTTFTJitterSmoothStabilityAndProbeBalanceExempt(t *testing.T) {
	// 1. Strong topup TTFT guardrail scales cleanly: default 8s/20s -> 15000ms
	cfg := telemetry.DefaultConfig()
	if got := dailyStrongTopupTTFTMs(cfg.Thresholds); got != 15000 {
		t.Fatalf("dailyStrongTopupTTFTMs(default 8s/20s) = %d, want 15000", got)
	}
	if got := dailyStrongTopupTTFTMs(telemetry.Thresholds{TTFTP95GoodMs: 2000, TTFTP95WarnMs: 5000}); got != 3750 {
		t.Fatalf("dailyStrongTopupTTFTMs(2s/5s) = %d, want 3750", got)
	}

	// 2. Multi-model jitter curve tolerates P95/P50 <= 2.0 at 100 and 4.0 at 80
	mkUsage := func(p50, p95 int) weightedLatencyAgg {
		return weightedLatencyAgg{ttftSamples: 10, ttftP50Sum: float64(p50 * 10), ttftP50W: 10, ttftP95Sum: float64(p95 * 10), ttftP95W: 10}
	}
	if s, ok := dailyJitterScore(mkUsage(3000, 6000)); !ok || s != 100.0 {
		t.Fatalf("dailyJitterScore(ratio=2.0) = (%.2f, %v), want (100.0, true)", s, ok)
	}
	if s, ok := dailyJitterScore(mkUsage(3000, 12000)); !ok || math.Abs(s-80.0) > 1e-6 {
		t.Fatalf("dailyJitterScore(ratio=4.0) = (%.2f, %v), want (80.0, true)", s, ok)
	}

	// 3. Smooth computeDailyStability avoids harsh 75.0 cliff and weights hours by sqrt(reqs)
	sc74 := 74.5
	sc92 := 92.0
	hourly := make([]HourlyAccountBucket, 24)
	hourly[1] = HourlyAccountBucket{Hour: 1, TotalRequests: 500, HourScore: &sc92}
	hourly[2] = HourlyAccountBucket{Hour: 2, TotalRequests: 400, HourScore: &sc74}
	hourly[3] = HourlyAccountBucket{Hour: 3, TotalRequests: 5, HourScore: &sc74}
	periods := []PeriodStats{
		{Period: periodNight, TotalRequests: 905, PeriodScore: dailyFloatPtr(84.0)},
		{Period: periodMorning}, {Period: periodAfternoon}, {Period: periodEvening},
	}
	st := computeDailyStability(hourly, periods)
	if st.StabilityScore < 95.0 {
		t.Fatalf("expected smooth daily StabilityScore >= 95 when degraded hours are 74.5, got %.2f", st.StabilityScore)
	}

	// 4. Manual probe failure with INSUFFICIENT_BALANCE is truthfully counted in totals & balanceFail
	// while exempted from non-balance scoring pass-rate calculations (P1-7).
	dayStart := time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	tot, pass, fail, balFail, avgMs, _ := mergeDailyLatencyTests(
		ScheduledTestAggRow{},
		[]ManualLatencySample{
			{AccountID: 165, LatencyMs: 800, Status: "failed", ErrorMessage: `API returned 403: {"code":"INSUFFICIENT_BALANCE","message":"Insufficient account balance"}`, TestedAt: dayStart.Add(time.Hour)},
			{AccountID: 165, LatencyMs: 3000, Status: "success", TestedAt: dayStart.Add(2 * time.Hour)},
		},
		dayStart, dayEnd,
	)
	if tot != 2 || pass != 1 || fail != 1 || balFail != 1 || avgMs == nil || *avgMs != 3000 {
		t.Fatalf("expected balance-failed manual probe counted in totals & balFail: got tot=%d pass=%d fail=%d balFail=%d avg=%v", tot, pass, fail, balFail, avgMs)
	}
	effTot, effPass := effectiveNonBalanceTestStats(tot, pass, balFail, true)
	if effTot != 1 || effPass == nil || *effPass != 100.0 {
		t.Fatalf("expected balance failure exempted in scoring pass rate: got effTot=%d effPass=%v", effTot, effPass)
	}
}

func TestDailyReport_V2TPSGuardrailAndRechargeRedlines(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	dayStart := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(2 * time.Hour)
	p50ms, p95ms := 1200, 2400
	tpsFast, tpsSlow, tpsSevere := 42.0, 20.0, 12.0

	rep := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-12-09",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  now,
		OpsMonitoringEnabled: true,
		Config:               cfg,
		Accounts: []telemetry.AccountRuntimeRow{
			{ID: 1, Name: "fast-ch", Platform: "anthropic", Type: "apikey", Status: "active", Priority: 1, Schedulable: true},
			{ID: 2, Name: "slow-ch", Platform: "anthropic", Type: "apikey", Status: "active", Priority: 1, Schedulable: true},
			{ID: 3, Name: "crawl-ch", Platform: "anthropic", Type: "apikey", Status: "active", Priority: 1, Schedulable: true},
		},
		HourlyUsage: map[int64][]HourlyUsageRow{
			1: {{AccountID: 1, HourIdx: 14, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &p50ms, TTFTP50Ms: &p50ms, TTFTP95Ms: &p95ms, OutputTokens: 50000, TPSSampleCount: 100, TPSP50: &tpsFast, TPSOutputTokens: 50000, TPSDecodeMs: 1250000}},  // 40 avg / 42 p50
			2: {{AccountID: 2, HourIdx: 14, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &p50ms, TTFTP50Ms: &p50ms, TTFTP95Ms: &p95ms, OutputTokens: 50000, TPSSampleCount: 100, TPSP50: &tpsSlow, TPSOutputTokens: 50000, TPSDecodeMs: 2500000}},  // 20 avg / 20 p50
			3: {{AccountID: 3, HourIdx: 14, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: &p50ms, TTFTP50Ms: &p50ms, TTFTP95Ms: &p95ms, OutputTokens: 50000, TPSSampleCount: 100, TPSP50: &tpsSevere, TPSOutputTokens: 50000, TPSDecodeMs: 4166667}}, // 12 avg / 12 p50
		},
	})

	byID := make(map[int64]DailyAccountReport)
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
	}

	// 1. Totals & PoolSummary expose accurate TPS observability & penalty.
	if rep.PoolSummary.LowTPSAccounts != 2 {
		t.Fatalf("expected PoolSummary.LowTPSAccounts == 2, got %d", rep.PoolSummary.LowTPSAccounts)
	}
	if rep.PoolSummary.OverallTPSAvg == nil || *rep.PoolSummary.OverallTPSAvg <= 0 {
		t.Fatalf("expected non-nil OverallTPSAvg, got %v", rep.PoolSummary.OverallTPSAvg)
	}
	if byID[2].Totals.TPSEffective == nil || *byID[2].Totals.TPSEffective != 20.0 {
		t.Fatalf("expected acc 2 TPSEffective == 20.0, got %v", byID[2].Totals.TPSEffective)
	}
	if byID[1].Totals.TPSPenalty != 0 || byID[2].Totals.TPSPenalty <= 0 || byID[3].Totals.TPSPenalty <= byID[2].Totals.TPSPenalty {
		t.Fatalf("expected monotonic TPSPenalty: fast=%.2f slow=%.2f severe=%.2f",
			byID[1].Totals.TPSPenalty, byID[2].Totals.TPSPenalty, byID[3].Totals.TPSPenalty)
	}

	// 2. Attribution notes fire on <25 and <15 accounts, never on fast account.
	hasNote := func(notes []string, sub string) bool {
		for _, n := range notes {
			if strings.Contains(n, sub) {
				return true
			}
		}
		return false
	}
	if hasNote(byID[1].AnomalyAttribution.AttributionNotes, "TPS") {
		t.Fatalf("fast account should not have low-TPS note: %v", byID[1].AnomalyAttribution.AttributionNotes)
	}
	if !hasNote(byID[2].AnomalyAttribution.AttributionNotes, "偏低（20.0 TPS < 25") {
		t.Fatalf("slow account missing <25 TPS note: %v", byID[2].AnomalyAttribution.AttributionNotes)
	}
	if !hasNote(byID[3].AnomalyAttribution.AttributionNotes, "严重偏低（12.0 TPS < 15") {
		t.Fatalf("severe slow account missing <15 TPS note: %v", byID[3].AnomalyAttribution.AttributionNotes)
	}

	// 3. Engine v2 TPS Recharge Redlines: >=30 -> strong_topup; 20 (<25) -> maintain (blocked from strong_topup); 12 (<18) -> reduce_observe!
	if byID[1].RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("42 TPS star channel expected strong_topup, got %+v", byID[1].RechargeRecommendation)
	}
	if byID[2].RechargeRecommendation.Tier != RechargeTierMaintain {
		t.Fatalf("20 TPS (<25) channel must be capped at maintain (blocked from strong_topup), got %+v", byID[2].RechargeRecommendation)
	}
	if byID[3].RechargeRecommendation.Tier != RechargeTierReduceObserve {
		t.Fatalf("12 TPS (<18) severe slow channel must trigger reduce_observe, got %+v", byID[3].RechargeRecommendation)
	}
	if *byID[1].DailyScore <= *byID[2].DailyScore || *byID[2].DailyScore <= *byID[3].DailyScore {
		t.Fatalf("expected strictly decreasing DailyScore with lower TPS: fast=%.2f slow=%.2f severe=%.2f",
			*byID[1].DailyScore, *byID[2].DailyScore, *byID[3].DailyScore)
	}
}

func TestDailyAndPeriodV2_MultiProfileReplayCalibration(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	cfg.Thresholds.TTFTP95GoodMs = 12000
	cfg.Thresholds.TTFTP95WarnMs = 30000
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dayStart := time.Date(2026, 12, 7, 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)
	nowFull := dayEnd.Add(2 * time.Hour)
	nowMorning := dayStart.Add(10 * time.Hour) // partial day at 10:00 local

	// Peer model baselines: reasoning model naturally has ~29s TTFT P95 and 92% cache; non-caching model has 4% cache.
	modelStats := []AccountModelStatsRow{
		{AccountID: 475, Model: "reasoning-pro", RequestCount: 2800, TTFTSampleCount: 2800, TTFTP50Ms: intPtr(6500), TTFTP95Ms: intPtr(30000), CacheReadTokens: 90400, CacheEligibleRequests: 2500, CacheEligibleInputTokens: 100000},
		{AccountID: 479, Model: "reasoning-pro", RequestCount: 5300, TTFTSampleCount: 5300, TTFTP50Ms: intPtr(5500), TTFTP95Ms: intPtr(28000), CacheReadTokens: 95100, CacheEligibleRequests: 5000, CacheEligibleInputTokens: 100000},
		{AccountID: 501, Model: "reasoning-pro", RequestCount: 500, TTFTSampleCount: 500, TTFTP50Ms: intPtr(5000), TTFTP95Ms: intPtr(27000), CacheReadTokens: 10000, CacheEligibleRequests: 400, CacheEligibleInputTokens: 100000}, // cache-breaking relay (10% vs 92% peer!)
		{AccountID: 502, Model: "no-cache-flash", RequestCount: 200, TTFTSampleCount: 200, TTFTP50Ms: intPtr(3000), TTFTP95Ms: intPtr(8000), CacheReadTokens: 4000, CacheEligibleRequests: 150, CacheEligibleInputTokens: 100000},
		{AccountID: 503, Model: "no-cache-flash", RequestCount: 200, TTFTSampleCount: 200, TTFTP50Ms: intPtr(3000), TTFTP95Ms: intPtr(8000), CacheReadTokens: 5000, CacheEligibleRequests: 150, CacheEligibleInputTokens: 100000},
	}

	tps273 := 273.0
	tps45 := 45.0
	tps35 := 35.0
	accounts := []telemetry.AccountRuntimeRow{
		{ID: 479, Name: "ch-highvol-night", Platform: "openai", Type: "apikey", Status: "active", Priority: 1, Schedulable: true},
		{ID: 475, Name: "ch-reasoning-fast", Platform: "openai", Type: "apikey", Status: "active", Priority: 1, Schedulable: true},
		{ID: 136, Name: "ch-sparse-hour", Platform: "openai", Type: "apikey", Status: "active", Priority: 10, Schedulable: true},
		{ID: 501, Name: "cache-breaker", Platform: "openai", Type: "apikey", Status: "active", Priority: 10, Schedulable: true},
		{ID: 502, Name: "nocache-model-ok", Platform: "gemini", Type: "apikey", Status: "active", Priority: 1, Schedulable: true},
	}

	hourlyUsage := map[int64][]HourlyUsageRow{
		// #479: 5,355 reqs spread across night/morning hours 1, 2, 3, 8 (zero afternoon/evening traffic!)
		// v1 falsely capped confidence=medium; v2 MUST grant ConfidenceHigh + strong_topup!
		479: {
			{AccountID: 479, HourIdx: 1, SuccessCount: 1500, TTFTSampleCount: 1500, TTFTP50Ms: intPtr(4000), TTFTP95Ms: intPtr(10800), TPSSampleCount: 1000, TPSP50: &tps45, TPSOutputTokens: 450000, TPSDecodeMs: 10000000, InputTokens: 5000, CacheReadTokens: 95000, CacheEligibleRequests: 1200, CacheEligibleInputTokens: 100000},
			{AccountID: 479, HourIdx: 2, SuccessCount: 1500, TTFTSampleCount: 1500, TTFTP50Ms: intPtr(4000), TTFTP95Ms: intPtr(10800), TPSSampleCount: 1000, TPSP50: &tps45, TPSOutputTokens: 450000, TPSDecodeMs: 10000000, InputTokens: 5000, CacheReadTokens: 95000, CacheEligibleRequests: 1200, CacheEligibleInputTokens: 100000},
			{AccountID: 479, HourIdx: 3, SuccessCount: 1500, TTFTSampleCount: 1500, TTFTP50Ms: intPtr(4000), TTFTP95Ms: intPtr(10800), TPSSampleCount: 1000, TPSP50: &tps45, TPSOutputTokens: 450000, TPSDecodeMs: 10000000, InputTokens: 5000, CacheReadTokens: 95000, CacheEligibleRequests: 1200, CacheEligibleInputTokens: 100000},
			{AccountID: 479, HourIdx: 8, SuccessCount: 855, TTFTSampleCount: 855, TTFTP50Ms: intPtr(4000), TTFTP95Ms: intPtr(10800), TPSSampleCount: 600, TPSP50: &tps45, TPSOutputTokens: 270000, TPSDecodeMs: 6000000, InputTokens: 5000, CacheReadTokens: 95000, CacheEligibleRequests: 800, CacheEligibleInputTokens: 100000},
		},
		// #475: 2,808 reqs, 30,000ms TTFT P95 on reasoning-pro (ratio 30000/28000 = 1.07 <= 1.35!), 273 TPS!
		// v1 blocked strong_topup due to 30000ms > 22500ms; v2 MUST grant strong_topup!
		475: {
			{AccountID: 475, HourIdx: 14, SuccessCount: 1408, TTFTSampleCount: 1408, TTFTP50Ms: intPtr(6500), TTFTP95Ms: intPtr(30000), TPSSampleCount: 1200, TPSP50: &tps273, TPSOutputTokens: 2730000, TPSDecodeMs: 10000000, InputTokens: 9600, CacheReadTokens: 90400, CacheEligibleRequests: 1200, CacheEligibleInputTokens: 100000},
			{AccountID: 475, HourIdx: 20, SuccessCount: 1400, TTFTSampleCount: 1400, TTFTP50Ms: intPtr(6500), TTFTP95Ms: intPtr(30000), TPSSampleCount: 1200, TPSP50: &tps273, TPSOutputTokens: 2730000, TPSDecodeMs: 10000000, InputTokens: 9600, CacheReadTokens: 90400, CacheEligibleRequests: 1200, CacheEligibleInputTokens: 100000},
		},
		// #136: 88 ok + 3 err across 3 hours including one sparse 3-req hour with 2 errors (67% in that tiny hour!)
		// v1 dropped stability below 65 and falsely issued reduce_observe on an 87-pt channel; v2 MUST keep maintain!
		136: {
			{AccountID: 136, HourIdx: 10, SuccessCount: 45, TTFTSampleCount: 45, TTFTP50Ms: intPtr(2500), TTFTP95Ms: intPtr(5000), TPSSampleCount: 40, TPSP50: &tps35, TPSOutputTokens: 140000, TPSDecodeMs: 4000000},
			{AccountID: 136, HourIdx: 14, SuccessCount: 42, TTFTSampleCount: 42, TTFTP50Ms: intPtr(2500), TTFTP95Ms: intPtr(5000), TPSSampleCount: 40, TPSP50: &tps35, TPSOutputTokens: 140000, TPSDecodeMs: 4000000},
			{AccountID: 136, HourIdx: 16, SuccessCount: 1, TTFTSampleCount: 1, TTFTP50Ms: intPtr(2500), TTFTP95Ms: intPtr(5000), TPSSampleCount: 1, TPSP50: &tps35, TPSOutputTokens: 3500, TPSDecodeMs: 100000},
		},
		// #501: cache-breaking relay (only 10% cache on 92%-cache peer model)
		501: {
			{AccountID: 501, HourIdx: 14, SuccessCount: 250, TTFTSampleCount: 250, TTFTP50Ms: intPtr(5000), TTFTP95Ms: intPtr(27000), TPSSampleCount: 200, TPSP50: &tps45, TPSOutputTokens: 450000, TPSDecodeMs: 10000000, InputTokens: 90000, CacheReadTokens: 10000, CacheEligibleRequests: 200, CacheEligibleInputTokens: 100000},
			{AccountID: 501, HourIdx: 20, SuccessCount: 250, TTFTSampleCount: 250, TTFTP50Ms: intPtr(5000), TTFTP95Ms: intPtr(27000), TPSSampleCount: 200, TPSP50: &tps45, TPSOutputTokens: 450000, TPSDecodeMs: 10000000, InputTokens: 90000, CacheReadTokens: 10000, CacheEligibleRequests: 200, CacheEligibleInputTokens: 100000},
		},
		// #502: non-caching model (4% cache matching 4.5% peer baseline) -> MUST NOT be penalized!
		502: {
			{AccountID: 502, HourIdx: 14, SuccessCount: 200, TTFTSampleCount: 200, TTFTP50Ms: intPtr(3000), TTFTP95Ms: intPtr(8000), TPSSampleCount: 150, TPSP50: &tps45, TPSOutputTokens: 450000, TPSDecodeMs: 10000000, InputTokens: 96000, CacheReadTokens: 4000, CacheEligibleRequests: 150, CacheEligibleInputTokens: 100000},
		},
	}

	hourlyErrors := map[int64][]HourlyErrorRow{
		479: {{AccountID: 479, HourIdx: 2, ErrorCount: 11, Error5xxCount: 11}},
		475: {{AccountID: 475, HourIdx: 14, ErrorCount: 8, Error5xxCount: 8}},
		136: {
			{AccountID: 136, HourIdx: 14, ErrorCount: 1, Error5xxCount: 1},
			{AccountID: 136, HourIdx: 16, ErrorCount: 2, Error5xxCount: 2},
		},
	}

	rep := BuildDailyReport(DailyBuildInput{
		Date: "2026-12-07", Timezone: "Asia/Shanghai", DayStart: dayStart, DayEnd: dayEnd, Now: nowFull,
		OpsMonitoringEnabled: true, Config: cfg, Accounts: accounts,
		HourlyUsage: hourlyUsage, HourlyErrors: hourlyErrors, ModelStats: modelStats,
	})

	byID := make(map[int64]DailyAccountReport)
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
	}

	// 1. #479 high-volume night/morning workhorse gets ConfidenceHigh & strong_topup.
	if byID[479].RechargeRecommendation.Confidence != ConfidenceHigh || byID[479].RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("#479 (5,366 reqs, 99.8%% avail) expected high/strong_topup, got %+v", byID[479].RechargeRecommendation)
	}
	// 2. #475 reasoning star gets strong_topup via model-normalized TTFT ratio <= 1.35!
	if byID[475].Totals.ModelTTFTRatio == nil || *byID[475].Totals.ModelTTFTRatio > 1.35 {
		t.Fatalf("#475 expected ModelTTFTRatio <= 1.35, got %v", byID[475].Totals.ModelTTFTRatio)
	}
	if byID[475].RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("#475 reasoning star expected strong_topup, got %+v (score=%.2f)", byID[475].RechargeRecommendation, *byID[475].DailyScore)
	}
	// 3. #136 sparse-hour account keeps maintain (NOT reduce_observe)!
	if byID[136].RechargeRecommendation.Tier != RechargeTierMaintain && byID[136].RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("#136 (96.7%% avail, 5s TTFT) must not be falsely downgraded to %q (score=%.2f, stab=%.2f)",
			byID[136].RechargeRecommendation.Tier, *byID[136].DailyScore, byID[136].Stability.StabilityScore)
	}
	// 4. Cache-breaker (#501) scores meaningfully lower than healthy peer (#475) on caching model,
	//    while non-caching model (#502) still scores >= 90 & gets strong_topup!
	if *byID[501].DailyScore >= *byID[475].DailyScore-5.0 {
		t.Fatalf("cache-breaking relay #501 (%.2f) should score meaningfully below caching peer #475 (%.2f)",
			*byID[501].DailyScore, *byID[475].DailyScore)
	}
	if byID[502].RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("non-caching model #502 (4%% cache matching peer 4.5%%) must NOT be penalized, got %+v (score=%.2f)",
			byID[502].RechargeRecommendation, *byID[502].DailyScore)
	}

	// 5. Partial-day morning snapshot (10:00 local, before 12:00 peak starts) does NOT falsely cap #479 to medium!
	repPartial := BuildDailyReport(DailyBuildInput{
		Date: "2026-12-07", Timezone: "Asia/Shanghai", DayStart: dayStart, DayEnd: dayEnd, Now: nowMorning,
		OpsMonitoringEnabled: true, Config: cfg, Accounts: []telemetry.AccountRuntimeRow{accounts[0]},
		HourlyUsage: map[int64][]HourlyUsageRow{479: {hourlyUsage[479][0]}}, // 1500 reqs in hour 1 only!
	})
	if repPartial.Accounts[0].RechargeRecommendation.Confidence != ConfidenceHigh {
		t.Fatalf("partial-day morning snapshot with 1500 reqs should grant ConfidenceHigh, got %+v", repPartial.Accounts[0].RechargeRecommendation)
	}

	// 6. Period v2 recency weighting + TPS redlines: verify slow <18 TPS multi-day channel gets reduce_observe!
	tpsSlow15 := 15.0
	daySlow := BuildDailyReport(DailyBuildInput{
		Date: "2026-12-08", Timezone: "Asia/Shanghai", DayStart: dayEnd, DayEnd: dayEnd.Add(24 * time.Hour), Now: dayEnd.Add(26 * time.Hour),
		OpsMonitoringEnabled: true, Config: cfg,
		Accounts: []telemetry.AccountRuntimeRow{{ID: 601, Name: "period-slow-15tps", Platform: "openai", Status: "active", Priority: 1, Schedulable: true}},
		HourlyUsage: map[int64][]HourlyUsageRow{
			601: {{AccountID: 601, HourIdx: 14, SuccessCount: 150, TTFTSampleCount: 150, TTFTP50Ms: intPtr(2000), TTFTP95Ms: intPtr(5000), TPSSampleCount: 120, TPSP50: &tpsSlow15, TPSOutputTokens: 180000, TPSDecodeMs: 12000000}},
		},
	})
	pRep := BuildPeriodReport(PeriodBuildInput{
		Preset: PeriodPreset7D, StartDate: "2026-12-08", EndDate: "2026-12-08", Dates: []string{"2026-12-08"},
		Timezone: "Asia/Shanghai", Now: dayEnd.Add(26 * time.Hour), Config: cfg,
		Accounts:     []telemetry.AccountRuntimeRow{{ID: 601, Name: "period-slow-15tps", Platform: "openai", Status: "active", Priority: 1, Schedulable: true}},
		DailyReports: []*DailyReport{daySlow},
	})
	if pRep.Accounts[0].RechargeRecommendation.Tier != RechargeTierReduceObserve {
		t.Fatalf("period 15 TPS (<18) channel must trigger reduce_observe, got %+v", pRep.Accounts[0].RechargeRecommendation)
	}
}

func TestBuildDailyAndPeriodReport_HighTTFTAvgMandatoryPenaltyBlocksStrongTopup(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dayStart := time.Date(2026, 12, 10, 0, 0, 0, 0, loc).UTC()
	dayEnd := dayStart.Add(24 * time.Hour)
	now := dayEnd.Add(2 * time.Hour)
	cfg := telemetry.DefaultConfig()
	tpsGood := 60.0

	// Account 701: 0 errors, high TPS, fast TTFT Avg 5.5s -> TTFTPenalty=0, earns strong_topup!
	// Account 702: 0 errors, high TPS, slow TTFT Avg 12.2s (even with favorable model peer ratio 0.85!)
	//   -> MUST incur TTFTPenalty >= 15, lower daily score, and MUST NOT earn strong_topup!
	accounts := []telemetry.AccountRuntimeRow{
		{ID: 701, Name: "fast-5s-channel", Platform: "openai", Status: "active", Priority: 1, Schedulable: true},
		{ID: 702, Name: "slow-12s-channel", Platform: "openai", Status: "active", Priority: 1, Schedulable: true},
	}
	hourly := map[int64][]HourlyUsageRow{
		701: {
			{AccountID: 701, HourIdx: 10, SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: intPtr(5500), TTFTP50Ms: intPtr(4800), TTFTP95Ms: intPtr(8500), TPSSampleCount: 80, TPSP50: &tpsGood, TPSOutputTokens: 160000, TPSDecodeMs: 2666667},
			{AccountID: 701, HourIdx: 15, SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: intPtr(5500), TTFTP50Ms: intPtr(4800), TTFTP95Ms: intPtr(8500), TPSSampleCount: 80, TPSP50: &tpsGood, TPSOutputTokens: 160000, TPSDecodeMs: 2666667},
			{AccountID: 701, HourIdx: 20, SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: intPtr(5500), TTFTP50Ms: intPtr(4800), TTFTP95Ms: intPtr(8500), TPSSampleCount: 80, TPSP50: &tpsGood, TPSOutputTokens: 160000, TPSDecodeMs: 2666667},
		},
		702: {
			{AccountID: 702, HourIdx: 10, SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: intPtr(12200), TTFTP50Ms: intPtr(11000), TTFTP95Ms: intPtr(18000), TPSSampleCount: 80, TPSP50: &tpsGood, TPSOutputTokens: 160000, TPSDecodeMs: 2666667},
			{AccountID: 702, HourIdx: 15, SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: intPtr(12200), TTFTP50Ms: intPtr(11000), TTFTP95Ms: intPtr(18000), TPSSampleCount: 80, TPSP50: &tpsGood, TPSOutputTokens: 160000, TPSDecodeMs: 2666667},
			{AccountID: 702, HourIdx: 20, SuccessCount: 80, TTFTSampleCount: 80, TTFTAvgMs: intPtr(12200), TTFTP50Ms: intPtr(11000), TTFTP95Ms: intPtr(18000), TPSSampleCount: 80, TPSP50: &tpsGood, TPSOutputTokens: 160000, TPSDecodeMs: 2666667},
		},
	}
	modelStats := []AccountModelStatsRow{
		{AccountID: 702, Model: "slow-reasoning", RequestCount: 240, TTFTSampleCount: 240, TTFTP50Ms: intPtr(11000), TTFTP95Ms: intPtr(18000)},
		{AccountID: 999, Model: "slow-reasoning", RequestCount: 240, TTFTSampleCount: 240, TTFTP50Ms: intPtr(20000), TTFTP95Ms: intPtr(30000)},
	}

	rep := BuildDailyReport(DailyBuildInput{
		Date: "2026-12-10", Timezone: "Asia/Shanghai", DayStart: dayStart, DayEnd: dayEnd, Now: now,
		OpsMonitoringEnabled: true, Config: cfg, Accounts: accounts, HourlyUsage: hourly, ModelStats: modelStats,
	})
	var a701, a702 *DailyAccountReport
	for i := range rep.Accounts {
		if rep.Accounts[i].AccountID == 701 {
			a701 = &rep.Accounts[i]
		}
		if rep.Accounts[i].AccountID == 702 {
			a702 = &rep.Accounts[i]
		}
	}
	if a701 == nil || a702 == nil {
		t.Fatalf("missing accounts in daily report")
	}
	if a701.Totals.TTFTPenalty != 0 || a701.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("fast 5.5s channel #701 should have TTFTPenalty=0 & strong_topup, got pen=%.2f rec=%+v", a701.Totals.TTFTPenalty, a701.RechargeRecommendation)
	}
	if a702.Totals.TTFTPenalty < 15.0 {
		t.Fatalf("slow 12.2s channel #702 must incur daily TTFTPenalty >= 15, got %.2f", a702.Totals.TTFTPenalty)
	}
	if a702.DailyScore == nil || a701.DailyScore == nil || *a702.DailyScore > *a701.DailyScore-18.0 {
		t.Fatalf("expected #702 daily score sharply lower than #701: 701=%v 702=%v", a701.DailyScore, a702.DailyScore)
	}
	if a702.RechargeRecommendation.Tier == RechargeTierStrongTopup {
		t.Fatalf("slow 12.2s channel #702 must NEVER be recommended strong_topup, got %+v", a702.RechargeRecommendation)
	}

	// Verify Period report also deducts TTFTPenalty & blocks strong_topup.
	pRep := BuildPeriodReport(PeriodBuildInput{
		Preset: PeriodPreset7D, StartDate: "2026-12-10", EndDate: "2026-12-10", Dates: []string{"2026-12-10"},
		Timezone: "Asia/Shanghai", Now: now, Config: cfg, Accounts: accounts, DailyReports: []*DailyReport{rep},
	})
	for _, pa := range pRep.Accounts {
		if pa.AccountID == 702 {
			if pa.Totals.TTFTPenalty < 15.0 || pa.RechargeRecommendation.Tier == RechargeTierStrongTopup {
				t.Fatalf("period slow 12.2s channel #702 must incur TTFTPenalty >= 15 & block strong_topup, got pen=%.2f rec=%+v", pa.Totals.TTFTPenalty, pa.RechargeRecommendation)
			}
		}
	}
}
