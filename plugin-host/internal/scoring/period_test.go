package scoring

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"sub2api-plugin-host/internal/telemetry"
)

func TestResolvePeriodRange_AllPresetsAndValidation(t *testing.T) {
	// 2026-11-25 is a Wednesday in Asia/Shanghai (UTC+8).
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	nowWed := time.Date(2026, 11, 25, 14, 30, 0, 0, loc).UTC()

	cases := []struct {
		name        string
		preset      string
		start       string
		end         string
		tz          string
		now         time.Time
		wantPreset  string
		wantStart   string
		wantEnd     string
		wantDays    int
		wantPartial bool
		wantErr     bool
	}{
		{
			name:        "default empty preset -> 7d",
			preset:      "",
			now:         nowWed,
			wantPreset:  PeriodPreset7D,
			wantStart:   "2026-11-19",
			wantEnd:     "2026-11-25",
			wantDays:    7,
			wantPartial: true,
		},
		{
			name:        "today",
			preset:      "today",
			now:         nowWed,
			wantPreset:  PeriodPresetToday,
			wantStart:   "2026-11-25",
			wantEnd:     "2026-11-25",
			wantDays:    1,
			wantPartial: true,
		},
		{
			name:        "yesterday",
			preset:      "yesterday",
			now:         nowWed,
			wantPreset:  PeriodPresetYesterday,
			wantStart:   "2026-11-24",
			wantEnd:     "2026-11-24",
			wantDays:    1,
			wantPartial: false,
		},
		{
			name:        "this_week on Wednesday (Mon..Wed)",
			preset:      "this_week",
			now:         nowWed,
			wantPreset:  PeriodPresetThisWeek,
			wantStart:   "2026-11-23",
			wantEnd:     "2026-11-25",
			wantDays:    3,
			wantPartial: true,
		},
		{
			name:        "this_week on Sunday (Mon..Sun = 7d)",
			preset:      "this_week",
			now:         time.Date(2026, 11, 29, 10, 0, 0, 0, loc).UTC(),
			wantPreset:  PeriodPresetThisWeek,
			wantStart:   "2026-11-23",
			wantEnd:     "2026-11-29",
			wantDays:    7,
			wantPartial: true,
		},
		{
			name:        "this_week on Monday (Mon..Mon = 1d)",
			preset:      "this_week",
			now:         time.Date(2026, 11, 23, 10, 0, 0, 0, loc).UTC(),
			wantPreset:  PeriodPresetThisWeek,
			wantStart:   "2026-11-23",
			wantEnd:     "2026-11-23",
			wantDays:    1,
			wantPartial: true,
		},
		{
			name:        "30d",
			preset:      "30d",
			now:         nowWed,
			wantPreset:  PeriodPreset30D,
			wantStart:   "2026-10-27",
			wantEnd:     "2026-11-25",
			wantDays:    30,
			wantPartial: true,
		},
		{
			name:        "this_month",
			preset:      "this_month",
			now:         nowWed,
			wantPreset:  PeriodPresetThisMonth,
			wantStart:   "2026-11-01",
			wantEnd:     "2026-11-25",
			wantDays:    25,
			wantPartial: true,
		},
		{
			name:        "custom valid range",
			preset:      "custom",
			start:       "2026-11-10",
			end:         "2026-11-15",
			now:         nowWed,
			wantPreset:  PeriodPresetCustom,
			wantStart:   "2026-11-10",
			wantEnd:     "2026-11-15",
			wantDays:    6,
			wantPartial: false,
		},
		{
			name:        "custom max 62 days accepted",
			preset:      "custom",
			start:       "2026-09-25",
			end:         "2026-11-25",
			now:         nowWed,
			wantPreset:  PeriodPresetCustom,
			wantStart:   "2026-09-25",
			wantEnd:     "2026-11-25",
			wantDays:    62,
			wantPartial: true,
		},
		{
			name:        "custom tomorrow allowed",
			preset:      "custom",
			start:       "2026-11-25",
			end:         "2026-11-26",
			now:         nowWed,
			wantPreset:  PeriodPresetCustom,
			wantStart:   "2026-11-25",
			wantEnd:     "2026-11-26",
			wantDays:    2,
			wantPartial: true,
		},
		{
			name:    "custom 63 days rejected",
			preset:  "custom",
			start:   "2026-09-24",
			end:     "2026-11-25",
			now:     nowWed,
			wantErr: true,
		},
		{
			name:    "custom start > end rejected",
			preset:  "custom",
			start:   "2026-11-20",
			end:     "2026-11-15",
			now:     nowWed,
			wantErr: true,
		},
		{
			name:    "custom end > tomorrow rejected",
			preset:  "custom",
			start:   "2026-11-20",
			end:     "2026-11-27",
			now:     nowWed,
			wantErr: true,
		},
		{
			name:    "custom missing dates rejected",
			preset:  "custom",
			now:     nowWed,
			wantErr: true,
		},
		{
			name:    "unsupported preset rejected",
			preset:  "90d",
			now:     nowWed,
			wantErr: true,
		},
		{
			name:    "invalid timezone rejected",
			preset:  "7d",
			tz:      "Mars/Phobos",
			now:     nowWed,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolvePeriodRange(tc.preset, tc.start, tc.end, tc.tz, "Asia/Shanghai", tc.now)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Preset != tc.wantPreset || got.StartDate != tc.wantStart || got.EndDate != tc.wantEnd || len(got.Dates) != tc.wantDays || got.IncludesPartialToday != tc.wantPartial {
				t.Fatalf("got preset=%q [%s..%s] days=%d partial=%v, want preset=%q [%s..%s] days=%d partial=%v",
					got.Preset, got.StartDate, got.EndDate, len(got.Dates), got.IncludesPartialToday,
					tc.wantPreset, tc.wantStart, tc.wantEnd, tc.wantDays, tc.wantPartial)
			}
		})
	}
}

func makeSyntheticDailyReport(
	date string,
	isPartial, isFinalized bool,
	accounts []DailyAccountReport,
) *DailyReport {
	var totalReqs, totalSucc, totalErr, totalExempt, cacheRead, cacheInput int64
	var scoreSum float64
	var scoreCnt int
	for _, a := range accounts {
		totalReqs += a.Totals.TotalRequests
		totalSucc += a.Totals.SuccessCount
		totalErr += a.Totals.ErrorCount
		totalExempt += a.Totals.ExemptErrorCount
		cacheRead += a.Totals.CacheReadTokens
		cacheInput += a.Totals.CacheTotalInputTokens
		if a.DailyScore != nil {
			scoreSum += *a.DailyScore
			scoreCnt++
		}
	}
	var avgScore *float64
	if scoreCnt > 0 {
		avgScore = dailyFloatPtr(round2(scoreSum / float64(scoreCnt)))
	}
	var succRate *float64
	if totalReqs > 0 {
		succRate = dailyFloatPtr(round2(float64(totalSucc) / float64(totalReqs) * 100.0))
	}
	return &DailyReport{
		SchemaVersion:   dailyReportSchemaVersion,
		Date:            date,
		Timezone:        "Asia/Shanghai",
		GeneratedAt:     time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC).Format(time.RFC3339),
		IsPartialDay:    isPartial,
		IsFinalized:     isFinalized,
		DailyPolicyHash: ComputeDailyPolicyHash(telemetry.DefaultConfig()),
		DataCompleteness: telemetry.DataCompleteness{
			OpsMonitoringEnabled: true,
		},
		PoolSummary: DailyPoolSummary{
			TotalAccounts:          len(accounts),
			TotalRequests:          totalReqs,
			TotalSuccess:           totalSucc,
			TotalErrors:            totalErr,
			ExemptErrorCount:       totalExempt,
			OverallSuccessRatePct:  succRate,
			OverallCacheHitRatePct: telemetry.ComputeCacheHitRatePct(cacheRead, cacheInput),
			TotalCacheReadTokens:   cacheRead,
			TotalCacheInputTokens:  cacheInput,
			AvgDailyScore:          avgScore,
		},
		Accounts: accounts,
	}
}

func makeSyntheticDailyAccount(
	id int64,
	name, platform, status string,
	succ, err429, err5xx, errAuth, exempt int64,
	ttftP50, ttftP95 int,
	score *float64,
	tier string,
) DailyAccountReport {
	errTotal := err429 + err5xx + errAuth
	total := succ + errTotal
	var availPct, errPct, hardErrPct *float64
	if total > 0 {
		availPct = dailyFloatPtr(round2(float64(succ) / float64(total) * 100.0))
		errPct = dailyFloatPtr(round2(float64(errTotal) / float64(total) * 100.0))
		hardErrPct = dailyFloatPtr(round2(float64(err5xx+errAuth) / float64(total) * 100.0))
	}
	return DailyAccountReport{
		AccountID:       id,
		Name:            name,
		Platform:        platform,
		Type:            "oauth",
		Status:          status,
		CurrentPriority: 10,
		DailyScore:      score,
		DailyGrade:      dailyGradeFromScore(score),
		RechargeRecommendation: RechargeRecommendation{
			Tier: tier,
		},
		Totals: DailyAccountTotals{
			TotalRequests:           total,
			SuccessCount:            succ,
			ErrorCount:              errTotal,
			ExemptErrorCount:        exempt,
			ClientVisibleErrorCount: errTotal,
			AvailabilityPct:         availPct,
			ErrorRatePct:            errPct,
			HardErrorRatePct:        hardErrPct,
			TTFTAvgMs:               dailyIntPtr(ttftP50),
			TTFTP50Ms:               dailyIntPtr(ttftP50),
			TTFTP95Ms:               dailyIntPtr(ttftP95),
			InputTokens:             succ * 100,
			CacheReadTokens:         succ * 800,
			CacheCreationTokens:     succ * 100,
			CacheTotalInputTokens:   succ * 1000,
			CacheHitRatePct:         dailyFloatPtr(80.0),
		},
		Stability: DailyStabilityMetrics{
			ActiveHours:    10,
			StabilityScore: 90.0,
		},
		AnomalyAttribution: DailyAnomalyAttribution{
			PrimaryCategory:  dailyTopErrorCategory(dailyErrorCounts{Err429: err429, Err5xx: err5xx, Auth: errAuth}),
			ErrorAuthCount:   errAuth,
			Error5xxCount:    err5xx,
			Error429Count:    err429,
			ExemptErrorCount: exempt,
		},
	}
}

func TestBuildPeriodReport_ReaggregationCrossDayStabilityTrendAndRanking(t *testing.T) {
	dates := []string{
		"2026-11-19", "2026-11-20", "2026-11-21", "2026-11-22",
		"2026-11-23", "2026-11-24", "2026-11-25",
	}
	now := time.Date(2026, 11, 25, 14, 0, 0, 0, time.UTC)
	accounts := []telemetry.AccountRuntimeRow{
		{ID: 1, Name: "claude-star", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 1, Schedulable: true},
		{ID: 2, Name: "claude-improving", Platform: "anthropic", Type: "oauth", Status: "active", Priority: 20, Schedulable: true},
		{ID: 3, Name: "openai-declining", Platform: "openai", Type: "apikey", Status: "active", Priority: 50, Schedulable: true},
		{ID: 4, Name: "openai-lowvol", Platform: "openai", Type: "apikey", Status: "active", Priority: 100, Schedulable: true},
		{ID: 5, Name: "openai-disabled", Platform: "openai", Type: "apikey", Status: "disabled", Priority: 500, Schedulable: false},
	}

	dailyReports := make([]*DailyReport, 0, len(dates))
	for i, d := range dates {
		sStar := 94.0
		// Improving: first 3 days = 68, last 4 days = 88 -> trend_delta = +20 ("improving")
		sImprov := 68.0
		var improvErr5xx int64 = 3
		if i >= 3 {
			sImprov = 88.0
			improvErr5xx = 0
		}
		// Declining: first 3 days = 88, last 4 days = 40 (unhealthy_days=4/7 >= 50% -> stop_topup)
		sDecline := 88.0
		var decErr429, decErr5xx int64
		if i >= 3 {
			sDecline = 40.0
			decErr429 = 15
			decErr5xx = 12
		}

		dayAccs := []DailyAccountReport{
			makeSyntheticDailyAccount(1, "claude-star", "anthropic", "active", 120, 0, 0, 0, 5, 800, 1400, &sStar, RechargeTierStrongTopup),
			makeSyntheticDailyAccount(2, "claude-improving", "anthropic", "active", 90, 1, improvErr5xx, 0, 0, 1200, 2400, &sImprov, RechargeTierMaintain),
			makeSyntheticDailyAccount(3, "openai-declining", "openai", "active", 80, decErr429, decErr5xx, 0, 2, 1500, 3500, &sDecline, RechargeTierStopTopup),
			makeSyntheticDailyAccount(5, "openai-disabled", "openai", "disabled", 0, 0, 0, 0, 0, 0, 0, nil, RechargeTierExcludedDisabled),
		}
		// Account 4 only has tiny traffic on 2 days (total 10 reqs -> insufficient_data)
		if i < 2 {
			dayAccs = append(dayAccs, makeSyntheticDailyAccount(4, "openai-lowvol", "openai", "active", 5, 0, 0, 0, 0, 900, 1500, nil, RechargeTierInsufficientData))
		}
		isPartial := i == len(dates)-1
		dailyReports = append(dailyReports, makeSyntheticDailyReport(d, isPartial, !isPartial, dayAccs))
	}

	cfg := telemetry.DefaultConfig()
	rep := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPreset7D,
		StartDate:    dates[0],
		EndDate:      dates[len(dates)-1],
		Dates:        dates,
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       cfg,
		Accounts:     accounts,
		DailyReports: dailyReports,
	})

	if rep.DaysCount != 7 || len(rep.DailyTrend) != 7 || !rep.IncludesPartialToday {
		t.Fatalf("unexpected period metadata: days=%d trend=%d partial=%v", rep.DaysCount, len(rep.DailyTrend), rep.IncludesPartialToday)
	}
	if rep.SchemaVersion != periodReportSchemaVersion {
		t.Fatalf("expected schema_version=%d, got %d", periodReportSchemaVersion, rep.SchemaVersion)
	}

	// Verify pool summary totals & exempt errors (account 1: 5*7=35, account 3: 2*7=14 -> total 49)
	if rep.PoolSummary.TotalExemptErrors != 49 {
		t.Fatalf("expected total_exempt_errors=49, got %d", rep.PoolSummary.TotalExemptErrors)
	}
	if rep.PoolSummary.ActiveAccountsWithUsage != 4 || rep.PoolSummary.TotalAccounts != 5 {
		t.Fatalf("unexpected active/total accounts: %+v", rep.PoolSummary)
	}
	if rep.PoolSummary.OverallErrorRatePct == nil || rep.PoolSummary.OverallSuccessRatePct == nil {
		t.Fatalf("expected overall error & success rates populated: %+v", rep.PoolSummary)
	}

	// Index accounts by ID for assertions.
	byID := make(map[int64]PeriodAccountReport)
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
		if len(a.DailySeries) != 7 {
			t.Fatalf("account %d: expected 7 daily_series points, got %d", a.AccountID, len(a.DailySeries))
		}
	}

	// Account 1: star channel -> strong_topup, rank 1, 35 exempt errors, NOT penalized
	a1 := byID[1]
	if a1.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("account 1 expected strong_topup, got %s (%v)", a1.RechargeRecommendation.Tier, a1.RechargeRecommendation.Reasons)
	}
	if a1.PeriodScore == nil || *a1.PeriodScore < 90.0 {
		t.Fatalf("account 1 expected high period_score >= 90, got %v", a1.PeriodScore)
	}
	if a1.Totals.ExemptErrorCount != 35 || a1.Totals.ErrorCount != 0 {
		t.Fatalf("account 1 expected exempt=35 error=0, got exempt=%d error=%d", a1.Totals.ExemptErrorCount, a1.Totals.ErrorCount)
	}
	if a1.CrossDayStability.HealthyDayRatio != 1.0 || a1.CrossDayStability.UnhealthyDays != 0 || a1.CrossDayStability.ActiveDays != 7 {
		t.Fatalf("account 1 unexpected cross_day_stability: %+v", a1.CrossDayStability)
	}
	if a1.RankOverall == nil || *a1.RankOverall != 1 || a1.RankInPlatform == nil || *a1.RankInPlatform != 1 {
		t.Fatalf("account 1 expected rank 1 overall & platform, got overall=%v plat=%v", a1.RankOverall, a1.RankInPlatform)
	}
	foundExemptNote := false
	for _, n := range a1.AnomalyAttribution.AttributionNotes {
		if strings.Contains(n, "已自动豁免 35 条") {
			foundExemptNote = true
		}
	}
	if !foundExemptNote {
		t.Fatalf("account 1 expected exempt informational note, got %v", a1.AnomalyAttribution.AttributionNotes)
	}

	// Account 2: improving trend
	a2 := byID[2]
	if a2.CrossDayStability.TrendDirection != TrendDirectionImproving || a2.CrossDayStability.TrendDelta < 15.0 {
		t.Fatalf("account 2 expected improving trend (+20), got dir=%s delta=%.2f", a2.CrossDayStability.TrendDirection, a2.CrossDayStability.TrendDelta)
	}
	if a2.CrossDayStability.WorstDay != "2026-11-19" || a2.CrossDayStability.BestDay != "2026-11-22" {
		t.Fatalf("account 2 unexpected best/worst day: best=%s worst=%s", a2.CrossDayStability.BestDay, a2.CrossDayStability.WorstDay)
	}

	// Account 3: declining trend + unhealthy days >= 50% -> stop_topup
	a3 := byID[3]
	if a3.CrossDayStability.TrendDirection != TrendDirectionDeclining || a3.CrossDayStability.TrendDelta > -40.0 {
		t.Fatalf("account 3 expected declining trend, got dir=%s delta=%.2f", a3.CrossDayStability.TrendDirection, a3.CrossDayStability.TrendDelta)
	}
	if a3.CrossDayStability.UnhealthyDays != 4 {
		t.Fatalf("account 3 expected 4 unhealthy days, got %d", a3.CrossDayStability.UnhealthyDays)
	}
	if a3.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Fatalf("account 3 expected stop_topup, got %s (%v)", a3.RechargeRecommendation.Tier, a3.RechargeRecommendation.Reasons)
	}
	if a3.Totals.Rate429Pct == nil || *a3.Totals.Rate429Pct <= 0 {
		t.Fatalf("account 3 expected non-zero rate_429_pct, got %v", a3.Totals.Rate429Pct)
	}

	// Account 4: insufficient_data
	a4 := byID[4]
	if a4.RechargeRecommendation.Tier != RechargeTierInsufficientData || a4.PeriodScore != nil || a4.RankOverall != nil {
		t.Fatalf("account 4 expected insufficient_data with nil score/rank, got tier=%s score=%v rank=%v", a4.RechargeRecommendation.Tier, a4.PeriodScore, a4.RankOverall)
	}

	// Account 5: excluded_disabled
	a5 := byID[5]
	if a5.RechargeRecommendation.Tier != RechargeTierExcludedDisabled || a5.PeriodScore != nil || a5.RankOverall != nil {
		t.Fatalf("account 5 expected excluded_disabled, got tier=%s score=%v", a5.RechargeRecommendation.Tier, a5.PeriodScore)
	}

	// Verify deterministic sort order: evaluated (1, 2, 3) -> insufficient (4) -> disabled (5)
	if rep.Accounts[0].AccountID != 1 || rep.Accounts[len(rep.Accounts)-1].AccountID != 5 {
		t.Fatalf("unexpected sort order: first=%d last=%d", rep.Accounts[0].AccountID, rep.Accounts[len(rep.Accounts)-1].AccountID)
	}
}

func TestStore_DailyReportSchemaV1CacheInvalidation(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	date := "2026-11-20"
	target, err := st.DailyPath(date)
	if err != nil {
		t.Fatalf("DailyPath: %v", err)
	}

	// Write a legacy v1 snapshot directly on disk.
	v1 := DailyReport{
		SchemaVersion: 1,
		Date:          date,
		Timezone:      "Asia/Shanghai",
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
		IsFinalized:   true,
	}
	raw, _ := json.Marshal(v1)
	if err := os.WriteFile(target, raw, 0o644); err != nil {
		t.Fatalf("write v1 snapshot: %v", err)
	}

	// LoadDailyReport MUST treat SchemaVersion < 2 as cache miss.
	cached, found, err := st.LoadDailyReport(date, "Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadDailyReport v1 err: %v", err)
	}
	if found || cached != nil {
		t.Fatalf("expected v1 snapshot to miss cache, got found=%v cached=%+v", found, cached)
	}

	// Saving a new report stamps SchemaVersion = 2 and hits cache cleanly.
	if err := st.SaveDailyReport(&DailyReport{
		Date:        date,
		Timezone:    "Asia/Shanghai",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		IsFinalized: true,
		PoolSummary: DailyPoolSummary{ExemptErrorCount: 12},
	}, 90); err != nil {
		t.Fatalf("SaveDailyReport v2: %v", err)
	}

	loaded, found, err := st.LoadDailyReport(date, "Asia/Shanghai")
	if err != nil || !found || loaded == nil {
		t.Fatalf("expected v2 snapshot cache hit, got found=%v err=%v", found, err)
	}
	if loaded.SchemaVersion != dailyReportSchemaVersion {
		t.Fatalf("expected SchemaVersion=%d, got %d", dailyReportSchemaVersion, loaded.SchemaVersion)
	}
	if loaded.PoolSummary.ExemptErrorCount != 12 {
		t.Fatalf("expected ExemptErrorCount=12, got %d", loaded.PoolSummary.ExemptErrorCount)
	}
}

func TestErrorPolicy_ZeroWeight4xxAndExemptIsolation(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	scCfg := telemetry.DefaultScoringConfig()
	// Verify default Weight4xx == 0.0 is honored verbatim (no fallback to 0.50).
	w4xxOnly := WindowTelemetry{
		SuccessCount:       80,
		ErrorCount:         20,
		ErrorOther4xxCount: 20,
	}
	sevRate := engWindowSeverityRate(w4xxOnly, scCfg.Reliability, true)
	if sevRate != 0.0 {
		t.Fatalf("expected Weight4xx=0.0 to yield 0 severity rate, got %.6f", sevRate)
	}

	// Daily severity penalty rate must also honor explicit Weight4xx=0.0.
	dailySev := dailySeverityPenaltyRate(100, dailyErrorCounts{Total: 20, Other4xx: 20, Visible: 20}, scCfg.Reliability)
	if dailySev != 0.0 {
		t.Fatalf("expected dailySeverityPenaltyRate with Weight4xx=0.0 to be 0, got %.6f", dailySev)
	}

	// Exempt errors must NOT penalize realtime score when ExemptNonUpstream=true,
	// and MUST fold back & penalize when ExemptNonUpstream=false.
	acc := telemetry.AccountRuntimeRow{ID: 10, Name: "acc-exempt", Platform: "anthropic", Status: "active", Priority: 50, Schedulable: true}
	winWithExempt := WindowTelemetry{
		SuccessCount:     100,
		ErrorCount:       0,
		ExemptErrorCount: 40,
		TTFTSampleCount:  100,
		TTFTP50Ms:        dailyIntPtr(800),
		TTFTP95Ms:        dailyIntPtr(1400),
	}

	evalIn := AccountEvalInput{
		Account:                  acc,
		OpsMonitoringEnabled:     true,
		IncludeRecoveredFailover: true,
		AuthImmediateUnhealthy:   true,
		Thresholds:               telemetry.DefaultConfig().Thresholds,
		Short:                    winWithExempt,
		Medium:                   winWithExempt,
		Long:                     winWithExempt,
	}

	scExemptOn := telemetry.DefaultScoringConfig()
	scExemptOn.Reliability.ExemptNonUpstream = telemetry.BoolPtr(true)
	outOn, _ := EvaluateAccount(evalIn, AccountScoringState{}, scExemptOn, now)

	scExemptOff := telemetry.DefaultScoringConfig()
	scExemptOff.Reliability.ExemptNonUpstream = telemetry.BoolPtr(false)
	outOff, _ := EvaluateAccount(evalIn, AccountScoringState{}, scExemptOff, now)

	if outOn.Breakdown.ReliabilityScore != 100.0 || outOn.Breakdown.SeverityPenaltyRate != 0.0 {
		t.Fatalf("with ExemptNonUpstream=true expected ReliabilityScore=100, got %.2f (sev=%.4f)",
			outOn.Breakdown.ReliabilityScore, outOn.Breakdown.SeverityPenaltyRate)
	}
	if outOff.Breakdown.ReliabilityScore >= outOn.Breakdown.ReliabilityScore-10.0 {
		t.Fatalf("with ExemptNonUpstream=false expected folded exempt errors to lower reliability score (on=%.2f off=%.2f)",
			outOn.Breakdown.ReliabilityScore, outOff.Breakdown.ReliabilityScore)
	}

	// Same check for BuildDailyReport.
	dayStart := time.Date(2026, 11, 24, 16, 0, 0, 0, time.UTC)
	dayEnd := dayStart.Add(24 * time.Hour)
	hourlyUsage := map[int64][]HourlyUsageRow{
		10: {
			{AccountID: 10, HourIdx: 10, SuccessCount: 100, TTFTSampleCount: 100, TTFTAvgMs: dailyIntPtr(800), TTFTP50Ms: dailyIntPtr(800), TTFTP95Ms: dailyIntPtr(1400)},
		},
	}
	hourlyErrors := map[int64][]HourlyErrorRow{
		10: {
			{AccountID: 10, HourIdx: 10, ErrorCount: 0, ExemptErrorCount: 30},
		},
	}

	cfgOn := telemetry.DefaultConfig()
	cfgOn.Scoring.Reliability.ExemptNonUpstream = telemetry.BoolPtr(true)
	repOn := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-25",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               cfgOn,
		Accounts:             []telemetry.AccountRuntimeRow{acc},
		HourlyUsage:          hourlyUsage,
		HourlyErrors:         hourlyErrors,
	})

	cfgOff := telemetry.DefaultConfig()
	cfgOff.Scoring.Reliability.ExemptNonUpstream = telemetry.BoolPtr(false)
	repOff := BuildDailyReport(DailyBuildInput{
		Date:                 "2026-11-25",
		Timezone:             "Asia/Shanghai",
		DayStart:             dayStart,
		DayEnd:               dayEnd,
		Now:                  dayEnd.Add(time.Hour),
		OpsMonitoringEnabled: true,
		Config:               cfgOff,
		Accounts:             []telemetry.AccountRuntimeRow{acc},
		HourlyUsage:          hourlyUsage,
		HourlyErrors:         hourlyErrors,
	})

	aOn := repOn.Accounts[0]
	aOff := repOff.Accounts[0]
	if aOn.Totals.ExemptErrorCount != 30 || aOn.Totals.ErrorCount != 0 || repOn.PoolSummary.ExemptErrorCount != 30 {
		t.Fatalf("daily ExemptNonUpstream=true mismatch: totals=%+v pool=%+v", aOn.Totals, repOn.PoolSummary)
	}
	if aOn.Hourly[10].ExemptErrorCount != 30 || aOn.Periods[1].ExemptErrorCount != 30 || aOn.AnomalyAttribution.ExemptErrorCount != 30 {
		t.Fatalf("daily ExemptErrorCount propagation mismatch: hour=%d period=%d attr=%d",
			aOn.Hourly[10].ExemptErrorCount, aOn.Periods[1].ExemptErrorCount, aOn.AnomalyAttribution.ExemptErrorCount)
	}
	if aOff.Totals.ExemptErrorCount != 0 || aOff.Totals.ErrorCount != 30 {
		t.Fatalf("daily ExemptNonUpstream=false should fold 30 exempt errors into ErrorCount, got exempt=%d err=%d",
			aOff.Totals.ExemptErrorCount, aOff.Totals.ErrorCount)
	}
	if aOn.DailyScore == nil || aOff.DailyScore == nil || *aOff.DailyScore >= *aOn.DailyScore-10.0 {
		t.Fatalf("expected daily score to drop when ExemptNonUpstream=false: on=%v off=%v", aOn.DailyScore, aOff.DailyScore)
	}
	if math.IsNaN(*aOn.DailyScore) || math.IsNaN(*aOff.DailyScore) {
		t.Fatal("daily score must never be NaN")
	}
}

func TestService_GetPeriodReport_CacheReuseAndConcurrency(t *testing.T) {
	svc, repo, _, store, cfgStore := newTestServiceHarness(t)
	loc, _ := time.LoadLocation("Asia/Shanghai")
	// Fix clock to 2026-11-25 14:00+08:00
	svc.nowFunc = func() time.Time {
		return time.Date(2026, 11, 25, 14, 0, 0, 0, loc).UTC()
	}

	curHash := ComputeDailyPolicyHash(cfgStore.Get())

	// Seed 6 finalized v2 daily snapshots with matching DailyPolicyHash so ONLY today (2026-11-25) hits DB!
	pastDates := []string{
		"2026-11-19", "2026-11-20", "2026-11-21",
		"2026-11-22", "2026-11-23", "2026-11-24",
	}
	for _, d := range pastDates {
		s1 := 92.0
		s2 := 80.0
		dr := makeSyntheticDailyReport(d, false, true, []DailyAccountReport{
			makeSyntheticDailyAccount(101, "claude-primary", "anthropic", "active", 100, 0, 0, 0, 3, 700, 1200, &s1, RechargeTierStrongTopup),
			makeSyntheticDailyAccount(102, "openai-backup", "openai", "active", 60, 2, 0, 0, 1, 1100, 2100, &s2, RechargeTierMaintain),
		})
		dr.DailyPolicyHash = curHash
		if err := store.SaveDailyReport(dr, 90); err != nil {
			t.Fatalf("SaveDailyReport %s: %v", d, err)
		}
	}

	repo.hourlyCalls = 0
	repo.activeQueryCalls = 0
	repo.opsCalls = 0
	rep, err := svc.GetPeriodReport(context.Background(), "7d", "", "", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("GetPeriodReport 7d: %v", err)
	}
	if rep.DaysCount != 7 || len(rep.DailyTrend) != 7 || rep.StartDate != "2026-11-19" || rep.EndDate != "2026-11-25" {
		t.Fatalf("unexpected period report bounds: %+v", rep)
	}
	// Only 1 day (today) should have queried DB, with shared active/ops pre-fetch!
	if repo.hourlyCalls != 1 || repo.activeQueryCalls != 1 || repo.opsCalls != 1 {
		t.Fatalf("expected hourly=1 active=1 ops=1 (6 past days served from v2 cache), got hourly=%d active=%d ops=%d",
			repo.hourlyCalls, repo.activeQueryCalls, repo.opsCalls)
	}

	// Second call without refresh serves all 7 days from cache (today within TTL).
	_, err = svc.GetPeriodReport(context.Background(), "7d", "", "", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("GetPeriodReport 7d cached: %v", err)
	}
	if repo.hourlyCalls != 1 || repo.opsCalls != 1 {
		t.Fatalf("expected 0 additional hourly/ops DB queries on cached repeat call, got hourly=%d ops=%d", repo.hourlyCalls, repo.opsCalls)
	}

	// On multi-day range with refresh=true, immutable finalized matching-policy snapshots are STILL reused;
	// only non-finalized today is recomputed (avoiding 30d/62d DB amplification!).
	_, err = svc.GetPeriodReport(context.Background(), "7d", "", "", "Asia/Shanghai", true)
	if err != nil {
		t.Fatalf("GetPeriodReport 7d refresh=true: %v", err)
	}
	if repo.hourlyCalls != 2 {
		t.Fatalf("expected only today recomputed on multi-day refresh=true (total hourlyCalls=2), got %d", repo.hourlyCalls)
	}

	// Toggling realtime dimensions/weights MUST NOT change DailyPolicyHash or invalidate finalized snapshots (AGENTS.md §2.3)!
	cfgDim := cfgStore.Get()
	scDim := cfgDim.EffectiveScoring()
	scDim.Dimensions.TTFT = telemetry.BoolPtr(false)
	scDim.Dimensions.CacheRate = telemetry.BoolPtr(true)
	scDim.Weights.Reliability = 0.70
	cfgDim.Scoring = &scDim
	if err := cfgStore.Save(cfgDim); err != nil {
		t.Fatalf("Save realtime dimension toggle: %v", err)
	}
	if ComputeDailyPolicyHash(cfgDim) != curHash {
		t.Fatalf("realtime dimension toggle must NOT change DailyPolicyHash: before=%q after=%q", curHash, ComputeDailyPolicyHash(cfgDim))
	}
	_, err = svc.GetPeriodReport(context.Background(), "7d", "", "", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("GetPeriodReport after realtime dim toggle: %v", err)
	}
	if repo.hourlyCalls != 2 {
		t.Fatalf("expected 0 DB queries after realtime dimension toggle, got hourlyCalls=%d", repo.hourlyCalls)
	}

	// Changing error policy (exempt_non_upstream or reliability weight) MUST change DailyPolicyHash
	// and invalidate ALL cached finalized snapshots, sharing accounts/ops pre-fetch (1 call each, NOT 7x)!
	cfgPol := cfgStore.Get()
	scPol := cfgPol.EffectiveScoring()
	scPol.Reliability.Weight4xx = 0.75
	scPol.Reliability.UseExplicitZeroWeights = true
	cfgPol.Scoring = &scPol
	if err := cfgStore.Save(cfgPol); err != nil {
		t.Fatalf("Save error policy change: %v", err)
	}
	if ComputeDailyPolicyHash(cfgPol) == curHash {
		t.Fatal("changing reliability weight must change DailyPolicyHash")
	}

	activeBefore := repo.activeQueryCalls
	opsBefore := repo.opsCalls
	_, err = svc.GetPeriodReport(context.Background(), "7d", "", "", "Asia/Shanghai", false)
	if err != nil {
		t.Fatalf("GetPeriodReport after error policy change: %v", err)
	}
	if repo.hourlyCalls != 9 {
		t.Fatalf("expected all 7 days recomputed after DailyPolicyHash change (total hourlyCalls=9), got %d", repo.hourlyCalls)
	}
	if repo.activeQueryCalls-activeBefore != 1 || repo.opsCalls-opsBefore != 1 {
		t.Fatalf("expected shared pre-fetch (+1 active, +1 ops) across 7 cold days, got +%d active, +%d ops",
			repo.activeQueryCalls-activeBefore, repo.opsCalls-opsBefore)
	}
}

func TestService_DailyReportSingleflightAndExemptParamForwarding(t *testing.T) {
	svc, repo, _, _, cfgStore := newTestServiceHarness(t)
	repo.hourlyDelay = 30 * time.Millisecond
	repo.hourlyCalls = 0

	// Concurrent GetDailyReport requests for the same uncached date collapse into 1 DB query via singleflight.
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = svc.GetDailyReport(context.Background(), "2026-11-22", "Asia/Shanghai", false)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent GetDailyReport[%d] failed: %v", i, err)
		}
	}
	if repo.hourlyCalls != 1 {
		t.Fatalf("expected singleflight to collapse 6 concurrent daily queries into 1 DB call, got %d", repo.hourlyCalls)
	}
	if repo.lastExemptHourly == nil || !*repo.lastExemptHourly {
		t.Fatalf("expected exemptNonUpstream=true forwarded to QueryHourlyErrorsBatch, got %v", repo.lastExemptHourly)
	}

	// Flip ExemptNonUpstream=false and confirm false is forwarded to both multi-window and hourly SQL queries.
	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.Reliability.ExemptNonUpstream = telemetry.BoolPtr(false)
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save exempt=false: %v", err)
	}
	if _, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true}); err != nil {
		t.Fatalf("GetOverview exempt=false: %v", err)
	}
	if repo.lastExemptMulti == nil || *repo.lastExemptMulti {
		t.Fatalf("expected exemptNonUpstream=false forwarded to QueryErrorsMultiWindowBatch, got %v", repo.lastExemptMulti)
	}
	// Cached finalized day must miss cache because DailyPolicyHash changed when exempt_non_upstream toggled!
	if _, err := svc.GetDailyReport(context.Background(), "2026-11-22", "Asia/Shanghai", false); err != nil {
		t.Fatalf("GetDailyReport exempt=false: %v", err)
	}
	if repo.hourlyCalls != 2 {
		t.Fatalf("expected policy hash miss to recompute cached daily report (hourlyCalls=2), got %d", repo.hourlyCalls)
	}
	if repo.lastExemptHourly == nil || *repo.lastExemptHourly {
		t.Fatalf("expected exemptNonUpstream=false forwarded to QueryHourlyErrorsBatch, got %v", repo.lastExemptHourly)
	}
}

func TestBuildPeriodReport_NonStreamingTTFTSamplesAndRateRoundingParity(t *testing.T) {
	now := time.Date(2026, 11, 25, 14, 0, 0, 0, time.UTC)
	acc := telemetry.AccountRuntimeRow{ID: 301, Name: "mixed-stream", Platform: "anthropic", Status: "active", Priority: 10}

	// Day 1: 3999 non-streaming successes + 1 error = 4000 total (tests 1/4000 rounding parity: 0.03% + 99.97% = 100.00%)
	s1 := 95.0
	day1Acc := DailyAccountReport{
		AccountID:  301,
		Name:       "mixed-stream",
		Platform:   "anthropic",
		Status:     "active",
		DailyScore: &s1,
		DailyGrade: "S",
		RechargeRecommendation: RechargeRecommendation{
			Tier: RechargeTierStrongTopup,
		},
		Totals: DailyAccountTotals{
			TotalRequests:           4000,
			SuccessCount:            3999,
			ErrorCount:              1,
			ClientVisibleErrorCount: 1,
			// Non-streaming: all TTFT fields nil
			DurationP50Ms: dailyIntPtr(2000),
			DurationP95Ms: dailyIntPtr(3000),
		},
		AnomalyAttribution: DailyAnomalyAttribution{
			Error5xxCount: 1,
		},
	}

	// Day 2: 1 single streaming request with TTFT data
	s2 := 90.0
	day2Acc := DailyAccountReport{
		AccountID:  301,
		Name:       "mixed-stream",
		Platform:   "anthropic",
		Status:     "active",
		DailyScore: &s2,
		DailyGrade: "S",
		RechargeRecommendation: RechargeRecommendation{
			Tier: RechargeTierStrongTopup,
		},
		Totals: DailyAccountTotals{
			TotalRequests: 1,
			SuccessCount:  1,
			TTFTAvgMs:     dailyIntPtr(500),
			TTFTP50Ms:     dailyIntPtr(500),
			TTFTP95Ms:     dailyIntPtr(500),
		},
		Hourly: []HourlyAccountBucket{
			{Hour: 10, TotalRequests: 1, SuccessCount: 1, TTFTSampleCount: 1, TTFTAvgMs: dailyIntPtr(500), TTFTP50Ms: dailyIntPtr(500), TTFTP95Ms: dailyIntPtr(500)},
		},
	}

	// Confirm non-streaming Day 1 contributes 0 TTFT samples, Day 2 contributes 1 (not 4000!).
	s1Samples, s1Weight := dailyAccountTTFTSamples(day1Acc)
	if s1Samples != 0 || s1Weight != 0 {
		t.Fatalf("non-streaming day must report 0 TTFT samples/weight, got samples=%d weight=%d", s1Samples, s1Weight)
	}
	s2Samples, s2Weight := dailyAccountTTFTSamples(day2Acc)
	if s2Samples != 1 || s2Weight != 1 {
		t.Fatalf("streaming day with 1 sample must report (1, 1), got (%d, %d)", s2Samples, s2Weight)
	}

	// Single-day 1/4000 rounding parity check across PoolSummary, DailyTrend, and PeriodAccountTotals.
	dr1 := makeSyntheticDailyReport("2026-11-24", false, true, []DailyAccountReport{day1Acc})
	rep := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPresetYesterday,
		StartDate:    "2026-11-24",
		EndDate:      "2026-11-24",
		Dates:        []string{"2026-11-24"},
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       telemetry.DefaultConfig(),
		Accounts:     []telemetry.AccountRuntimeRow{acc},
		DailyReports: []*DailyReport{dr1},
	})

	checkSum100 := func(label string, avail, errPct *float64) {
		t.Helper()
		if avail == nil || errPct == nil {
			t.Fatalf("%s: expected non-nil rates, got avail=%v err=%v", label, avail, errPct)
		}
		sum := round2(*avail + *errPct)
		if sum != 100.0 {
			t.Fatalf("%s: expected avail(%.2f) + err(%.2f) == 100.00, got %.2f", label, *avail, *errPct, sum)
		}
	}
	checkSum100("PoolSummary", rep.PoolSummary.OverallSuccessRatePct, rep.PoolSummary.OverallErrorRatePct)
	checkSum100("DailyTrend[0]", rep.DailyTrend[0].AvailabilityPct, rep.DailyTrend[0].ErrorRatePct)
	checkSum100("Account.Totals", rep.Accounts[0].Totals.AvailabilityPct, rep.Accounts[0].Totals.ErrorRatePct)
}

func TestBuildPeriodReport_SingleDayAndHardCaps(t *testing.T) {
	now := time.Date(2026, 11, 25, 14, 0, 0, 0, time.UTC)
	accounts := []telemetry.AccountRuntimeRow{
		{ID: 201, Name: "err-persistent", Platform: "anthropic", Status: "error", Priority: 100},
		{ID: 202, Name: "auth-broken", Platform: "anthropic", Status: "active", Priority: 20},
		{ID: 203, Name: "single-day-ok", Platform: "openai", Status: "active", Priority: 10},
	}

	sErr := 10.0
	sAuth := 35.0
	sOK := 93.0
	dr := makeSyntheticDailyReport("2026-11-25", true, false, []DailyAccountReport{
		makeSyntheticDailyAccount(201, "err-persistent", "anthropic", "error", 0, 0, 25, 0, 0, 0, 0, &sErr, RechargeTierStopTopup),
		makeSyntheticDailyAccount(202, "auth-broken", "anthropic", "active", 95, 0, 0, 4, 0, 800, 1500, &sAuth, RechargeTierStopTopup),
		makeSyntheticDailyAccount(203, "single-day-ok", "openai", "active", 120, 0, 0, 0, 2, 700, 1200, &sOK, RechargeTierStrongTopup),
	})

	rep := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPresetToday,
		StartDate:    "2026-11-25",
		EndDate:      "2026-11-25",
		Dates:        []string{"2026-11-25"},
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       telemetry.DefaultConfig(),
		Accounts:     accounts,
		DailyReports: []*DailyReport{dr},
	})

	byID := make(map[int64]PeriodAccountReport)
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
	}

	aErr := byID[201]
	if aErr.PeriodScore == nil || *aErr.PeriodScore > 25.0 || aErr.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Fatalf("expected persistent error capped <= 25 and stop_topup, got score=%v tier=%s", aErr.PeriodScore, aErr.RechargeRecommendation.Tier)
	}
	aAuth := byID[202]
	if aAuth.PeriodScore == nil || *aAuth.PeriodScore > 35.0 || aAuth.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Fatalf("expected auth errors >= 3 capped <= 35 and stop_topup, got score=%v tier=%s", aAuth.PeriodScore, aAuth.RechargeRecommendation.Tier)
	}
	aOK := byID[203]
	if aOK.PeriodScore == nil || *aOK.PeriodScore < 85.0 || aOK.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("expected single-day healthy account strong_topup, got score=%v tier=%s (%v)", aOK.PeriodScore, aOK.RechargeRecommendation.Tier, aOK.RechargeRecommendation.Reasons)
	}
}

func TestService_ExemptFoldBackInOverviewAndDaily(t *testing.T) {
	svc, repo, _, _, cfgStore := newTestServiceHarness(t)
	repo.errorsMulti = map[int64]MultiWindowErrorRow{
		101: {
			AccountID: 101,
			Short:     WindowErrorStats{ErrorCount: 0, ExemptErrorCount: 25},
			Medium:    WindowErrorStats{ErrorCount: 0, ExemptErrorCount: 25},
			Long:      WindowErrorStats{ErrorCount: 0, ExemptErrorCount: 25},
		},
	}
	repo.hourlyErrors = map[int64][]HourlyErrorRow{
		101: {
			{AccountID: 101, HourIdx: 10, ErrorCount: 0, ExemptErrorCount: 25},
		},
	}

	// Default ExemptNonUpstream=true -> 0 penalized errors
	ovOn, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview exempt=true: %v", err)
	}
	var scoreOn float64
	for _, a := range ovOn.Accounts {
		if a.AccountID == 101 {
			scoreOn = a.ScoreBreakdown.ReliabilityScore
		}
	}
	if scoreOn != 100.0 {
		t.Fatalf("expected reliability score 100 with exempt=true, got %.2f", scoreOn)
	}

	// Flip ExemptNonUpstream=false -> exempt errors fold into ErrorCount and lower score
	cfg := cfgStore.Get()
	sc := cfg.EffectiveScoring()
	sc.Reliability.ExemptNonUpstream = telemetry.BoolPtr(false)
	cfg.Scoring = &sc
	if err := cfgStore.Save(cfg); err != nil {
		t.Fatalf("Save config exempt=false: %v", err)
	}

	ovOff, err := svc.GetOverview(context.Background(), OverviewFilter{Refresh: true})
	if err != nil {
		t.Fatalf("GetOverview exempt=false: %v", err)
	}
	var scoreOff float64
	for _, a := range ovOff.Accounts {
		if a.AccountID == 101 {
			scoreOff = a.ScoreBreakdown.ReliabilityScore
		}
	}
	if scoreOff >= scoreOn-5.0 {
		t.Fatalf("expected reliability score to drop when exempt=false: on=%.2f off=%.2f", scoreOn, scoreOff)
	}

	dailyOff, err := svc.GetDailyReport(context.Background(), "2026-11-24", "Asia/Shanghai", true)
	if err != nil {
		t.Fatalf("GetDailyReport exempt=false: %v", err)
	}
	for _, a := range dailyOff.Accounts {
		if a.AccountID == 101 {
			if a.Totals.ExemptErrorCount != 0 || a.Totals.ErrorCount != 25 {
				t.Fatalf("expected folded 25 errors in daily report when exempt=false, got exempt=%d err=%d",
					a.Totals.ExemptErrorCount, a.Totals.ErrorCount)
			}
		}
	}
}

func TestZeroTrafficWithScheduledTests_InsufficientNotStopTopup(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	day1Start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	day2Start := day1Start.Add(24 * time.Hour)
	now := day2Start.Add(12 * time.Hour)

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 361, Name: "zero-traffic-slow-passing-probe", Platform: "openai", Status: "active", Priority: 50},
		{ID: 374, Name: "zero-traffic-failing-probe", Platform: "openai", Status: "active", Priority: 50},
		{ID: 387, Name: "zero-traffic-persistent-error", Platform: "openai", Status: "error", Priority: 50},
		{ID: 500, Name: "active-healthy-with-reasoning-probe", Platform: "openai", Status: "active", Priority: 10},
	}

	buildDay := func(date string, start time.Time) *DailyReport {
		p50, p95 := 1800, 4200
		dur50, dur95 := 12000, 28000
		avg17s := int64(17500)
		p95_25s := int64(25000)
		return BuildDailyReport(DailyBuildInput{
			Date:                 date,
			Timezone:             "Asia/Shanghai",
			DayStart:             start,
			DayEnd:               start.Add(24 * time.Hour),
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts,
			HourlyUsage: map[int64][]HourlyUsageRow{
				500: {
					{AccountID: 500, HourIdx: 10, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &p50, TTFTP50Ms: &p50, TTFTP95Ms: &p95, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
					{AccountID: 500, HourIdx: 15, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &p50, TTFTP50Ms: &p50, TTFTP95Ms: &p95, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
					{AccountID: 500, HourIdx: 20, SuccessCount: 50, TTFTSampleCount: 50, TTFTAvgMs: &p50, TTFTP50Ms: &p50, TTFTP95Ms: &p95, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
				},
			},
			HourlyErrors: map[int64][]HourlyErrorRow{},
			ScheduledTests: map[int64]ScheduledTestAggRow{
				361: {AccountID: 361, WindowTotalCount: 60, WindowSuccessCount: 60, WindowFailCount: 0, AvgLatencyMs: &avg17s, P95LatencyMs: &p95_25s},
				374: {AccountID: 374, WindowTotalCount: 100, WindowSuccessCount: 0, WindowFailCount: 100},
				500: {AccountID: 500, WindowTotalCount: 60, WindowSuccessCount: 60, WindowFailCount: 0, AvgLatencyMs: &avg17s, P95LatencyMs: &p95_25s},
			},
		})
	}

	d1 := buildDay("2026-12-01", day1Start)
	d2 := buildDay("2026-12-02", day2Start)

	// 1. Verify daily report behavior
	dailyByID := make(map[int64]DailyAccountReport)
	for _, a := range d1.Accounts {
		dailyByID[a.AccountID] = a
	}

	// Zero-traffic with 60/60 passing 17.5s reasoning probes -> insufficient_data (NA), NOT D / stop_topup
	if a := dailyByID[361]; a.RechargeRecommendation.Tier != RechargeTierInsufficientData || a.DailyScore != nil || a.DailyGrade != "NA" {
		t.Fatalf("acc 361 daily: want insufficient_data/nil/NA, got tier=%s score=%v grade=%s reasons=%v",
			a.RechargeRecommendation.Tier, a.DailyScore, a.DailyGrade, a.RechargeRecommendation.Reasons)
	}
	// Zero-traffic with 0/100 failing probes -> insufficient_data (NA) with probe warning note, NOT D / stop_topup
	if a := dailyByID[374]; a.RechargeRecommendation.Tier != RechargeTierInsufficientData || a.DailyScore != nil || a.DailyGrade != "NA" {
		t.Fatalf("acc 374 daily: want insufficient_data/nil/NA, got tier=%s score=%v grade=%s reasons=%v",
			a.RechargeRecommendation.Tier, a.DailyScore, a.DailyGrade, a.RechargeRecommendation.Reasons)
	}
	if !strings.Contains(dailyByID[374].AnomalyAttribution.Summary, "定时测速通过率") {
		t.Fatalf("acc 374 daily summary should preserve probe warning, got %q", dailyByID[374].AnomalyAttribution.Summary)
	}
	// Persistent error status -> still stop_topup
	if a := dailyByID[387]; a.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Fatalf("acc 387 daily: want stop_topup for persistent error, got %s", a.RechargeRecommendation.Tier)
	}
	// Active healthy account with 17.5s reasoning probes -> high score (strong_topup)
	if a := dailyByID[500]; a.DailyScore == nil || *a.DailyScore < 85.0 || a.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("acc 500 daily: want strong_topup >=85, got score=%v tier=%s reasons=%v",
			a.DailyScore, a.RechargeRecommendation.Tier, a.RechargeRecommendation.Reasons)
	}

	// 2. Verify period report behavior (zero-traffic days must NOT pollute CrossDayStability or halve scores)
	periodRep := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPresetCustom,
		StartDate:    "2026-12-01",
		EndDate:      "2026-12-02",
		Dates:        []string{"2026-12-01", "2026-12-02"},
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       cfg,
		Accounts:     accounts,
		DailyReports: []*DailyReport{d1, d2},
	})

	pByID := make(map[int64]PeriodAccountReport)
	for _, a := range periodRep.Accounts {
		pByID[a.AccountID] = a
	}

	for _, id := range []int64{361, 374} {
		a := pByID[id]
		if a.RechargeRecommendation.Tier != RechargeTierInsufficientData || a.PeriodScore != nil || a.PeriodGrade != "NA" {
			t.Fatalf("acc %d period: want insufficient_data/nil/NA, got tier=%s score=%v grade=%s reasons=%v",
				id, a.RechargeRecommendation.Tier, a.PeriodScore, a.PeriodGrade, a.RechargeRecommendation.Reasons)
		}
		if a.CrossDayStability.QualifiedDays != 0 || a.CrossDayStability.UnhealthyDays != 0 {
			t.Fatalf("acc %d period: zero-traffic days must not count in CrossDayStability, got %+v", id, a.CrossDayStability)
		}
	}
	if a := pByID[387]; a.RechargeRecommendation.Tier != RechargeTierStopTopup {
		t.Fatalf("acc 387 period: want stop_topup for persistent error, got %s", a.RechargeRecommendation.Tier)
	}
	if a := pByID[500]; a.PeriodScore == nil || *a.PeriodScore < 85.0 || a.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("acc 500 period: want strong_topup >=85, got score=%v tier=%s reasons=%v",
			a.PeriodScore, a.RechargeRecommendation.Tier, a.RechargeRecommendation.Reasons)
	}
}

func TestPeriodReport_StrayLowTrafficDayAndCalibratedStrongTopupTTFT(t *testing.T) {
	// Regression test reproducing a strong high-volume channel with 1 stray 2-req day
	// (with 1 recovered 520) and an S-grade channel with TTFT P95 = 12,000ms.
	cfg := telemetry.DefaultConfig()
	now := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 143, Name: "ch-stray-day", Platform: "openai", Type: "apikey", Status: "active", Priority: 181, Schedulable: true},
		{ID: 383, Name: "ch-ttft-12s", Platform: "openai", Type: "apikey", Status: "active", Priority: 6, Schedulable: true},
		{ID: 136, Name: "ch-ttft-21s", Platform: "openai", Type: "apikey", Status: "active", Priority: 165, Schedulable: true},
	}

	makeNormalDay := func(date string, dayStart time.Time, primaryReqs int64, isLowDay bool) *DailyReport {
		p50Fast, p95Fast := 1800, 3800
		p50Mid, p95Mid := 4000, 12000
		p50Slow, p95Slow := 5600, 21000
		dur50, dur95 := 16000, 65000
		latAvg := int64(5000)

		usage := map[int64][]HourlyUsageRow{
			383: {
				{AccountID: 383, HourIdx: 10, SuccessCount: 200, TTFTSampleCount: 200, TTFTAvgMs: &p50Mid, TTFTP50Ms: &p50Mid, TTFTP95Ms: &p95Mid, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
				{AccountID: 383, HourIdx: 20, SuccessCount: 200, TTFTSampleCount: 200, TTFTAvgMs: &p50Mid, TTFTP50Ms: &p50Mid, TTFTP95Ms: &p95Mid, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
			},
			136: {
				{AccountID: 136, HourIdx: 10, SuccessCount: 300, TTFTSampleCount: 300, TTFTAvgMs: &p50Slow, TTFTP50Ms: &p50Slow, TTFTP95Ms: &p95Slow, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
				{AccountID: 136, HourIdx: 20, SuccessCount: 300, TTFTSampleCount: 300, TTFTAvgMs: &p50Slow, TTFTP50Ms: &p50Slow, TTFTP95Ms: &p95Slow, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
			},
		}
		errs := map[int64][]HourlyErrorRow{}

		if isLowDay {
			p50Low, p95Low := 13931, 13931
			usage[143] = []HourlyUsageRow{
				{AccountID: 143, HourIdx: 20, SuccessCount: 1, TTFTSampleCount: 1, TTFTAvgMs: &p50Low, TTFTP50Ms: &p50Low, TTFTP95Ms: &p95Low, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
			}
			errs[143] = []HourlyErrorRow{
				{AccountID: 143, HourIdx: 20, ErrorCount: 1, RecoveredFailoverCount: 1, Error5xxCount: 1},
			}
		} else {
			half := primaryReqs / 2
			usage[143] = []HourlyUsageRow{
				{AccountID: 143, HourIdx: 10, SuccessCount: half, TTFTSampleCount: half, TTFTAvgMs: &p50Fast, TTFTP50Ms: &p50Fast, TTFTP95Ms: &p95Fast, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
				{AccountID: 143, HourIdx: 20, SuccessCount: half, TTFTSampleCount: half, TTFTAvgMs: &p50Fast, TTFTP50Ms: &p50Fast, TTFTP95Ms: &p95Fast, DurationP50Ms: &dur50, DurationP95Ms: &dur95},
			}
			errs[143] = []HourlyErrorRow{
				{AccountID: 143, HourIdx: 20, ErrorCount: 10, ClientVisibleErrorCount: 8, RecoveredFailoverCount: 2, Error429Count: 6, Error5xxCount: 4},
			}
		}

		return BuildDailyReport(DailyBuildInput{
			Date:                 date,
			Timezone:             "Asia/Shanghai",
			DayStart:             dayStart,
			DayEnd:               dayStart.Add(24 * time.Hour),
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts,
			HourlyUsage:          usage,
			HourlyErrors:         errs,
			ScheduledTests: map[int64]ScheduledTestAggRow{
				143: {AccountID: 143, WindowTotalCount: 30, WindowSuccessCount: 30, AvgLatencyMs: &latAvg},
				383: {AccountID: 383, WindowTotalCount: 30, WindowSuccessCount: 30, AvgLatencyMs: &latAvg},
				136: {AccountID: 136, WindowTotalCount: 30, WindowSuccessCount: 30, AvgLatencyMs: &latAvg},
			},
		})
	}

	dates := []string{"2026-11-29", "2026-11-30", "2026-12-01", "2026-12-02", "2026-12-03"}
	base := time.Date(2026, 11, 28, 16, 0, 0, 0, time.UTC)
	dailyReps := make([]*DailyReport, 0, len(dates))
	for i, d := range dates {
		dailyReps = append(dailyReps, makeNormalDay(d, base.Add(time.Duration(i)*24*time.Hour), 1000, d == "2026-12-02"))
	}

	rep := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPresetCustom,
		StartDate:    dates[0],
		EndDate:      dates[len(dates)-1],
		Dates:        dates,
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       cfg,
		Accounts:     accounts,
		DailyReports: dailyReps,
	})

	byID := make(map[int64]PeriodAccountReport)
	for _, a := range rep.Accounts {
		byID[a.AccountID] = a
	}

	// ch-stray-day: 2-req stray day must NOT count as an unhealthy day -> Grade S & strong_topup
	stray := byID[143]
	if stray.CrossDayStability.QualifiedDays != 4 || stray.CrossDayStability.UnhealthyDays != 0 {
		t.Fatalf("ch-stray-day CrossDayStability polluted by 2-req day: %+v", stray.CrossDayStability)
	}
	if stray.PeriodScore == nil || *stray.PeriodScore < 90.0 || stray.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("ch-stray-day want S (>=90) & strong_topup, got score=%v grade=%s tier=%s reasons=%v",
			stray.PeriodScore, stray.PeriodGrade, stray.RechargeRecommendation.Tier, stray.RechargeRecommendation.Reasons)
	}

	// ch-ttft-12s: TTFT P95=12,000ms (<= 15,000ms calibrated gate) -> strong_topup
	ch12s := byID[383]
	if ch12s.RechargeRecommendation.Tier != RechargeTierStrongTopup {
		t.Fatalf("ch-ttft-12s (TTFT P95 12s) want strong_topup, got score=%v tier=%s reasons=%v",
			ch12s.PeriodScore, ch12s.RechargeRecommendation.Tier, ch12s.RechargeRecommendation.Reasons)
	}

	// ch-ttft-21s: TTFT P95=21,000ms (> 15,000ms gate) -> stays maintain (no score inflation)
	ch21s := byID[136]
	if ch21s.RechargeRecommendation.Tier != RechargeTierMaintain {
		t.Fatalf("ch-ttft-21s (TTFT P95 21s) want maintain, got score=%v tier=%s reasons=%v",
			ch21s.PeriodScore, ch21s.RechargeRecommendation.Tier, ch21s.RechargeRecommendation.Reasons)
	}
}

func TestBuildPeriodReport_IsolatedAuthCounterEvidenceVsRealAuthOutage(t *testing.T) {
	cfg := telemetry.DefaultConfig()
	loc, _ := time.LoadLocation("Asia/Shanghai")
	dates := []string{"2026-12-04", "2026-12-05", "2026-12-06"}
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, loc).UTC()

	accounts := []telemetry.AccountRuntimeRow{
		{ID: 483, Name: "ch-isolated-auth-a", Platform: "openai", Status: "active", Priority: 15, Schedulable: true},
		{ID: 484, Name: "ch-isolated-auth-b", Platform: "openai", Status: "active", Priority: 20, Schedulable: true},
		{ID: 418, Name: "ch-dead-auth", Platform: "gemini", Status: "active", Priority: 180, Schedulable: true},
	}

	reports := make([]*DailyReport, 0, len(dates))
	for idx, d := range dates {
		dayStart, _ := time.ParseInLocation("2006-01-02", d, loc)
		dayEnd := dayStart.AddDate(0, 0, 1)

		// ch-isolated-auth-a: 2,000 reqs/day (6,000 total), 1 isolated auth error on day 0 (0.017%), 99.85% SR.
		// ch-isolated-auth-b: 1,000 reqs/day (3,000 total), 2 isolated auth errors on day 0 (0.067%), 99.5% SR.
		// ch-dead-auth: 4 reqs/day, 4 auth errors (100% auth failure).
		hUsage := map[int64][]HourlyUsageRow{
			483: {{AccountID: 483, HourIdx: 14, SuccessCount: 1998, TTFTSampleCount: 1998, TTFTP50Ms: intPtr(5000), TTFTP95Ms: intPtr(11000)}},
			484: {{AccountID: 484, HourIdx: 14, SuccessCount: 995, TTFTSampleCount: 995, TTFTP50Ms: intPtr(5000), TTFTP95Ms: intPtr(12000)}},
		}
		hErrs := map[int64][]HourlyErrorRow{
			483: {{AccountID: 483, HourIdx: 14, ErrorCount: 2, ClientVisibleErrorCount: 2, Error5xxCount: 2}},
			484: {{AccountID: 484, HourIdx: 14, ErrorCount: 5, ClientVisibleErrorCount: 5, Error5xxCount: 5}},
			418: {{AccountID: 418, HourIdx: 14, ErrorCount: 4, ClientVisibleErrorCount: 4, ErrorAuthCount: 4}},
		}
		if idx == 0 {
			hErrs[483] = []HourlyErrorRow{{AccountID: 483, HourIdx: 14, ErrorCount: 2, ClientVisibleErrorCount: 2, ErrorAuthCount: 1, Error5xxCount: 1}}
			hErrs[484] = []HourlyErrorRow{{AccountID: 484, HourIdx: 14, ErrorCount: 5, ClientVisibleErrorCount: 5, ErrorAuthCount: 2, Error5xxCount: 3}}
		}

		reports = append(reports, BuildDailyReport(DailyBuildInput{
			Date:                 d,
			Timezone:             "Asia/Shanghai",
			DayStart:             dayStart.UTC(),
			DayEnd:               dayEnd.UTC(),
			Now:                  now,
			OpsMonitoringEnabled: true,
			Config:               cfg,
			Accounts:             accounts,
			HourlyUsage:          hUsage,
			HourlyErrors:         hErrs,
		}))
	}

	pr := BuildPeriodReport(PeriodBuildInput{
		Preset:       PeriodPresetCustom,
		StartDate:    dates[0],
		EndDate:      dates[len(dates)-1],
		Dates:        dates,
		Timezone:     "Asia/Shanghai",
		Now:          now,
		Config:       cfg,
		Accounts:     accounts,
		DailyReports: reports,
	})

	byID := make(map[int64]PeriodAccountReport, len(pr.Accounts))
	for _, a := range pr.Accounts {
		byID[a.AccountID] = a
	}

	// 1. ch-isolated-auth-a (1/6000 = 0.017% auth, 99.9% SR) -> Grade S/A maintain (NOT reduce_observe / stop_topup).
	chIsoA := byID[483]
	if chIsoA.PeriodScore == nil || *chIsoA.PeriodScore < 85.0 || chIsoA.RechargeRecommendation.Tier != RechargeTierMaintain {
		t.Fatalf("isolated 1/6000 auth want >=85 & maintain, got score=%v tier=%s reasons=%v",
			chIsoA.PeriodScore, chIsoA.RechargeRecommendation.Tier, chIsoA.RechargeRecommendation.Reasons)
	}

	// 2. ch-isolated-auth-b (2/3000 = 0.067% auth, 99.5% SR) -> NOT capped to 35 D / stop_topup!
	chIsoB := byID[484]
	if chIsoB.PeriodScore == nil || *chIsoB.PeriodScore < 80.0 || chIsoB.RechargeRecommendation.Tier != RechargeTierMaintain {
		t.Fatalf("isolated 2/3000 auth want >=80 & maintain (no 35 D cap), got score=%v tier=%s reasons=%v",
			chIsoB.PeriodScore, chIsoB.RechargeRecommendation.Tier, chIsoB.RechargeRecommendation.Reasons)
	}

	// 3. ch-dead-auth (12/12 = 100% auth failure) -> STILL hard-capped & stop_topup!
	dead := byID[418]
	if dead.RechargeRecommendation.Tier != RechargeTierStopTopup || dead.PeriodScore == nil || *dead.PeriodScore > 35.0 {
		t.Fatalf("100%% auth failure must remain <=35 & stop_topup, got score=%v tier=%s",
			dead.PeriodScore, dead.RechargeRecommendation.Tier)
	}
}


